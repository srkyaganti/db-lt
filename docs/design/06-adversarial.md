# db-lt — Adversarial Review Subsystem: Threat Model, Controls, and Verification

This subsystem owns four committed artifacts. Every control below lands in one of them; nothing here is advice.

| Artifact | Purpose |
|---|---|
| `cmd/db-lt-preflight/` | hard gate run at the top of `make bench`; writes `results/<run-id>/preflight.json`, exits non-zero on any environmental violation |
| `internal/guard/` | in-run invariant checks (`pool.go`, `pgstate.go`, `clock.go`, `ena.go`, `plan.go`); each sets a boolean taint flag on the sample file |
| `docs/RISKS.md` | this register, R1–R58, published in the repo; the post links to it |
| `docs/PREREGISTRATION.md` | claims + falsifiers, tagged `db-lt/prereg-2026-08-XX` **before** the first cloud run |

**Taint model.** No guard ever silently drops data. Each writes a named boolean into `samples/<variant>-<suite>-<rep>.json` (`checkpoint_in_window`, `pool_churn`, `plan_mixed`, `cache_miss`, `network_drift`, `ena_throttled`, `clock_step`). `cmd/report-generator` excludes tainted windows from headline numbers, and emits `reports/tainted.md` listing every exclusion with its reason and count. Exclusions are published, never hidden.

---

## Part 1 — BENCHMARK-STANDARD §14, item by item

### Silently invalidating

**R1. Swapping bytes-per-op and allocs-per-op**
*Manifests:* the reference harness assigned `(TotalAlloc delta)/n` (bytes) to `Allocs` and `(Mallocs delta)/n` (a count) to `Bytes`. Here the headline claim is "GORM allocates 4× more per query" — inverted, it becomes an accidental lie about the exact thing the blog pre-announced.
*Severity:* invalidating.
*Control:* allocation accounting is never derived from `MemStats` deltas. `internal/harness/alloc.go` reads `/gc/heap/allocs:bytes` and `/gc/heap/allocs:objects` from `runtime/metrics` at window boundaries; the struct is `type Alloc struct { BytesPerOp float64; ObjectsPerOp float64 }` — no `uint64` pair that can be transposed positionally, and the JSON keys are `bytes_per_op` / `allocs_per_op` written by field name.
*Verified:* `internal/harness/alloc_test.go::TestAllocMagnitudes` asserts `ObjectsPerOp` ∈ [5, 5000] and `BytesPerOp` ∈ [200, 500000] and `BytesPerOp > ObjectsPerOp * 8` for every committed sample file in `results/`. Runs in CI over the dataset, so a transposition in a *published* run fails the build.

**R2. Connection pools at library defaults**
*Manifests:* this is the thesis of the post, so it must not also be a defect. `pgxpool.New` gives `MaxConns = max(4, NumCPU)`; `gorm.Open` inherits `database/sql` defaults `MaxIdleConns=2`, `MaxOpenConns=0` (unbounded). At 16 workers, GORM opens ~14 connections and closes 14 back to 2 on every quiescent moment — a TCP+TLS+startup-packet round trip inside the measured window.
*Severity:* invalidating (and the whole point).
*Control:* one literal, `internal/harness/pool.go`:
```go
var Pinned = PoolConfig{
    MaxConns: 16, MinConns: 16,
    MaxConnLifetime:   24 * time.Hour, // NOT 0: pgxpool substitutes 1h for zero
    MaxConnIdleTime:   24 * time.Hour, // NOT 0: pgxpool substitutes 30m for zero
    HealthCheckPeriod: 24 * time.Hour, // NOT 0: puddle substitutes 1m for zero
}
```
Every variant's `Open` takes this value; `database/sql` variants map it to `SetMaxOpenConns(16)/SetMaxIdleConns(16)/SetConnMaxLifetime(24h)/SetConnMaxIdleTime(24h)`. `ladder/v0` is the *only* place defaults are allowed, and it is labelled "library defaults, both sides" in the report.
*Verified:* `verify:poolcfg` opens all seven variants, reads back `pool.Config()` / `db.Stats()`, and asserts equality against `Pinned`. In-run, `guard.Pool` samples `pgxpool.Stat().NewConnsCount()` and `sql.DBStats{MaxIdleClosed, WaitCount}` at window open/close; any increase sets `pool_churn: true`.

**R3. Sharing a `*rand.Rand` across workers**
*Manifests:* seven variants × 16 workers, one shared `rng` in the suite closures → `-race` failure and `-seed 42` non-reproducibility, so the argument sequence differs between GORM and sqlc runs and they touch different rows.
*Severity:* invalidating.
*Control:* arguments are **not generated during the run at all**. `internal/harness/args.go` precomputes, before the timed window, a `[]Args` of length `count` per worker from `rand.New(rand.NewPCG(seed, uint64(workerID)))`. The timed region contains only `repo.Call(ctx, args[i])`.
*Verified:* `go test -race ./...` in CI; plus `verify:determinism` runs the arg generator twice at seed 42 and diffs the SHA-256 of the serialised arg stream against `testdata/golden/args-<suite>-w<N>.sha256`.

**R4. Conversion cost inside the measured operation**
*Manifests:* the reference repo ran `big.Rat.SetFloat64 → FloatString(10) → pgtype.Numeric.Scan` inside every sqlc write op while GORM passed a bare `float64` — the two slowest suites were contaminated *against* the side the author expected to win. Same trap on the read side: sqlc returns `pgtype.Numeric`/`pgtype.Text` and the reference `Store` converted them to `float64`/`string` inside the op to satisfy the shared interface.
*Severity:* invalidating; and here it would silently invert the headline.
*Control:* two structural decisions. (a) **Money is `BIGINT` minor units** (`price_cents BIGINT NOT NULL`), never `NUMERIC` — no decimal conversion exists on any path. (b) The shared interface returns each variant's **native** row type behind a generic:
```go
type Repo[C, P, O any] interface {
    GetCustomer(ctx context.Context, id int64) (C, error)
    ...
}
```
Normalisation to the golden comparison type happens in `internal/verify`, which runs under `make verify`, never under `make bench`. The timed region is exactly `t0 := clock.Now(); v, err := r.GetCustomer(ctx, a.ID); d := clock.Since(t0)`.
*Verified:* `verify:notax` is a `go/ast` test over `variants/*/repo.go` that fails on any call to `strconv.*`, `big.*`, `fmt.Sprintf`, or `json.Marshal` lexically between the clock calls; and `guard.Alloc` asserts the per-op allocation delta of `pgx-raw` on `S1` is within 3× of a hand-written `pgconn` floor recorded in `testdata/golden/alloc-floor.json`.

**R5. Warm-up that mutates state**
*Manifests:* warming `W1_InsertOrder` grows `orders` before the next variant reads it; whichever variant runs first measures a smaller table, a different plan, and a colder `order_items` index.
*Severity:* invalidating.
*Control:* warm-up is read-only — `S1`, `S2`, `S3` only — even for write suites, because the purpose of warm-up here is connection establishment and per-connection plan/statement-cache settling, not row caching for the mutating path. State restoration is `internal/harness/restore.go`:
```sql
-- once per repetition, before any variant runs
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='dblt';
DROP DATABASE dblt;
CREATE DATABASE dblt TEMPLATE dblt_template;
```
Template restore is a file copy, works identically on Docker and RDS, and reproduces byte-identical relfrozenxid, visibility map, free space map, bloat, and `pg_statistic`. `restore_duration_sec` and `template_oid` go into the sample file.
*Verified:* `guard.PgState` records `pg_class.reltuples` and `pg_relation_size()` for all 8 tables at window open; the report asserts the *first* window of every rep has identical values across variants, and plots latency vs `rows_before_window` in `charts/growth-trend.svg` — a non-flat line is a published failure, not a hidden one.

