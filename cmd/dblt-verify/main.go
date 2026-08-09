// Command dblt-verify is the correctness gate. Nothing timed runs until it passes.
//
// It executes every operation on every variant against the same fixture keys and
// requires byte-identical canonical output. Six implementations, one fixture,
// identical output — that is the sentence that stops a reader asking whether the
// comparison was rigged, and it is worth more than any single number in the
// repository.
//
// It also writes the golden file, so a future change that alters what a query
// returns shows up as a diff in version control rather than as a quietly different
// benchmark.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/srkyaganti/db-lt/internal/golden"
	"github.com/srkyaganti/db-lt/internal/keys"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/internal/variants"
)

func main() {
	var (
		dsn      = flag.String("dsn", envOr("DBLT_DSN", "postgres://dblt:dblt@localhost:55432/dblt?sslmode=disable"), "PostgreSQL DSN")
		keysPath = flag.String("keys", "testdata/golden/keys.json", "frozen key set")
		goldDir  = flag.String("golden-dir", "testdata/golden", "directory holding the per-scale golden fixtures")
		update   = flag.Bool("update", false, "rewrite the golden fixture from pgx-raw")
		n        = flag.Int("n", 25, "fixture keys per operation")
	)
	flag.Parse()

	if err := run(*dsn, *keysPath, *goldDir, *n, *update); err != nil {
		fmt.Fprintf(os.Stderr, "dblt-verify: %v\n", err)
		os.Exit(1)
	}
}

