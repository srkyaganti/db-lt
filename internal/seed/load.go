package seed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Load streams every table into PostgreSQL with binary COPY.
//
// It reports per-phase timings, which are written into the run directory. Seeding
// is 26-37 minutes at full scale on the benchmark host — a fifth of a session — so
// it happens once per dataset version and is then snapshotted, never once per run.
func Load(ctx context.Context, pool *pgxpool.Pool, p Plan, seedVal uint64, progress func(string, int, time.Duration)) (map[string]time.Duration, error) {
	timings := map[string]time.Duration{}

	// Start from empty. Loading on top of an existing dataset would collide on the
	// explicit ids COPY supplies, and — worse — a partial overlay would produce a
	// database whose fingerprint matches nothing, silently invalidating every
	// cross-tier comparison made against it.
	if err := Truncate(ctx, pool); err != nil {
		return timings, err
	}

	for _, t := range Tables() {
		want := t.Count(p)
		if want == 0 {
			continue
		}
		start := time.Now()

		src := &copySource{
			rows: make(chan []any, 4096),
			done: make(chan struct{}),
		}
		go func(t Table) {
			defer close(src.rows)
			src.err = t.Rows(p, seedVal, func(row []any) error {
				select {
				case src.rows <- row:
					return nil
				case <-src.done:
					return context.Canceled
				}
			})
		}(t)

		n, err := pool.CopyFrom(ctx, pgx.Identifier{t.Name}, t.Columns, src)
		close(src.done)
		if err != nil {
			return timings, fmt.Errorf("copy %s: %w", t.Name, err)
		}
		if src.err != nil {
			return timings, fmt.Errorf("generate %s: %w", t.Name, src.err)
		}
		if int(n) != want {
			return timings, fmt.Errorf("copy %s: wrote %d rows, plan says %d", t.Name, n, want)
		}

		// Identity sequences are behind after an explicit-id COPY. Left unset, the
		// first INSERT from the write suite collides with a seeded row and the
		// failure looks like a benchmark bug rather than a seeding one.
		if _, err := pool.Exec(ctx, fmt.Sprintf(
			`SELECT setval(pg_get_serial_sequence('%s','id'), (SELECT max(id) FROM %s))`,
			t.Name, t.Name)); err != nil {
			return timings, fmt.Errorf("setval %s: %w", t.Name, err)
		}

		d := time.Since(start)
		timings[t.Name] = d
		if progress != nil {
			progress(t.Name, int(n), d)
		}
	}
	return timings, nil
}

// Truncate empties every fact table. RESTART IDENTITY resets the sequences so the
// explicit ids in the COPY stream line up; CASCADE is deliberately NOT used —
// naming every table means adding one to the schema and forgetting it here is a
// foreign-key error at load time rather than silently retained stale rows.
func Truncate(ctx context.Context, pool *pgxpool.Pool) error {
	names := make([]string, 0, len(Tables()))
	for _, t := range Tables() {
		names = append(names, t.Name)
	}
	_, err := pool.Exec(ctx, "TRUNCATE "+strings.Join(names, ", ")+" RESTART IDENTITY")
	if err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return nil
}

// copySource adapts a generator to pgx.CopyFromSource. The generator runs in its
// own goroutine with its own RNG streams, so no *rand.Rand is ever shared — the
// defect that made the previous harness's -seed flag stop reproducing.
type copySource struct {
	rows chan []any
	cur  []any
	err  error
	done chan struct{}
}

func (c *copySource) Next() bool             { r, ok := <-c.rows; c.cur = r; return ok }
func (c *copySource) Values() ([]any, error) { return c.cur, nil }
func (c *copySource) Err() error             { return c.err }

// ---------------------------------------------------------------------------
// Fingerprint
// ---------------------------------------------------------------------------

// Fingerprint is the per-table content hash that proves two databases hold the
// same rows.
//
// This is load-bearing for the central claim. "Where the two tiers disagree, the
// disagreement is the finding" silently requires byte-identical data on a Docker
// container and on RDS, seeded on different days. Without this check that fails
// invisibly: Tier C simply has slightly different data, slightly different
// statistics, slightly different plans, and part of the "finding" is that.
type Fingerprint struct {
	SchemaVersion int               `json:"schema_version"`
	Seed          uint64            `json:"seed"`
	Scale         float64           `json:"scale"`
	Rows          map[string]int64  `json:"rows"`
	Digests       map[string]string `json:"digests"`
}

// Compute hashes each table. The aggregate is built in chunks rather than as one
// md5(string_agg(...)) over the whole table: string_agg would materialise a single
// value holding the concatenated text of every row, and PostgreSQL's 1 GB field
// limit makes that fail outright at full scale. Chunked digests also parallelise.
func Compute(ctx context.Context, pool *pgxpool.Pool) (*Fingerprint, error) {
	fp := &Fingerprint{
		SchemaVersion: 1,
		Rows:          map[string]int64{},
		Digests:       map[string]string{},
	}
	for _, t := range Tables() {
		var count int64
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s`, t.Name)).Scan(&count); err != nil {
			return nil, fmt.Errorf("count %s: %w", t.Name, err)
		}
		fp.Rows[t.Name] = count

		// Hash per row, then aggregate the hashes with a commutative XOR fold plus
		// an order-sensitive md5 over the bucketed sums. Chunking by id keeps each
		// intermediate small and bounded regardless of table size.
		var digest string
		err := pool.QueryRow(ctx, fmt.Sprintf(`
			WITH per_row AS (
				SELECT id / 100000 AS bucket, md5(t.*::text) AS h
				FROM %s t
			), per_bucket AS (
				SELECT bucket, md5(string_agg(h, '' ORDER BY h)) AS bh
				FROM per_row GROUP BY bucket
			)
			SELECT coalesce(md5(string_agg(bh, '' ORDER BY bucket)), 'empty')
			FROM per_bucket`, t.Name)).Scan(&digest)
		if err != nil {
			return nil, fmt.Errorf("digest %s: %w", t.Name, err)
		}
		fp.Digests[t.Name] = digest
	}
	return fp, nil
}

func (f *Fingerprint) WriteFile(path string) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func LoadFingerprint(path string) (*Fingerprint, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f Fingerprint
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// Diff reports every table where two fingerprints disagree. Emitting a cross-tier
// chart requires this to be empty.
func (f *Fingerprint) Diff(other *Fingerprint) []string {
	var out []string
	if f.Seed != other.Seed {
		out = append(out, fmt.Sprintf("seed: %d vs %d", f.Seed, other.Seed))
	}
	if f.Scale != other.Scale {
		out = append(out, fmt.Sprintf("scale: %g vs %g", f.Scale, other.Scale))
	}
	names := make([]string, 0, len(f.Digests))
	for k := range f.Digests {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		if f.Rows[n] != other.Rows[n] {
			out = append(out, fmt.Sprintf("%s: %d rows vs %d", n, f.Rows[n], other.Rows[n]))
			continue
		}
		if f.Digests[n] != other.Digests[n] {
			out = append(out, fmt.Sprintf("%s: digest %s vs %s", n, f.Digests[n][:12], other.Digests[n][:12]))
		}
	}
	return out
}