**R6. Single-threaded warm-up on a pooled resource**
*Manifests:* one goroutine warming a 16-connection pool establishes exactly one connection; the other 15 TCP handshakes (plus TLS on Tier C, ~1 ms each) land in the first 15 measured samples. `max_ns` 7.5 ms against `min_ns` 118 µs — exactly the reference repo's signature.
*Severity:* invalidating for p99, distorting for p50.
*Control:* `func WarmPool(ctx context.Context, v Variant, cfg PoolConfig) error` spawns `cfg.MaxConns` goroutines, each acquires a connection, issues `SELECT 1`, then blocks on a `sync.WaitGroup` barrier so **all 16 are held simultaneously** — the pool cannot satisfy them by reusing one. It then runs every statement in the suite set 8× per connection (R24) before releasing.
*Verified:* `guard.Pool` asserts `NewConnsCount()` delta == 0 and `pg_stat_database.numbackends == 16 + 1` (the RTT probe) across the timed window; violation sets `pool_churn: true`. `internal/harness/warm_test.go` asserts `max/min < 20` on a local S1 window.

**R7. `continue` on error without writing a result**
*Manifests:* the reference repo produced eleven sqlc files and zero GORM files, because one error per suite skipped the write. In db-lt with seven variants this reads as "the author couldn't get Bun to work."
*Severity:* invalidating (dataset shape lies).
*Control:* `runner.Run` has exactly one exit path and it always writes the sample file. Errors are counted into `errors_by_class map[string]int` and the file is written with `count` = attempted, `completed` = successful. A window with `completed == 0` still produces a file with `errors_by_class` populated.
*Verified:* `verify:coverage` in the report generator asserts `len(results/<run-id>/samples/) == variants × suites × reps` and fails `make report` on any gap. CI runs a fault-injection test (`internal/harness/runner_test.go::TestAllOpsFailStillWrites`) with an op that always errors.

**R8. Matching driver error strings literally**
*Manifests:* four distinct sentinels across seven variants — `pgx.ErrNoRows`, `sql.ErrNoRows`, `gorm.ErrRecordNotFound`, and Bun's `sql.ErrNoRows` passthrough. Literal string matching on `"no rows in result set"` makes GORM's happy path a counted error and, in the reference repo, deleted whole suites.
*Severity:* invalidating.
*Control:* `internal/errs/classify.go`:
```go
func Class(err error) string // "" | "no_rows" | "timeout" | "conn" | "constraint" | "other"
```
implemented with `errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound)` and `*pgconn.PgError` code inspection via `errors.As`. No `err.Error()` string ever appears in a comparison.
*Verified:* `verify:errclass` is a `go/ast` test that fails on any `BinaryExpr` whose operand is a `CallExpr` to `.Error()`, and on any `strings.Contains(err.Error(), …)`, anywhere outside `internal/errs`. Plus a table test that feeds one real error of each class from each of the seven variants through `Class` and asserts the mapping.

**R9. Closed-loop generator answering an open-loop question**
*Manifests:* GORM's `Preload` issues 3 round trips where `json_agg` issues 1. Under a closed loop, GORM simply completes fewer operations and its *per-operation latency* looks similar — the extra round trips are absorbed as reduced throughput and never appear as latency. The system looks best exactly when it is worst.
*Severity:* invalidating for the headline claim.
*Control:* `internal/harness/openloop.go`. A single scheduler goroutine emits intended send times on a **fixed absolute schedule** (`intended[i] = start.Add(time.Duration(i) * interval)`, no accumulation), workers consume from a buffered channel, and latency is `completedAt.Sub(intended)`. Rate ladder `RATE ∈ {500, 2000, 8000}` ops/s. `kept_up = false` if channel depth exceeds `rate` (one second of backlog) for more than 1 s at any point.
*Verified:* `internal/harness/openloop_test.go` asserts that with an op sleeping 2× the interval, reported p99 grows without bound and `kept_up == false`. Report generator refuses to print a percentile from a `kept_up == false` window without the literal string "did not keep up" in the same cell.

**R10. `ReadMemStats` in a sampling loop**
*Manifests:* the reference harness called `runtime.GC()` + `ReadMemStats` around the concurrent section. Two forced STWs bracketing the window, and every goroutine's allocations attributed to the op count.
*Severity:* distorting (and structurally invalid attribution).
*Control:* `runtime.ReadMemStats` and `runtime.GC` are banned outside `internal/profile/`, which only `make profile` links. Continuous capture is `runtime/metrics` sampled at 250 ms into a preallocated ring (`internal/harness/tsdb.go`), flushed to `timeseries.csv`.
*Verified:* `verify:noreadmemstats` — AST test over all packages except `internal/profile`. CI additionally asserts `go build -o /dev/null ./cmd/db-lt-bench` produces a binary in which `runtime.ReadMemStats` is absent from `go tool nm` output.

### Reproducibility

**R11. Percentiles without raw arrays**
*Manifests:* `notes-on-performance.mdx` already promises readers full arrays and the reference repo never wrote one; shipping db-lt without them repeats a published correction.
*Severity:* invalidating (credibility).
*Control:* `samples/<variant>-<suite>-<rep>.json.gz` carries `latency_ns []int64` in completion order (not sorted) plus a parallel `intended_offset_ns []int64`. 7 variants × 6 suites × 10 reps × ~20k samples ≈ 8.4M int64 ≈ 25 MB gzipped. Committed.
*Verified:* `verify:rawarrays` asserts `len(latency_ns) == completed` in every committed file, and that `summary.json` percentiles recompute from the arrays to within 1 ns.

**R12. `results/` gitignored or no VCS**
*Severity:* invalidating.
*Control:* `.gitignore` contains an explicit negation block and a comment; `results/` and `profiles/` are committed. Published runs are annotated tags `db-lt/2026-08-XX-runN` whose message records instance type, AMI, tier, and the headline number.
*Verified:* CI job `dataset-present` runs `git check-ignore -v results profiles` and fails if either is ignored; and asserts `git tag --list 'db-lt/*'` contains a tag whose commit matches every `env.json.git_commit` under `results/`.

**R13. Floating container tags**
*Manifests:* `postgres:16-alpine` in the reference compose file, plus `postgres:17` on Tier L against RDS 17.x on Tier C — a silent minor-version mismatch across the two tiers whose disagreement is a headline finding.
*Severity:* invalidating for the cross-tier comparison.
*Control:* `compose.yml` pins `postgres:17.5-bookworm@sha256:<digest>`; RDS pins `engine_version = "17.5"` with `auto_minor_version_upgrade = false`. Alpine is rejected (musl allocator differs from the glibc build RDS uses).
*Verified:* `verify:digests` regex-fails any `image:` line without `@sha256:`. `guard.PgState` records `SHOW server_version_num` per tier and `cmd/report-generator` **refuses** to emit a cross-tier chart if the two differ.

**R14. `data "aws_ami"` with `most_recent = true`**
*Severity:* invalidating.
*Control:* `infra/main.tf` takes `ami_id` as a required variable; each published run commits `infra/runs/<run-id>.tfvars` with the literal ID.
*Verified:* CI greps `infra/**/*.tf` for `most_recent` and for `data "aws_ami"` and fails on either.

**R15. Partial environment capture**
*Manifests:* the §5 field list is written for a pure-Go benchmark; a database benchmark needs a second fingerprint or the run is not reproducible.
*Severity:* invalidating.
*Control:* `env.json` carries the full §5 set plus a `database` object: `{tier, server_version, server_version_num, settings: {…all 41 pinned GUCs…}, extensions, parameter_group, instance_class, storage_type, iops, throughput, az, tls: {enabled, version, cipher}, template_oid, seed_fingerprint}`. Pinned GUCs are read with `SELECT name, setting, source, pending_restart FROM pg_settings WHERE name = ANY($1)`.
*Verified:* `cmd/db-lt-preflight` diffs the live GUC set against `infra/pg/expected-settings.json` and exits non-zero on any mismatch or on `pending_restart = true` for any row (see R33).

**R16. Publishing a smoke run**
*Manifests:* the reference results are `count=1000` in a 42 ms window with a quoted p99. Under time pressure at 2–3 hours of cloud budget, this is the failure that actually happens.
*Severity:* invalidating.
*Control:* `make bench` refuses to write to `results/<run-id>/` unless `completed ≥ 10000` per (variant, suite) aggregated across reps **and** `reps ≥ 10` **and** each window ≥ 10 s. `SHORT=1` runs write to `results/short-<run-id>/`, which `cmd/report-generator` refuses to read (hard error naming the directory).
*Verified:* CI runs `make bench SHORT=1 && make report` and asserts the report generator errors with `refusing to publish from short run`; and `verify:samplesize` over committed results.

