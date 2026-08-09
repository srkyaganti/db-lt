// Command dblt-bench runs the clean timing pass.
//
// One process per session. Within a session, every repetition runs all variants
// in a seeded permutation, so no variant is systematically early or late — paired
// subtraction across repetitions is only valid if the variants were interleaved,
// otherwise any drift over the session lands entirely in the delta.
//
// No profiling, no statement tracing, no pg_stat_statements sampling. Those live
// in dblt-profile, because a pgx QueryTracer and a GORM callback are not the same
// instrument and their overhead scales with statements-per-operation — leaving
// them on here would tax a four-statement path four times as hard as a
// one-statement path, which is exactly the class of defect this repo exists to
// avoid.
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/srkyaganti/db-lt/internal/keys"
	"github.com/srkyaganti/db-lt/internal/pool"
	"github.com/srkyaganti/db-lt/internal/results"
	"github.com/srkyaganti/db-lt/internal/runner"
	"github.com/srkyaganti/db-lt/internal/seed"
	"github.com/srkyaganti/db-lt/internal/stats"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/internal/suites"
	"github.com/srkyaganti/db-lt/internal/variants"
)

func main() {
	var (
		dsn        = flag.String("dsn", envOr("DBLT_DSN", "postgres://dblt:dblt@localhost:55432/dblt?sslmode=disable"), "PostgreSQL DSN")
		tier       = flag.String("tier", "L", "L (loopback) or C (RDS in the same AZ)")
		reps       = flag.Int("reps", 10, "repetitions; the standard requires >= 10 for a publishable run")
		scale      = flag.Float64("scale", 1, "the scale the database was seeded at")
		seedVal    = flag.Uint64("seed", 42, "PRNG seed")
		variantCSV = flag.String("variants", "all", "comma-separated variant names, or all")
		suiteCSV   = flag.String("suites", "all", "comma-separated suite ids, or all")
		rateScale  = flag.Float64("rate-scale", 1, "multiply every suite's offered rate")
		windowMul  = flag.Float64("window-scale", 1, "multiply every suite's measured window")
		outRoot    = flag.String("out", "results", "results root")
		runID      = flag.String("run-id", "", "run id; defaults to a timestamped one")
		keysPath   = flag.String("keys", "testdata/golden/keys.json", "frozen key set")
	)
	flag.Parse()

	if err := run(cfg{
		dsn: *dsn, tier: *tier, reps: *reps, scale: *scale, seed: *seedVal,
		variants: *variantCSV, suites: *suiteCSV,
		rateScale: *rateScale, windowMul: *windowMul,
		outRoot: *outRoot, runID: *runID, keysPath: *keysPath,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "dblt-bench: %v\n", err)
		os.Exit(1)
	}
}

type cfg struct {
	dsn, tier, variants, suites, outRoot, runID, keysPath string
	reps                                                  int
	scale, rateScale, windowMul                           float64
	seed                                                  uint64
}