// The golden fixture is a property of (schema, SQL, seed, scale) — the fixture
// keys are drawn from the hot range, which moves with scale. One shared file
// therefore fails the moment you change scale, with a message inviting you to
// -update, which would quietly destroy the gate.
//
// So there are two checks with different scopes:
//
//  1. Cross-variant agreement, which is scale-independent and ALWAYS runs. This
//     is the check that matters: eight implementations, one fixture, identical
//     output.
//  2. Comparison against a committed file, per scale. This catches a change in
//     the schema or the SQL that all variants agree about — a silent change of
//     meaning rather than a disagreement.
func run(dsn, keysPath, goldDir string, n int, update bool) error {
	ctx := context.Background()

	ks, err := keys.Load(keysPath)
	if err != nil {
		return err
	}

	// A fixed RNG, so the fixture keys are the same on every machine and on both
	// tiers. Drawing them from the clock would make the golden file unstable and
	// the gate worthless.
	pick := func() *rand.Rand { return rand.New(rand.NewPCG(20260809, 1)) }

	entries := variants.All()
	outputs := map[string]string{}

	for _, e := range entries {
		if e.Name == "nop" {
			continue // returns zero values by design; it has nothing to compare
		}
		st, err := e.Factory(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open %s: %w", e.Name, err)
		}
		out, err := capture(ctx, st, ks, pick(), n)
		st.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		outputs[e.Name] = out
		fmt.Fprintf(os.Stderr, "  %-14s %s  (%d bytes)\n", e.Name, digest(out), len(out))
	}

	// Cross-variant agreement.
	names := make([]string, 0, len(outputs))
	for k := range outputs {
		names = append(names, k)
	}
	sort.Strings(names)

	ref := "pgx-raw"
	refOut, ok := outputs[ref]
	if !ok {
		return fmt.Errorf("reference variant %q produced no output", ref)
	}
	var mismatches []string
	for _, name := range names {
		if name == ref {
			continue
		}
		if outputs[name] != refOut {
			mismatches = append(mismatches, fmt.Sprintf("  %s differs from %s:\n%s",
				name, ref, indent(firstDiff(refOut, outputs[name]), "    ")))
		}
	}
	if len(mismatches) > 0 {
		return fmt.Errorf("variants disagree on the fixture; no timing number is meaningful "+
			"until this is fixed:\n%s", strings.Join(mismatches, "\n"))
	}
	fmt.Fprintf(os.Stderr, "all %d variants agree byte-for-byte\n", len(outputs))

	// Per-scale golden file.
	goldPath := filepath.Join(goldDir, fmt.Sprintf("rows-s%g.txt", ks.Scale))

	if update {
		if err := os.MkdirAll(filepath.Dir(goldPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(goldPath, []byte(refOut), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote %s (%s)\n", goldPath, digest(refOut))
		return nil
	}

	want, err := os.ReadFile(goldPath)
	if os.IsNotExist(err) {
		// No committed fixture at this scale. The cross-variant check above has
		// already passed, which is the gate that matters; say so plainly rather
		// than failing in a way that invites -update on the wrong file.
		fmt.Fprintf(os.Stderr, "no committed fixture for scale %g (%s)\n", ks.Scale, goldPath)
		fmt.Fprintf(os.Stderr, "  cross-variant agreement passed, which is the load-bearing check.\n")
		fmt.Fprintf(os.Stderr, "  run with -update to record this scale as a fixture.\n")
		return nil
	}
	if err != nil {
		return err
	}
	if string(want) != refOut {
		return fmt.Errorf("output differs from %s:\n%s\n\n"+
			"every variant agreed with every other, so this is a change in the schema\n"+
			"or the SQL rather than a disagreement between libraries. If it is intended,\n"+
			"re-run with -update and review the diff before committing it",
			goldPath, indent(firstDiff(string(want), refOut), "  "))
	}
	fmt.Fprintf(os.Stderr, "matches %s (%s)\n", goldPath, digest(refOut))
	return nil
}

// capture runs every operation over the fixture keys and returns the canonical
// text. Errors are included in the output rather than aborting: "this key returns
// not-found" is part of the contract, and a variant that disagrees about *that*
// is exactly what this gate is for.
func capture(ctx context.Context, s store.Store, ks *keys.Set, r *rand.Rand, n int) (string, error) {
	var b strings.Builder
	sec := func(name string) { fmt.Fprintf(&b, "\n=== %s ===\n", name) }

	sec("customer_by_id")
	for i := 0; i < n; i++ {
		id := ks.Customer(r)
		c, err := s.CustomerByID(ctx, id)
		if err != nil {
			fmt.Fprintf(&b, "id=%d -> %s\n", id, errLabel(err))
			continue
		}
		fmt.Fprintf(&b, "%s", golden.Customer(c))
	}

	sec("orders_by_customer")
	for i := 0; i < n; i++ {
		id := ks.Customer(r)
		os_, err := s.OrdersByCustomer(ctx, id, 20, 0)
		if err != nil {
			fmt.Fprintf(&b, "id=%d -> %s\n", id, errLabel(err))
			continue
		}
		fmt.Fprintf(&b, "%s", golden.OrderSummaries(os_))
	}

	sec("product_by_id")
	for i := 0; i < n; i++ {
		id := ks.Product(r)
		p, err := s.ProductByID(ctx, id)
		if err != nil {
			fmt.Fprintf(&b, "id=%d -> %s\n", id, errLabel(err))
			continue
		}
		fmt.Fprintf(&b, "%s", golden.Product(p))
	}

	sec("customer_profile")
	for i := 0; i < n; i++ {
		id := ks.Customer(r)
		c, err := s.CustomerProfile(ctx, id)
		if err != nil {
			fmt.Fprintf(&b, "id=%d -> %s\n", id, errLabel(err))
			continue
		}
		fmt.Fprintf(&b, "%s", golden.CustomerProfile(c))
	}

	sec("order_with_items")
	for i := 0; i < n; i++ {
		id := ks.Order(r)
		w, err := s.OrderWithItems(ctx, id)
		if err != nil {
			fmt.Fprintf(&b, "id=%d -> %s\n", id, errLabel(err))
			continue
		}
		fmt.Fprintf(&b, "%s", golden.OrderWithItems(w))
	}

	sec("vendor_revenue")
	vs, err := s.VendorRevenue(ctx, keys.RecentWindowStart, 25)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s", golden.VendorRevenues(vs))

	return b.String(), nil
}

// errLabel maps to the shared sentinel. Never the driver's message: pgx says
// "no rows in result set" and GORM says "record not found" for the same
// condition, so comparing messages would make every variant disagree by
// construction.
func errLabel(err error) string {
	if errors.Is(err, store.ErrNotFound) {
		return "NOT_FOUND"
	}
	return "ERROR: " + err.Error()
}

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// firstDiff reports the first differing line with a little context. A full diff of
// a multi-megabyte fixture is unreadable; the first divergence is almost always
// enough to identify the cause.
func firstDiff(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(la) && i < len(lb); i++ {
		if la[i] != lb[i] {
			var out strings.Builder
			for j := max(0, i-3); j < i; j++ {
				fmt.Fprintf(&out, "  %s\n", la[j])
			}
			fmt.Fprintf(&out, "- %s\n+ %s\n", la[i], lb[i])
			return out.String()
		}
	}
	return fmt.Sprintf("(identical for %d lines; lengths differ: %d vs %d)",
		min(len(la), len(lb)), len(la), len(lb))
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return strings.Join(lines, "\n")
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