**R17. Committed build output**
*Manifests:* 52 MB of stripped-nothing binaries at the reference repo root.
*Severity:* cosmetic, but fatal to the "read as a work sample" purpose.
*Control:* `.gitignore` covers `bin/` and `/db-lt*`; all binaries build to `bin/`.
*Verified:* CI runs `git ls-files | xargs -I{} file {} | grep -E 'ELF|Mach-O'` and fails on any hit; plus fails on any tracked file > 1 MB that is not `*.gz` or `*.pprof`.

**R18. Two definitions of the same statistic**
*Manifests:* the reference repo computes throughput twice — `n / Σ(sample durations)` in `stats.go` and `n / wall_elapsed` in `runner.go`, the first silently overwritten. With 16 workers those differ by ~16×.
*Severity:* invalidating (a 16× reporting error is indistinguishable from a real finding).
*Control:* one exported function, `func Throughput(completed int, wall time.Duration) float64`, documented in `docs/METHODOLOGY.md` as wall-clock completions ÷ window elapsed. Percentiles: linear interpolation between order statistics, `func Percentile(sorted []int64, p float64) float64`, method named in the methodology doc.
*Verified:* `verify:onestat` — AST test asserting exactly one function in the module returns a value assigned to a field named `*hroughput`/`qps`, and that no expression divides by a sum of durations.

**R19. Documented commands that don't work**
*Manifests:* the reference `Makefile report` target references filenames the runner never writes, and the README gives a third invocation.
*Severity:* cosmetic, lethal on HN.
*Control:* every command in `README.md` and `docs/*.md` lives in a fenced block tagged ```` ```console ```` with a `$ ` prefix.
*Verified:* CI job `docs-exec` extracts every `console` block with `internal/doctest` and executes it inside the Tier L container, asserting exit 0. A block that must not run in CI is tagged ```` ```console-noci ```` and CI counts them — the count is asserted against a committed number so exemptions can't grow silently.

**R20. Hardcoded magic sizes matched to seed data**
*Manifests:* `IDRange(100000)`, `IDRange(1000000)`, `IDRange(500000)` hardcoded in the reference suite file. Reseed at a different scale and the benchmark silently queries mostly-missing IDs — every variant then measures index probes that return no rows, which is *faster*, and the whole result set is meaningless while looking healthy.
*Severity:* invalidating, and invisible.
*Control:* `internal/harness/keyspace.go` loads `SELECT min(id), max(id), count(*) FROM <table>` at startup for the four keyed tables and cross-checks against `testdata/golden/seed-fingerprint.json`. Mismatch is `log.Fatal`, not a clamp.
*Verified:* `guard.PgState` additionally asserts, per window, that `no_rows` errors are ≤ 0.1% of `completed` for suites declared `expects_rows: true` in `internal/suites/registry.go`; above that the window is tainted `keyspace_miss`.

### Framing

**R21. Adversarial configuration not stated loudly**
*Manifests here, concretely — six choices, all defensible, all fatal if buried:* per-table `autovacuum_enabled=false`; the whole database resident in `shared_buffers`; `synchronous_commit` run as an explicit axis; `idx_products_price` dropped so updates are HOT-eligible; the GORM logger set to `logger.Discard`; the statement-counting tracer disabled in the clean pass.
*Severity:* framing — gets the post shredded.
*Control:* `docs/ADVERSARIAL.md` lists all six with a one-line justification each; `cmd/report-generator` reads that file's YAML front matter and emits the list verbatim as section 2 of `reports/report.md`, before any number. The post's first third reproduces it.
*Verified:* `verify:adversarial` asserts every key in `docs/ADVERSARIAL.md` front matter corresponds to a GUC or config value actually present in `env.json`, and vice versa — a config the author changed but didn't declare fails the build.

**R22. Not saying when variants share an implementation**
*Manifests:* `gorm-raw`, `sqlx-stdlib`, and `pgx-raw` execute byte-identical SQL for `S3` and `C2`. Those suites measure row scanning and `database/sql` overhead, not ORM query strategy. In the reference repo five of six "complex" suites were in this class and it was never said.
*Severity:* framing — this is *the* strawman accusation.
*Control:* mechanical, not editorial. Every window resets and dumps `pg_stat_statements`; the report generator groups variants by the multiset of `queryid` values observed in that window and auto-emits, per suite: *"In C2, variants {pgx-raw, sqlx-stdlib, gorm-raw} issued identical SQL (queryid 8814…, 1 call/op). The delta between them is scan and mapping cost only."* No human writes that sentence.
*Verified:* `verify:sqlidentity` compares the observed queryid multiset per (variant, suite) against `testdata/golden/queryids.json` and fails on drift, so a query someone edited can't silently leave or join an identity group.

**R23. A caveat that changes the conclusion presented as a footnote**
*Manifests:* the exact failure already corrected on the blog — 4–9 µs deltas from a ~1 µs instrument. Here: a 3 µs driver difference behind Tier C's ~400 µs RTT, or a Tier L delta smaller than the A/A floor.
*Severity:* framing, and it is the author's known repeat offence.
*Control:* the report generator computes the A/A 95% CI first, and any delta whose CI overlaps it is rendered in the same table cell as `indistinguishable (A/A floor ±X µs)` — the number is not printed alone anywhere. For Tier C, every latency cell renders `total / minus concurrent RTT p50` side by side.
*Verified:* `internal/report/render_test.go` feeds a synthetic result set with a sub-floor delta and asserts the rendered markdown contains `indistinguishable` and does **not** contain a bare `×` speedup token for that row.

---

## Part 2 — Failure modes §14 does not cover

### 2.1 Postgres plan stability

**R24. Generic vs custom plan switching after five executions of a prepared statement.**
*Manifests:* this collides head-on with `ladder/v2`. `plan_cache_mode=auto` (the default) builds a custom plan for the first 5 executions of a prepared statement, then a generic plan if the generic estimate is not worse than the average custom cost. The switch is **per connection, per prepared statement**. So: (a) with a short warm-up, some of the 16 connections cross the threshold inside the timed window and others don't — bimodal latency attributed to the driver; (b) `S3_ListOrdersByCustomer` and `C1` have skewed `customer_id` distributions, so the generic plan can be materially worse than the custom one and v2 shows *regression* that reads as "prepared statements are slow"; (c) `QueryExecModeExec` variants never prepare and never see this at all, so v2's delta is partly a planner effect and partly a parse-avoidance effect, conflated.
*Severity:* invalidating for the v2 rung specifically.
*Control:* three parts. (1) Warm-up executes every statement **8 times per connection** (> 5), so the generic/custom decision has settled for all 16 connections before the clock starts. (2) `plan_cache_mode` becomes an explicit published axis: v2 is run at `auto` and again at `force_custom_plan`, and the difference between them is reported as its own line item, `reports/plancache.md`. (3) Per-window capture:
```sql
SELECT name, statement, generic_plans, custom_plans FROM pg_prepared_statements;
```
from each pooled connection at window close, written to `results/<run-id>/plancache-<variant>-<rep>.json`.
*Verified:* `guard.Plan` sets `plan_mixed: true` on any window where a statement shows both `generic_plans > 0` and `custom_plans > 0` *within the window* (deltas, not totals). The report excludes `plan_mixed` windows from headlines and states the exclusion count. `internal/guard/plan_test.go` asserts the guard fires on a deliberately 3-execution warm-up.

**R25. Plan flips between variants or between reps.**
*Manifests:* `C2_TopSelling` and `C3_CustomerOrderHistory` sit near a hash-join/nested-loop boundary. A flip between variant A's window and variant B's window produces a 4× "ORM overhead" that is entirely a planner decision.
*Severity:* invalidating.
*Control:* plan fingerprinting. `cmd/db-lt-verify` runs `EXPLAIN (FORMAT JSON, COSTS OFF, BUFFERS OFF)` for each of the 6 suite queries with the canonical parameter set from `testdata/golden/plan-params.json`, canonicalises the JSON to the tuple sequence `(Node Type, Relation Name, Index Name, Join Type, Strategy)` in tree order, and hashes it. Golden file `testdata/golden/plans/<suite>.planhash`.
*Verified:* `verify:plans` in CI (Tier L) and inside `db-lt-preflight` (both tiers) — a changed hash is a hard failure with a diff of the two canonical trees. In-run, `pg_stat_statements` `shared_blks_hit + shared_blks_read` per call is recorded per window; a >2× shift in blocks-per-call between variants on the same suite taints the window `plan_drift`.