func run(c cfg) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if c.runID == "" {
		c.runID = fmt.Sprintf("%s-tier%s", time.Now().UTC().Format("2006-01-02T15-04-05Z"), c.tier)
	}

	plan, err := seed.At(c.scale)
	if err != nil {
		return err
	}

	ks, err := keys.Load(c.keysPath)
	if err != nil {
		// Fall back to deriving them, but say so loudly: a published run must use
		// the committed set, because "the same keys on both tiers" is what makes
		// the cross-tier comparison mean anything.
		fmt.Fprintf(os.Stderr, "warning: %v\n  deriving the key set from the plan instead; "+
			"this run is not publishable\n", err)
		ks = keys.Build(plan, c.seed)
	}

	spec := pool.Pinned()
	if err := spec.Validate(); err != nil {
		return err
	}

	selVariants, err := selectVariants(c.variants)
	if err != nil {
		return err
	}
	selSuites, err := selectSuites(c.suites)
	if err != nil {
		return err
	}

	dir, err := results.Open(c.outRoot, c.runID)
	if err != nil {
		return err
	}

	env := results.NewEnv(c.runID, c.tier)
	env.Seed, env.Scale, env.RowCount = c.seed, c.scale, plan.TotalRows()
	env.Pool = spec.Describe()
	env.GitCommit, env.GitDirty = gitState()
	env.Libs = libraryVersions()
	env.PostgresImage = os.Getenv("POSTGRES_IMAGE")

	if !plan.Publishable() {
		env.NotPublishableBecause = append(env.NotPublishableBecause,
			fmt.Sprintf("scale is %g, not 1", c.scale))
	}
	if c.reps < 10 {
		env.NotPublishableBecause = append(env.NotPublishableBecause,
			fmt.Sprintf("reps is %d; the standard requires >= 10", c.reps))
	}
	if env.GitDirty {
		env.NotPublishableBecause = append(env.NotPublishableBecause,
			"the working tree is dirty")
	}
	env.Publishable = len(env.NotPublishableBecause) == 0

	fmt.Fprintf(os.Stderr, "run %s  tier=%s reps=%d scale=%g\n", c.runID, c.tier, c.reps, c.scale)
	fmt.Fprintf(os.Stderr, "  variants: %s\n  suites:   %s\n",
		strings.Join(names(selVariants), " "), strings.Join(suiteIDs(selSuites), " "))
	if !env.Publishable {
		fmt.Fprintf(os.Stderr, "  NOT PUBLISHABLE: %s\n", strings.Join(env.NotPublishableBecause, "; "))
	}

	// Open every variant once for the whole session. Reopening per repetition
	// would put connection setup inside the session and make the pool state a
	// function of repetition index.
	stores := map[string]store.Store{}
	defer func() {
		for _, s := range stores {
			s.Close()
		}
	}()
	for _, v := range selVariants {
		st, err := v.Factory(ctx, c.dsn)
		if err != nil {
			return fmt.Errorf("open %s: %w", v.Name, err)
		}
		stores[v.Name] = st
	}

	// Warm-up: read-only, excluded, and enough executions per connection that
	// PostgreSQL's custom-to-generic plan transition has settled. That switch
	// happens after the fifth execution of a prepared statement, per connection —
	// a short warm-up leaves the pool half-switched and produces bimodal latency
	// that looks exactly like driver overhead.
	fmt.Fprintf(os.Stderr, "warm-up...\n")
	for _, v := range selVariants {
		if err := warm(ctx, stores[v.Name], ks, spec); err != nil {
			return fmt.Errorf("warm %s: %w", v.Name, err)
		}
	}

	for rep := 1; rep <= c.reps; rep++ {
		// A seeded permutation per repetition. Recorded in env.json, because
		// paired subtraction is only valid if the variants were interleaved.
		order := permute(selVariants, c.seed, rep)
		env.VariantOrder = append(env.VariantOrder, names(order))

		for _, v := range order {
			for _, su := range selSuites {
				rate := su.DefaultRate * c.rateScale
				window := time.Duration(float64(su.Window) * c.windowMul)

				// A token unique to this window. Write suites embed it in order_no
				// (which is UNIQUE) and the cleanup deletes by it, so no two
				// windows can collide or clean up each other's rows.
				win := fmt.Sprintf("BENCH-%s-%s-%s-r%02d", shortID(c.runID), v.Name, su.ID, rep)

				res, err := runner.Run(ctx, runner.Config{
					Workers:    spec.LoadWorkers,
					RatePerSec: rate,
					Duration:   window,
					Seed:       c.seed + uint64(rep)*1000,
					OpTimeout:  5 * time.Second,
				}, su.Op(stores[v.Name], ks, win))
				if err != nil {
					return fmt.Errorf("%s/%s rep%d: %w", v.Name, su.ID, rep, err)
				}

				s := results.Sample{
					RunID: c.runID, Tier: c.tier, Variant: v.Name, Suite: su.ID,
					Rep: rep, Label: v.Name, StmtMode: spec.StmtMode(),
					Workers: spec.LoadWorkers, OfferedRatePerSec: rate, Seed: c.seed,
					KeptUp: res.KeptUp, MaxBacklogNS: res.MaxBacklogNS, Attempted: res.Attempted,
					Completed: res.Completed, Errors: res.Errors, ErrorsByKind: res.ErrorsByKind,
					DurationSec:   res.Elapsed.Seconds(),
					ThroughputOps: stats.Throughput(res.Completed, res.Elapsed),
					Summary:       stats.Summarise(res.SamplesNS),
					LatencyNS:     res.SamplesNS,
					SQLIdentical:  su.SQLIdentical,
					Mutating:      su.Mutating,
					Publishable:   env.Publishable,
				}
				// Always written, even when every operation failed.
				if err := dir.WriteSample(s); err != nil {
					return err
				}

				// Undo a mutating window before the next variant runs, so table
				// size does not grow with position in the schedule.
				if su.Cleanup != nil {
					if err := su.Cleanup(ctx, c.dsn, win); err != nil {
						return fmt.Errorf("cleanup %s/%s rep%d: %w", v.Name, su.ID, rep, err)
					}
				}

				flag := ""
				if !res.KeptUp {
					flag = "  KEPT-UP=false"
				}
				if res.Errors > 0 {
					flag += fmt.Sprintf("  errors=%d", res.Errors)
				}
				fmt.Fprintf(os.Stderr, "  rep%02d %-13s %-4s p50=%7.0fµs p95=%8.0fµs  %6.0f ops/s%s\n",
					rep, v.Name, su.ID,
					float64(s.Summary.P50NS)/1000, float64(s.Summary.P95NS)/1000,
					s.ThroughputOps, flag)
			}
		}
	}

	if err := dir.WriteEnv(env); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s\n", dir.Path)
	return nil
}

