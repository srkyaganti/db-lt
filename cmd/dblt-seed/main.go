// Command dblt-seed builds the dataset and writes its fingerprint.
//
//	dblt-seed -dsn ... -scale 0.02 -seed 42
//
// Deterministic: the same -seed and -scale produce byte-identical rows on any
// machine. That is what lets the two tiers be compared at all — see
// internal/seed.Fingerprint.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/srkyaganti/db-lt/internal/keys"
	"github.com/srkyaganti/db-lt/internal/seed"
)

func main() {
	var (
		dsn         = flag.String("dsn", envOr("DBLT_DSN", "postgres://dblt:dblt@localhost:55432/dblt?sslmode=disable"), "PostgreSQL DSN")
		scale       = flag.Float64("scale", 1, "dataset scale in (0,1]; 1 is the publishable dataset")
		seedVal     = flag.Uint64("seed", 42, "PRNG seed; recorded in the fingerprint")
		fingerprint = flag.String("fingerprint", "testdata/golden/seed-fingerprint.json", "where to write the fingerprint")
		keysOut     = flag.String("keys", "testdata/golden/keys.json", "where to write the frozen key set")
		verifyOnly  = flag.Bool("verify", false, "do not load; recompute the fingerprint and diff it against -fingerprint")
	)
	flag.Parse()

	if err := run(*dsn, *scale, *seedVal, *fingerprint, *keysOut, *verifyOnly); err != nil {
		fmt.Fprintf(os.Stderr, "dblt-seed: %v\n", err)
		os.Exit(1)
	}
}

func run(dsn string, scale float64, seedVal uint64, fpPath, keysPath string, verifyOnly bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plan, err := seed.At(scale)
	if err != nil {
		return err
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping: %w", err)
	}

	if !verifyOnly {
		fmt.Fprintf(os.Stderr, "seeding scale=%g seed=%d — %s rows planned\n",
			plan.Scale, seedVal, humanise(plan.TotalRows()))
		if !plan.Publishable() {
			fmt.Fprintf(os.Stderr, "  NOTE: scale != 1, so runs against this dataset are marked publishable=false\n")
		}

		start := time.Now()
		_, err := seed.Load(ctx, pool, plan, seedVal, func(table string, n int, d time.Duration) {
			rate := float64(n) / d.Seconds()
			fmt.Fprintf(os.Stderr, "  %-22s %10s rows  %7.1fs  %s rows/s\n",
				table, humanise(n), d.Seconds(), humanise(int(rate)))
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "load complete in %s\n", time.Since(start).Round(time.Second))

		// ANALYZE exactly once, here. If it ran again mid-benchmark — or if
		// autovacuum's analyze daemon ran — later variants would plan against
		// different statistics from earlier ones, and the difference would read as
		// driver overhead.
		fmt.Fprintf(os.Stderr, "vacuum (freeze, analyze)...\n")
		av := time.Now()
		if _, err := pool.Exec(ctx, `VACUUM (FREEZE, ANALYZE)`); err != nil {
			return fmt.Errorf("vacuum: %w", err)
		}
		fmt.Fprintf(os.Stderr, "  done in %s\n", time.Since(av).Round(time.Second))
	}

	fmt.Fprintf(os.Stderr, "computing fingerprint...\n")
	fp, err := seed.Compute(ctx, pool)
	if err != nil {
		return err
	}
	if verifyOnly {
		want, err := seed.LoadFingerprint(fpPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", fpPath, err)
		}
		// Take the seed and scale from the committed fingerprint, not from the
		// flags. The question -verify answers is "does this database hold the data
		// the committed fingerprint describes", and the fingerprint is the thing
		// that knows what scale it was made at. Stamping the flag defaults here
		// made `make verify` fail with "scale: 1 vs 0.002" on a correctly seeded
		// database — a false alarm on the gate that is supposed to catch real
		// divergence, which is the worst kind.
		fp.Seed, fp.Scale = want.Seed, want.Scale
		diffs := fp.Diff(want)
		if len(diffs) > 0 {
			fmt.Fprintf(os.Stderr, "FINGERPRINT MISMATCH against %s:\n", fpPath)
			for _, d := range diffs {
				fmt.Fprintf(os.Stderr, "  %s\n", d)
			}
			return fmt.Errorf("%d table(s) differ; the two databases do not hold the same data", len(diffs))
		}
		fmt.Fprintf(os.Stderr, "fingerprint matches %s across %d tables\n", fpPath, len(fp.Digests))
		return nil
	}

	fp.Seed, fp.Scale = seedVal, scale
	if err := fp.WriteFile(fpPath); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s\n", fpPath)

	// The frozen key set is written alongside the fingerprint, from the same plan
	// and the same seed. Both tiers must load the identical file: "the same keys
	// on both tiers" is what makes the cross-tier comparison mean anything.
	ks := keys.Build(plan, seedVal)
	if err := ks.WriteFile(keysPath); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s (hot set: customers %d-%d, orders %d-%d)\n",
		keysPath, ks.CustomerLo, ks.CustomerHi, ks.OrderLo, ks.OrderHi)
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func humanise(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}