**R26. ANALYZE timing and statistics drift.**
*Manifests:* write suites change `orders`/`order_items` cardinality; if anything ever runs `ANALYZE` mid-run (autovacuum's analyze daemon, or a manual one), later variants plan against different statistics.
*Severity:* invalidating.
*Control:* `VACUUM (FREEZE, ANALYZE)` runs **exactly once**, on `dblt_template`, at seed time, with `default_statistics_target = 100` recorded. All 8 tables get `ALTER TABLE … SET (autovacuum_enabled = false, toast.autovacuum_enabled = false)`. Per-rep template restore reproduces the identical `pg_statistic`.
*Verified:* per-window fingerprint
```sql
SELECT md5(string_agg(schemaname||tablename||attname||coalesce(n_distinct::text,'')||
       coalesce(null_frac::text,''), '|' ORDER BY tablename, attname))
FROM pg_stats WHERE schemaname='public';
```
written to the sample file as `stats_fingerprint`; the report asserts one distinct value per repetition and fails otherwise.

**R27. Autovacuum disabled → unbounded bloat inside a rep.**
*Manifests:* R26's control creates this one. 7 variants × 2 write suites × 5 s × 2000 ops/s ≈ 70k dead/new tuples per rep on `orders`, plus non-HOT index churn.
*Severity:* distorting (late-ordered variants in a rep pay a bloat tax).
*Control:* (a) restore per rep bounds growth to ~1.4% of a 5M-row table; (b) variant order within a rep is a seeded permutation (`rand.New(rand.NewPCG(seed, uint64(rep))).Perm(8)`), recorded as `variant_order` in `env.json`, so any residual bloat effect is unbiased across variants; (c) `products` gets `fillfactor=90` and `idx_products_price` is dropped so the UPDATE suite is HOT-eligible.
*Verified:* `reports/order-effect.txt` regresses per-window p50 on ordinal position within the rep and publishes the slope and its CI. A slope whose CI excludes zero is a published caveat. `guard.PgState` records `pg_stat_user_tables.n_dead_tup` per window.

### 2.2 Buffer cache and I/O state

**R28. The first variant warms the cache for the second.**
*Manifests:* after a template restore, all 8 tables are cold in both `shared_buffers` and the OS page cache. Variant 1 of the rep pays every page fault; variants 2–7 run warm. With `pgx-raw` alphabetically or structurally first, the ORM wins by an artifact.
*Severity:* invalidating.
*Control:* deterministic prewarm after every restore, before any variant:
```sql
CREATE EXTENSION IF NOT EXISTS pg_prewarm;
SELECT pg_prewarm(c.oid, 'buffer')
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname='public' AND c.relkind IN ('r','i')
ORDER BY c.relname;
```
plus per-variant read-only warm-up (R6). `shared_buffers = 8GB` against a ~5 GB database, so the whole working set is resident and prewarm is idempotent.
*Verified:* `guard.PgState` snapshots `pg_stat_io` before/after each window and asserts `sum(reads) WHERE context='normal' AND object='relation'` == 0. Nonzero sets `cache_miss: true`. `pg_buffercache` occupancy per relation is written once per rep to `results/<run-id>/buffercache-rep<N>.json`.

**R29. "This is just a memory benchmark."**
*Manifests:* R28's control makes it exactly that, and an HN commenter will say so in the first ten comments.
*Severity:* framing.
*Control:* say it first and make it the point. `docs/ADVERSARIAL.md` states: *the database is deliberately fully resident, because the question is driver and mapping CPU, and disk I/O would swamp it.* Then add the honest counterweight as a second data point rather than a defence: suite `S1` runs at two key distributions — `s1_hot` (keys drawn from a 1% Zipf-hot subset) and `s1_spread` (uniform over all 5M product keys) — both resident but with different TLB/L3 and buffer-mapping-lock behaviour. Tier C's networked storage plus its RTT is the realistic counterpart, and the tier disagreement is the headline.
*Verified:* the `key_distribution` field is required in every sample file; the report emits both distributions in the hero chart and `verify:suites` fails if a suite omits it.

**R30. `shared_buffers` vs OS page cache double-counting.**
*Manifests:* Tier L Docker Postgres shares the host page cache with the benchmark process's own memory; a large Go heap in one variant evicts Postgres pages, penalising it.
*Severity:* distorting.
*Control:* size for slack — c7i.4xlarge (32 GiB): `shared_buffers=8GB`, `effective_cache_size=16GB`, database ~5 GB, Go heap capped at `GOMEMLIMIT=2GiB`. Postgres container gets `--cpuset-cpus=0-3 --memory=16g`, bench process `taskset -c 4-7` with `GOMAXPROCS=4`. Transparent hugepages set to `never` (Postgres guidance), swap off.
*Verified:* preflight asserts `/sys/kernel/mm/transparent_hugepage/enabled` is `[never]`, `swapon --show` is empty, the cgroup cpuset of the Postgres container is `0-3`, and the bench process's `sched_getaffinity` is `{4,5,6,7}`. `cpuset_client` and `cpuset_server` are recorded in `env.json`.

**R31. Client/server CPU contention on Tier L.**
*Manifests:* co-resident Postgres means a driver that burns more client CPU also steals from the server. That is *not* the effect being claimed; it inflates the ORM penalty superlinearly.
*Severity:* distorting, potentially by a lot at 8000 ops/s.
*Control:* the cpuset partition above (4 dedicated cores each, hyperthreading off, so no sibling sharing). Client CPU per variant is measured directly rather than inferred: `getrusage(RUSAGE_SELF)` deltas across the window → `client_cpu_user_sec`, `client_cpu_sys_sec` in the sample file; server CPU from `pg_stat_statements.total_exec_time` summed over the window.
*Verified:* the report emits `charts/cpu-split.svg` — client CPU-per-op vs server CPU-per-op, stacked, per variant. If any variant's client cores exceed 90% utilisation the window is tainted `client_saturated`; that is the honest statement of "the client, not the database, was the bottleneck."

### 2.3 Checkpoints, WAL, full-page writes

**R32. A checkpoint stall landing inside one variant's window.**
*Manifests:* a 5 s write window is a perfect target. Default `checkpoint_timeout=5min`, and `max_wal_size` exhaustion triggers a requested checkpoint. Whichever variant is unlucky eats the write storm and its p99 doubles. On RDS with gp3 this is worse because checkpoint writes contend with the same provisioned IOPS budget.
*Severity:* invalidating for tail latency.
*Control:* (a) `checkpoint_timeout=1h`, `max_wal_size=64GB`, `checkpoint_completion_target=0.9`, `bgwriter_lru_maxpages=1000` — identical GUC set on both tiers, in `infra/pg/expected-settings.json` and the RDS parameter group; (b) an explicit `CHECKPOINT;` plus 2 s settle immediately before **every** window, so every variant starts from the same WAL and dirty-buffer state and every variant pays the same first-touch full-page-write tax.
*Severity of the FPW detail:* the first write to each page after a checkpoint emits a full page image (~8 KB of WAL vs ~100 bytes). Pre-checkpointing every window makes that cost uniform instead of random.
*Verified:* `guard.PgState` diffs `pg_stat_checkpointer` (`num_timed`, `num_requested`, `write_time`, `sync_time`) and `pg_stat_wal` (`wal_records`, `wal_fpi`, `wal_bytes`) across each window. Any `num_timed + num_requested` delta > 0 sets `checkpoint_in_window: true`. `wal_fpi` per op is published per variant; a cross-variant spread > 20% on the same suite sets `fpw_skew: true`.

**R33. `synchronous_commit` making write suites an fsync benchmark.**
*Manifests:* with `synchronous_commit=on`, every GORM `Create` (wrapped in its own transaction) costs one fsync; a pgx write outside a transaction costs one fsync too — but a pgx `Batch` of 10 in one transaction costs one fsync for ten writes. The v3 rung then measures fsync amortisation, not batching CPU, and on RDS's networked storage the fsync is ~1 ms and swamps everything.
*Severity:* invalidating for the write and batching claims.
*Control:* `synchronous_commit` is an explicit axis with both values published: `on` (realistic, headline for Tier C) and `off` (isolates driver CPU, headline for Tier L). Declared in `docs/ADVERSARIAL.md`. Independently, R38 forces every variant's write to be *one explicit transaction of the same shape*, so fsync counts match by construction at a given batch size.
*Verified:* `synchronous_commit` is a required field in `env.json.database.settings`; the report generator refuses to plot two windows with different values on the same chart. Fsync count per op is cross-checked as `pg_stat_wal.wal_sync` delta ÷ completed and asserted equal (±5%) across variants within a suite; inequality sets `fsync_skew: true`.

**R34. RDS parameter group changes that never applied.**
*Manifests:* `shared_buffers`, `max_connections`, and `shared_preload_libraries` are static parameters. Terraform applies the group, the instance reports success, and the values sit in `pending-reboot`. The entire Tier C run then executes against RDS defaults while `env.json` records the *intended* values from Terraform outputs.
*Severity:* invalidating, and completely silent.
*Control:* `env.json.database.settings` is populated **only** from a live `pg_settings` query, never from Terraform variables. `cmd/db-lt-preflight` fails on `SELECT count(*) FROM pg_settings WHERE pending_restart` > 0 and on any diff against `infra/pg/expected-settings.json`.
*Verified:* preflight, blocking `make bench`. `infra/` additionally sets `apply_immediately = true` and a `null_resource` that waits for `describe-db-instances --query 'DBInstances[0].DBParameterGroups[0].ParameterApplyStatus'` == `in-sync`.

### 2.4 Connections, pools, and RDS behaviour

**R35. TLS asymmetry between variants.**
*Manifests:* pgx defaults to `sslmode=prefer`; `lib/pq`-lineage code defaults to `require`; Bun's `pgdriver` defaults differently again. On RDS with `rds.force_ssl=1` all get TLS, but on Tier L with a mixed DSN one variant could run plaintext and another TLS — a per-byte crypto cost attributed to the ORM.
*Severity:* invalidating.
*Control:* one DSN builder, `func dsn.Build(t Tier) string`, with `sslmode` always explicit: `disable` on Tier L, `verify-full` with a pinned RDS CA bundle on Tier C. No variant constructs its own DSN.
*Verified:* every variant, at warm-up, runs `SELECT ssl, version, cipher FROM pg_stat_ssl WHERE pid = pg_backend_pid()` and writes it to the sample file; `guard.Pool` fails the run if the tuple differs across variants. Tier L additionally runs one labelled TLS-on pass so the TLS tax is a published number rather than a confound.

**R36. RDS Proxy or any connection multiplexer.**
*Manifests:* RDS Proxy pins a session to a backend as soon as a session-level feature (including a named prepared statement) is used, silently converting the pool into a serialised queue and destroying the v2 rung.
*Severity:* invalidating.
*Control:* no RDS Proxy, no PgBouncer, no pooler of any kind. The client connects directly to the instance endpoint. Stated in `docs/ADVERSARIAL.md` with the reason.
*Verified:* preflight asserts the resolved endpoint hostname matches `describe-db-instances[0].Endpoint.Address`, and `infra/` contains no `aws_db_proxy` resource (CI grep).

**R37. RDS connection limits and background connections.**
*Manifests:* `max_connections` on RDS defaults to `LEAST({DBInstanceClassMemory/9531392}, 5000)` — a memory-derived expression that changes if the instance class ever changes, and is not a recordable constant. Separately, RDS runs its own monitoring backends.
*Severity:* cosmetic here (16 connections), but the derived value breaks `env.json` reproducibility.
*Control:* pin `max_connections = 200` literally in the parameter group.
*Verified:* it appears in `expected-settings.json`; preflight also records `SELECT count(*) FROM pg_stat_activity WHERE backend_type='client backend'` at run start and asserts it equals `17` (16 pool + 1 RTT probe) at every window boundary.

### 2.5 Statement caching — the strawman axis

**R38. "pgx's statement cache structurally advantages sqlc, and you didn't give GORM the same thing."**
*Manifests:* this is the single most likely substantive HN objection, and the naive version of the benchmark deserves it. The facts that must be designed around: pgx v5's default `QueryExecMode` is `QueryExecModeCacheStatement` — automatic server-side prepare **plus binary result format**. `gorm.io/driver/postgres` v1.6 runs on `pgx/v5/stdlib`, so GORM *already inherits* pgx's per-connection statement cache even with `PrepareStmt: false` — provided the rendered SQL text is stable. Where GORM actually loses is variable-arity SQL: `Preload` renders `IN ($1,$2,…,$n)` with n varying per call, producing a new cache key every time, cache churn, and eventual eviction at pgx's 512-statement capacity (each eviction costing a `DEALLOCATE` round trip). That is a *real, mechanistic* finding. Attributing it instead to "ORMs are slow" is the strawman.
*Severity:* invalidating as framing; the strongest available finding if handled correctly.
*Control:* caching is a **matrix axis, not a variant property**. Every one of the seven variants runs at each of `stmt_mode ∈ {exec, cache_statement, cache_describe}` (mapped to `QueryExecModeExec`, `QueryExecModeCacheStatement`, `QueryExecModeCacheDescribe` on the shared pgx layer), and GORM additionally at `PrepareStmt ∈ {false, true}`. `stmt_mode` is a required field in every sample file. `docs/FAIRNESS.md` states in its first paragraph that GORM runs on pgx and therefore gets pgx's cache by default.
*Verified:* per-window capture of `SELECT count(*) FROM pg_prepared_statements` from each pooled connection, plus pgx's `conn.StatementCache().Len()`, plus `pg_stat_statements` rows whose `query` differs only in placeholder arity — the report emits `reports/stmtcache.md` with prepared-statement count, distinct-queryid count, and estimated evictions per variant. `verify:stmtmode` asserts every committed sample file carries a `stmt_mode` and that the full cross product exists.

**R39. Prepared-statement name collisions and cross-repetition cache invalidation.**
*Manifests:* pgx names statements `stmtcache_<hash>` per connection, so collisions across processes are not the issue — but `DROP DATABASE dblt` between reps invalidates every server-side prepared statement while the *client-side* cache in a long-lived pool still believes they exist, producing `prepared statement "stmtcache_x" does not exist` (SQLSTATE 26000) errors. GORM's `PrepareStmt` cache has the same hazard, and additionally caches `*sql.Stmt` across a `database/sql` connection reset. Schema changes (none here) and `DISCARD ALL` do the same.
*Severity:* invalidating (it produces a burst of errors attributed to one variant) — and the R5 template-restore control is what creates it.
*Control:* process lifetime is strictly nested inside DB lifetime: `cmd/db-lt-orchestrator` restores the template, then forks **one fresh `db-lt-bench` process per (rep, variant) window** — 8 variants (7 + A/A) × 10 reps = 80 processes per tier. No pool ever survives a restore. Additionally `errs.Class` maps SQLSTATE `26000` and `0A000` to a distinct class `stale_stmt`, whose count must be zero.
*Verified:* `guard.Pool` fails the run (not the window) if `errors_by_class["stale_stmt"] > 0`. `internal/harness/restore_test.go` asserts that restoring while a pool is open and reusing it produces `stale_stmt`, proving the guard detects the condition it exists for.

### 2.6 The instrument itself

**R40. Clock resolution smaller than the claimed delta — the documented repeat offence.**
*Manifests:* the blog already carries a correction for publishing 4–9 µs deltas from a ~1 µs instrument. Tier L p50 for `S1` will be ~60–120 µs, so the risk is lower here — but the *v4 rung* (binary params, typed scan targets) is expected to buy single-digit microseconds, and that is exactly the same trap again.
*Severity:* invalidating for the ladder's late rungs.
*Control:* three layers. (1) `internal/harness/clock.go` uses `time.Now()`'s monotonic reading exclusively; `clock.Since` is `time.Since`. Wall clock is used only for `wall_clock_start/end`. (2) `cmd/db-lt-preflight` measures the instrument: 200,000 back-to-back `time.Now()` calls, recording `clock_overhead_ns` (median delta) and `clock_resolution_ns` (minimum non-zero delta) into `env.json`. On Linux/Nitro with the `tsc` clocksource this is ~20–25 ns; if `clock_resolution_ns > 100` preflight aborts. (3) The A/A control variant (R47) supplies the empirical floor, and the report gates on it (R23).
*Verified:* preflight asserts `/sys/devices/system/clocksource/clocksource0/current_clocksource == "tsc"` and fails otherwise (user-data writes it; `kvm-clock` is a syscall-backed fallback with ~5× the overhead). `chronyc tracking` must report a system-time offset < 1 ms and no recent step; `guard.Clock` compares wall-clock and monotonic elapsed across each window and sets `clock_step: true` on a divergence > 1 ms.

**R41. The tracer/counter perturbing the clean pass.**
*Manifests:* the statement counter needed for the N+1 claim is a `pgx.QueryTracer` and a GORM callback — both allocate per query and add a map lookup on the hot path. Leaving them on in `make bench` costs GORM more than pgx (GORM's callback chain is heavier), inflating the very number being claimed.
*Severity:* distorting, in the direction of the author's hypothesis — the worst direction.
*Control:* `variant.Open` takes `Instrumented bool`. `make verify` and `make profile` set it true; `make bench` sets it false and the tracer field is nil. Statement counts are therefore a *correctness-gate* artifact, measured once at exact counts, not a timing artifact.
*Verified:* `guard.Clock` asserts `instrumented == false` in every sample file written under `results/`; the report generator hard-errors on `instrumented: true`. A dedicated CI test measures S1 with and without instrumentation on Tier L and publishes the tracer overhead in `reports/instrument-cost.txt` so the separation is quantified rather than asserted.

### 2.7 Tier C network behaviour

**R42. RTT floor drift over a 3-hour run.**
*Manifests:* same-AZ EC2→RDS RTT is ~0.3–0.5 ms and dominates every per-op number. If it drifts 15% over three hours, and variants ran in blocks, the drift *is* the result.
*Severity:* invalidating.
*Control:* two parts. (1) **Interleave, never block.** The orchestrator's unit of scheduling is one (rep, variant) window of ~60 s, and variant order within each rep is a seeded permutation — so each variant is sampled 10 times spread across the whole run. (2) **Measure the floor continuously and never subtract it.** `cmd/db-lt-rttprobe` holds one dedicated pinned connection for the entire run and issues an empty query (`conn.Exec(ctx, ";")` — a bare Parse/Sync round trip with no planning) at 10 Hz, writing monotonic-timestamped samples to `results/<run-id>/rtt.csv`. The report overlays RTT p50 on every Tier C latency chart.
*Verified:* `guard.Network` computes RTT p50 within each window and compares to the run-wide median; deviation > 10% sets `network_drift: true`. The report publishes `charts/rtt-timeline.svg` — a flat line is the evidence that Tier C is interpretable, and a non-flat one is a finding.

**R43. ENA allowance throttling.**
*Manifests:* micro-bursts of small packets at 8000 ops/s × 17 connections can hit `pps_allowance_exceeded` or `conntrack_allowance_exceeded` on a smaller instance. The symptom is a tail-latency cliff attributed to whichever variant was running.
*Severity:* invalidating for p99, invisible without the counter.
*Control:* record `ethtool -S ens5` before and after every window (`bw_in_allowance_exceeded`, `bw_out_allowance_exceeded`, `pps_allowance_exceeded`, `conntrack_allowance_exceeded`, `linklocal_allowance_exceeded`) into the sample file.
*Verified:* any nonzero delta sets `ena_throttled: true` and excludes the window. The counts are published in `reports/tainted.md`.

**R44. AZ or placement mismatch between EC2 and RDS.**
*Manifests:* RDS cannot join a cluster placement group, so AZ co-location is the only lever. A cross-AZ placement adds ~0.5–1 ms and doubles the floor; Terraform can produce it silently if the subnet group spans AZs.
*Severity:* invalidating for the tier comparison (it would not be wrong, just measuring something else, unlabelled).
*Control:* the DB subnet group contains subnets in exactly one AZ; `availability_zone` is set explicitly on both the instance and the RDS resource.
*Verified:* preflight reads the EC2 AZ from IMDSv2 and the RDS AZ from `describe-db-instances`, asserts equality, and writes both into `env.json`. Also asserts `MultiAZ == false`.

**R45. Tier C and Tier L not sharing an identical client.**
*Manifests:* if Tier L uses a bigger box (to fit co-resident Postgres) than Tier C, the two tiers' *client* CPU differs and "the disagreement between tiers" is partly a client-hardware difference.
*Severity:* distorting the headline finding.
*Control:* both tiers use the **same instance type and the same pinned AMI**: `c7i.4xlarge`, `cpu_options {core_count = 8, threads_per_core = 1}`, client always pinned to cores 4–7 with `GOMAXPROCS=4`. On Tier C, cores 0–3 sit idle. Both tiers connect over TCP (Tier L to `127.0.0.1:5432`, `network_mode: host` — never the Docker bridge, never the unix socket) so the only difference is the network path.
*Verified:* `cmd/report-generator` refuses to emit the cross-tier chart unless `instance_type`, `ami_id`, `cpu_cores`, `threads_per_core`, `gomaxprocs`, and `cpuset_client` are identical in both `env.json` files, naming the mismatched field on failure.

### 2.8 Data

**R46. Seeding nondeterminism, and the two tiers not holding the same rows.**
*Manifests:* four separate mechanisms in the reference seeder. `gofakeit.DateRange(time.Now().AddDate(-2,0,0), time.Now())` makes every seed wall-clock dependent. The email-uniqueness retry loop draws a variable number of RNG values, desynchronising every subsequent draw. `SERIAL` values depend on insertion order. And `seed` is used both for `gofakeit` and for a separate `math/rand` in the same struct, interleaved.
*Severity:* invalidating for the tier comparison — the entire "where they disagree, that's a finding" claim requires identical rows.
*Control:* (a) `const seedEpoch = "2026-01-01T00:00:00Z"`; all timestamps are `seedEpoch.Add(time.Duration(rng.Int64N(n)) * time.Second)`. No `time.Now()` under `internal/seed/`. (b) Unique values are constructed, not retried: `email = fmt.Sprintf("c%08d@example.test", i)`, `sku = fmt.Sprintf("SKU-%08d", i)`. (c) One `*rand.Rand` per table, `rand.New(rand.NewPCG(seed, tableOrdinal))`, so adding a table cannot shift another table's stream. (d) Load via `COPY` on a single connection in fixed order, so identity values are exactly `1..N`.
*Verified:* `internal/seed/seed_test.go` — AST test banning `time.Now` in the package; a determinism test seeding twice and diffing. Post-seed, `cmd/db-lt-seed` computes and writes the fingerprint:
```sql
SET TimeZone='UTC'; SET DateStyle='ISO, MDY'; SET extra_float_digits=3;
SELECT count(*), md5(string_agg(t.*::text, '|' ORDER BY t.id)) FROM customers t;
```
per table, into `results/<run-id>/seed-fingerprint.json`, and asserts equality with `testdata/golden/seed-fingerprint.json`. `cmd/report-generator` refuses the cross-tier chart if the two tiers' fingerprints differ. This one file is what makes "Tier L and Tier C ran the same benchmark" a verified statement rather than a claim.

**R47. No A/A control, so no noise floor.**
*Manifests:* v4's expected gain and any Tier C ORM delta are plausibly smaller than run-to-run variance.
*Severity:* invalidating (rule 2).
*Control:* an eighth registry entry, `aa-control`, whose implementation is a type alias of `sqlc-pgxpool`. It is scheduled identically to a real variant and costs 1/8 of the budget. Non-negotiable.
*Verified:* `verify:aa` asserts `variants["aa-control"]` and `variants["sqlc-pgxpool"]` resolve to the same constructor. The report computes the A/A delta and its 95% CI into `reports/noise-floor.txt`, and R23's gate consumes it.

### 2.9 GORM fairness — traps in both directions

**R48. `SkipDefaultTransaction` and the transaction asymmetry.**
*Manifests:* GORM wraps every `Create`/`Update`/`Delete` in `BEGIN … COMMIT`. That is a real cost users pay — but comparing it to a bare autocommit `INSERT` from pgx is not the same operation: it is two extra round trips and (with `synchronous_commit=on`) the same number of fsyncs but different lock duration. Left alone, GORM loses on a difference in *semantics*, not implementation. Turned off silently, GORM wins by not providing the durability guarantee the suite claims.
*Severity:* invalidating in whichever direction it is left unstated.
*Control:* write suites are specified semantically as *"one explicit transaction containing N statements."* Every variant implements it explicitly — `pgx-raw` uses `pgx.BeginFunc`, `sqlx-stdlib` uses `sqlx.Tx`, GORM uses `SkipDefaultTransaction: true` plus an explicit `db.Transaction(...)`. That is the apples-to-apples headline. A second labelled axis, `txn ∈ {explicit, library_default}`, publishes the cost of GORM's default wrapper as its own named finding.
*Verified:* `verify:txncount` asserts, from `pg_stat_database.xact_commit` deltas, exactly one commit per operation for every variant on the `explicit` axis. A mismatch fails the gate.

**R49. GORM logger overhead.**
*Manifests:* `logger.Default.LogMode(logger.Silent)` — the reference repo's choice — still invokes the `Trace` callback, computes `time.Since`, and evaluates the SQL-builder closure `fc()` in some paths. Non-zero, and only GORM pays it.
*Severity:* distorting.
*Control:* `Logger: gormlogger.Discard` (the no-op implementation), recorded as `gorm_logger: "discard"` in `env.json`, and declared in `docs/ADVERSARIAL.md` as a deliberately favourable-to-GORM choice.
*Verified:* `verify:gormcfg` reflects over the live `*gorm.Config` and asserts the exact struct: `{SkipDefaultTransaction: true, PrepareStmt: <axis>, Logger: Discard, QueryFields: true, DisableAutomaticPing: true, DisableForeignKeyConstraintWhenMigrating: true, NamingStrategy: {SingularTable: false}, CreateBatchSize: 100, AllowGlobalUpdate: false, FullSaveAssociations: false}` and writes it verbatim into `env.json`.

**R50. `SELECT *` vs an explicit column list (GORM's `QueryFields`).**
*Manifests:* GORM emits `SELECT *` by default; sqlc always names columns. Different wire payload (all columns vs the ones the struct needs), different `RowDescription`, and a different `queryid` — so R22's identity grouping would correctly but confusingly split them.
*Severity:* distorting; and it is a genuine ORM cost that deserves its own line.
*Control:* `QueryFields: true` in the fair configuration so the SQL matches. The `SELECT *` delta runs as one extra labelled window and is published as a named side finding, not folded into the headline.
*Verified:* `verify:sqlidentity` (R22) — with `QueryFields: true`, `gorm-builder`'s `S1`/`S2` queryid must equal `sqlc-pgxpool`'s.

**R51. Naming strategy and client-side timestamp filling.**
*Manifests:* GORM pluralises and snake-cases table names by inflection (`inventory` → `inventories` is the classic break), and auto-populates `CreatedAt`/`UpdatedAt` **client-side** while the sqlc query uses server-side `NOW()`. The latter is both an extra field on the wire and different data.
*Severity:* invalidating for the golden gate; distorting for timing.
*Control:* explicit `TableName()` on all 8 models; the schema has **no** DB-side default on any column the write path touches; the harness supplies `created_at` as a parameter from `args[i].CreatedAt` for every variant, derived from the deterministic arg stream.
*Verified:* the golden fixture catches a wrong table name immediately. `verify:nodefaults` runs `SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND column_default IS NOT NULL AND column_name IN ('created_at','updated_at')` and asserts 0.

**R52. The pre-announced N+1 claim is probably false.**
*Manifests:* `notes-on-performance.mdx:102` promises *"GORM's Preload generates N+1 queries, not as a rumor but as something you can see in the data."* GORM's `Preload` does **not** produce one query per row — it produces one additional query per association level, batching parent keys into `IN (…)`. For `C1_GetOrderDetails` with `Preload("Customer").Preload("Items.Product")` the count is 4 statements per operation, constant in row count, versus 1 for `json_agg`. The N+1 pattern arises from `Preload` inside a loop or from lazy access, neither of which this suite does. Building the benchmark to "show" N+1 means either fabricating a loop or reporting 4 as if it were N.
*Severity:* invalidating as a claim; the highest-value negative result in the repo.
*Control:* the statement counter measures the exact number and the pre-registration scorecard marks the claim **REFUTED**, with the correct mechanism stated: a constant-factor round-trip multiplier, not N+1. A second labelled suite, `C1b_PreloadInLoop`, demonstrates the configuration where N+1 *is* real, so the correction is instructive rather than merely a mea culpa. The post leads with the retraction — the same move the JSON post already made, which is what makes the author's corrections credible rather than embarrassing.
*Verified:* `testdata/golden/stmtcounts.json` records the required statement count per (variant, suite); `verify:stmtcount` runs the instrumented pass and asserts exact equality. If GORM's count for `C1` is not 4, the gate fails and the number in the post changes with it.

### 2.10 pgx fairness — traps in the other direction

**R53. The wire driver as an uncontrolled confound.**
*Manifests:* if `bun` runs on `pgdriver` (Bun's own text-protocol driver), `sqlx` on `lib/pq`, and sqlc on native pgx, then the seven "variants" differ in three protocol implementations *and* three mapping layers at once, and no statement about ORM overhead is possible.
*Severity:* invalidating.
*Control:* **the wire driver is held constant at pgx v5 everywhere.** `sqlc-stdlib`, `sqlx-stdlib`, `gorm-builder`, `gorm-raw`, and `bun` all open through `pgx/v5/stdlib`; `pgx-raw` and `sqlc-pgxpool` use native pgx. The only structural axis is therefore native-pgx vs `database/sql`, which is a question the benchmark is *deliberately* asking. `lib/pq` and `pgdriver` are excluded, and `docs/FAIRNESS.md` says so in one sentence with the reason — because the first HN comment will otherwise be "you didn't test lib/pq."
*Verified:* `verify:driver` asserts `sql.Drivers()` contains only `pgx`, and that each `database/sql` variant's `*sql.DB` driver is `*stdlib.Driver` via reflection. Additionally, all variants must report identical `pg_stat_ssl` and identical `application_name` prefix patterns.

**R54. `QueryExecMode` and binary vs text as a hidden pgx advantage.**
*Manifests:* binary-format decoding of `timestamptz`, `bigint`, and `bool` is materially cheaper than text parsing. Under `QueryExecModeCacheStatement` pgx uses binary; under `QueryExecModeExec` it uses text. Attributing that to "sqlc is faster than GORM" is a protocol claim dressed as a library claim.
*Severity:* invalidating as framing.
*Control:* R38's matrix — `stmt_mode` is an axis every variant runs, and the report's primary comparison holds `stmt_mode` constant. `docs/FAIRNESS.md` states plainly that binary format is a pgx property available identically to GORM.
*Verified:* per-window, each variant records the negotiated result format for a probe query via a `pgx.QueryTracer` in the instrumented pass, written to `results/<run-id>/wireformat.json`; `verify:wireformat` asserts all variants at a given `stmt_mode` negotiated the same format.

**R55. `CopyFrom` vs `CreateInBatches` — comparing two different wire protocols.**
*Manifests:* `pgx.CopyFrom` uses the COPY sub-protocol: no per-row parse, no parameter binding, no `RETURNING`, no per-row trigger evaluation semantics, and different WAL characteristics. GORM's `CreateInBatches` issues a multi-row `INSERT … VALUES (…),(…)`. A 5–10× "batching win" that is really a protocol substitution would be the single most attackable number in the repo, and it sits directly on `ladder/v3`.
*Severity:* invalidating.
*Control:* `ladder/v3` compares **`pgx.Batch` of multi-row INSERTs** against **`GORM CreateInBatches`** against **`bun` bulk insert** — all three are INSERT, all three return generated IDs, all with `CreateBatchSize/batch size = 100`. `CopyFrom` is measured and published as a separate, explicitly labelled line, `bulk_load_ceiling`, that never appears in the ORM comparison chart and carries the caption "COPY is a different wire protocol; it does not return generated IDs and is not a substitute for INSERT here."
*Verified:* `verify:batchsemantics` asserts, from the golden fixture, that all three batch implementations return the same generated ID set — which `CopyFrom` structurally cannot, making the exclusion mechanical rather than editorial. `pg_stat_statements` confirms the statement shape per variant.

### 2.11 Bias

**R56. The pre-announced claims biasing the design toward confirming them.**
*Manifests:* four claims are already public — `json_agg` beats three `Preload` calls; allocations matter more than query time; `pgxpool` is a meaningfully different engine; `Preload` produces visible N+1. Two of them (allocations, N+1) are already known to be unsupported or wrong. The design pressure is to pick suites, rates, and cache modes that make them true, and every such choice is individually defensible, which is exactly why the bias is invisible.
*Severity:* invalidating (the failure the author has already publicly committed once).
*Control:* `docs/PREREGISTRATION.md`, committed and annotated-tagged `db-lt/prereg-<date>` **before the first cloud run**, containing YAML front matter:
```yaml
claims:
  - id: C1-jsonagg
    quote: "json_agg in a single query vs three separate Preload calls"
    prediction: "gorm-builder C1 p50 exceeds sqlc-pgxpool C1 p50 by >2x on Tier L"
    falsifier: "delta < 2x, or CI overlaps the A/A floor"
    suite: C1_GetOrderDetails
    tier: L
  - id: C2-allocs
    prediction: "gorm-builder bytes_per_op on S1 exceeds pgx-raw by >3x"
    falsifier: "ratio < 3x"
  - id: C3-pool
    prediction: "ladder/v1 (pools pinned) removes >50% of the v0 gorm-vs-sqlc gap"
    falsifier: "reduction < 50%"
  - id: C4-nplus1
    prediction: "gorm-builder C1 issues N+1 statements, growing with item count"
    falsifier: "statement count is constant in item count"   # expected to fire
```
`cmd/report-generator` reads this file and emits `reports/prereg-scorecard.md` marking each claim SUPPORTED / REFUTED / INCONCLUSIVE **mechanically**, from the committed samples and the A/A floor. No human writes the verdict.
*Verified:* `verify:prereg` fails if the prereg tag's commit is not an ancestor of the run commit, or if any claim lacks a `falsifier` and a named suite, or if `prereg-scorecard.md` differs from a fresh regeneration. The scorecard, including at least one REFUTED row, is reproduced in the README — which also satisfies §15's "include a negative result."

**R57. Suite selection bias through the time budget.**
*Manifests:* 2–3 hours forces cuts. Cutting the suites where the ORM does fine (simple point reads with `QueryFields`) and keeping the ones where it doesn't produces an honest-looking, biased result set.
*Severity:* invalidating as framing.
*Control:* the suite set is frozen in `internal/suites/registry.go` and enumerated in `docs/PREREGISTRATION.md` before the first run: `S1_GetCustomer`, `S2_ListOrdersByCustomer`, `S3_TopSellingByCategory`, `W1_InsertOrder`, `W2_InsertOrderBatch`, `C1_GetOrderDetails`. Budget is absorbed by reducing window length and rate points, never by dropping a suite.
*Verified:* `verify:suites` asserts the registry's suite ID set equals the prereg document's, and `verify:coverage` (R7) asserts every (variant × suite × rep × stmt_mode) cell exists. A dropped suite is a build failure.

**R58. Run budget overrun forcing a truncated, published run.**
*Manifests:* arithmetic — 8 variants (incl. A/A) × 6 suites × 10 reps × 60 s windows ≈ 80 min per tier, plus 10 template restores (~30 s each), 80 process starts with pool warm (~3 s each), and preflight. ~95 min per tier, ~3.2 h for both. That is over budget, and the pressure at hour three is to keep a partial dataset.
*Severity:* invalidating (produces R16).
*Control:* the tiers are two separate `make bench TIER=…` sessions on separate days from separate `terraform apply`s, not one 3-hour run — R45's identical-client control is what makes that safe. `shutdown -h +90` is armed per session. The orchestrator writes a progress file and, on `SIGTERM` or budget exhaustion, completes the **current repetition** and stops at a rep boundary, so the dataset is always a whole number of complete reps.
*Verified:* the report generator requires `reps ≥ 10` complete across all cells (R16) and names the deficient cell on failure. `env.json.estimated_cost_usd` is computed from the actual `wall_clock_end - wall_clock_start` and the committed `infra/pricing.json`, and appears in the README's "Reproduce this" section.

---

## Part 3 — The five risks most likely to actually sink this repo

Ranked by (probability it happens) × (damage if it ships), not by severity alone.

**1. R52 — the pre-announced N+1 claim is wrong, and the repo is built to confirm it.**
It is publicly promised, it is almost certainly false as stated, and every design decision quietly bends toward making it appear. Shipping "look, N+1!" when the count is a constant 4 gets one comment from someone who has read GORM's `preload.go`, and the whole post dies with it — for the second time on the same blog.
*Cheapest control:* `testdata/golden/stmtcounts.json` plus `verify:stmtcount`. One committed JSON file of exact expected statement counts per (variant, suite), asserted by the correctness gate. It costs about 40 lines, it forces the true number into the repo before any prose is written, and it converts the repo's biggest liability into its best headline: *"I promised you N+1. It isn't N+1, and here is what it actually is."*

**2. R24 — generic-vs-custom plan switching contaminating `ladder/v2`.**
The prepared-statement rung is the ladder's most interesting step, and it is the one rung where Postgres changes the *plan*, not just the parse cost, after the fifth execution — per connection, non-deterministically relative to a short warm-up. A partially-switched pool produces bimodal latency that looks exactly like driver overhead. It will happen by default, and nothing else in the design catches it.
*Cheapest control:* warm-up executes every statement 8 times per connection (a single `for i := 0; i < 8; i++` inside the existing `WarmPool` barrier — five lines), plus dumping `pg_prepared_statements.generic_plans/custom_plans` per window. The dump is the evidence; the loop is the fix.

**3. R2 + R38 together — the pool/cache thesis being both the claim and the methodology hole.**
The post's argument is "your ORM benchmark is measuring `MaxIdleConns=2`." If db-lt itself leaves anything asymmetric on the pool or statement-cache axis, the argument is self-refuting, and the specific asymmetry an expert will look for is that GORM runs on pgx and therefore already has pgx's statement cache — so a naive "sqlc prepares, GORM doesn't" framing is factually wrong, not just unfair.
*Cheapest control:* make `stmt_mode` a required field on every sample file and refuse to render any chart that mixes values of it. One field plus one guard in the report generator; it makes the strawman structurally unrepresentable and turns the fairness question into a published matrix.

**4. R46 — the two tiers not holding identical data.**
The decision that "where the tiers disagree, the disagreement is the finding" is load-bearing for the whole repo, and it silently requires byte-identical rows on a Docker Postgres and an RDS instance seeded on different days. The reference seeder is wall-clock dependent in four places, so this fails by default and fails invisibly — Tier C just has slightly different data and slightly different plans, and the "finding" is partly that.
*Cheapest control:* the per-table `md5(string_agg(t.*::text, '|' ORDER BY t.id))` fingerprint, committed as `testdata/golden/seed-fingerprint.json`, asserted at seed time on both tiers, and enforced as a precondition for emitting any cross-tier chart. About 30 lines of SQL and Go, and it converts the repo's central claim from an assumption to a verified one.

**5. R32 — a checkpoint landing in one variant's write window.**
Write windows are seconds long and checkpoints are minutes apart, so this hits a small number of windows — but it hits them with a several-fold p99 excursion, attributed to a random variant, and there is no way to tell after the fact without the counter. On RDS's provisioned-IOPS gp3 it is worse, and the write suites are where the batching ladder's entire story lives.
*Cheapest control:* an explicit `CHECKPOINT;` plus a 2-second settle before every window, and a `pg_stat_checkpointer` delta recorded per window. Two lines in the window setup and one query at each boundary; the checkpoint makes the cost uniform, and the counter proves it.

---

**Files this subsystem adds:** `cmd/db-lt-preflight/main.go`, `cmd/db-lt-rttprobe/main.go`, `cmd/db-lt-orchestrator/main.go`, `internal/guard/{pool,pgstate,plan,clock,network,ena}.go`, `internal/errs/classify.go`, `internal/harness/{clock,pool,args,restore,warm,openloop,alloc}.go`, `infra/pg/expected-settings.json`, `testdata/golden/{seed-fingerprint.json,stmtcounts.json,queryids.json,plan-params.json,plans/*.planhash,alloc-floor.json}`, `docs/{RISKS.md,FAIRNESS.md,ADVERSARIAL.md,PREREGISTRATION.md}`, and the `verify:*` targets enumerated above wired into `make verify` and CI.