// warm exercises every connection in the pool, read-only, with enough repeats per
// statement to settle plan caching.
func warm(ctx context.Context, s store.Store, ks *keys.Set, spec pool.Spec) error {
	// Concurrency equal to the pool size, so every connection is touched. A
	// sequential warm-up hands the same connection back each time and leaves the
	// other fifteen cold — their setup then lands inside the measured window.
	errCh := make(chan error, spec.MaxConns)
	for i := int32(0); i < spec.MaxConns; i++ {
		go func(i int32) {
			r := rand.New(rand.NewPCG(uint64(i)+1, 99))
			for n := 0; n < 8; n++ { // > 5, so the generic-plan decision has settled
				if err := s.Ping(ctx); err != nil {
					errCh <- err
					return
				}
				if _, err := s.CustomerByID(ctx, ks.Customer(r)); err != nil {
					errCh <- err
					return
				}
				if _, err := s.OrderWithItems(ctx, ks.Order(r)); err != nil {
					errCh <- err
					return
				}
			}
			errCh <- nil
		}(i)
	}
	for i := int32(0); i < spec.MaxConns; i++ {
		if err := <-errCh; err != nil {
			return err
		}
	}
	return nil
}

func permute(in []variants.Entry, seedVal uint64, rep int) []variants.Entry {
	out := make([]variants.Entry, len(in))
	copy(out, in)
	r := rand.New(rand.NewPCG(seedVal, uint64(rep)))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func selectVariants(csv string) ([]variants.Entry, error) {
	if csv == "all" {
		return variants.All(), nil
	}
	var out []variants.Entry
	for _, n := range strings.Split(csv, ",") {
		e, err := variants.Get(strings.TrimSpace(n))
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func selectSuites(csv string) ([]suites.Suite, error) {
	if csv == "all" {
		return suites.All(), nil
	}
	var out []suites.Suite
	for _, id := range strings.Split(csv, ",") {
		s, ok := suites.ByID(strings.TrimSpace(id))
		if !ok {
			return nil, fmt.Errorf("unknown suite %q", id)
		}
		out = append(out, s)
	}
	return out, nil
}

func names(in []variants.Entry) []string {
	out := make([]string, len(in))
	for i, e := range in {
		out[i] = e.Name
	}
	return out
}

func suiteIDs(in []suites.Suite) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = s.ID
	}
	return out
}

func gitState() (string, bool) {
	commit, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", true
	}
	status, err := exec.Command("git", "status", "--porcelain").Output()
	if err != nil {
		return strings.TrimSpace(string(commit)), true
	}
	return strings.TrimSpace(string(commit)), len(strings.TrimSpace(string(status))) > 0
}

// libraryVersions reads the versions actually linked in, from the build info the
// toolchain embeds. Hardcoding them here would let go.mod and the recorded
// figures drift apart silently.
func libraryVersions() map[string]string {
	out := map[string]string{}
	for _, m := range buildDeps() {
		switch {
		case strings.HasPrefix(m.Path, "github.com/jackc/pgx"),
			strings.HasPrefix(m.Path, "gorm.io/"),
			strings.HasPrefix(m.Path, "github.com/jmoiron/sqlx"),
			strings.HasPrefix(m.Path, "github.com/uptrace/bun"):
			out[m.Path] = m.Version
		}
	}
	return out
}

// shortID keeps the window token inside the 32-character sanity limit for an
// order number while staying unique within a session.
func shortID(runID string) string {
	if len(runID) <= 8 {
		return runID
	}
	return runID[len(runID)-8:]
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
