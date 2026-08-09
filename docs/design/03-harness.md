# `db-lt` — `internal/` measurement engine design

Reference repo read: defects 1 (allocs/bytes transposed — confirmed live in `results/sqlc-S1_GetCustomerByID.json`: `allocs_per_op: 2029, bytes_per_op: 18`), 2, 3, 5, 6, 11, and the two conflicting throughput definitions (`stats.go:47` `n/Σlatency` vs `runner.go:85` `n/elapsed`) are all reproduced below as things the new engine structurally cannot do.

---

## A. Package layout under `internal/`

| Package | Responsibility (one line) |
|---|---|
| `internal/variant` | The `Store` interface every `variants/<name>/` implements, plus the name→constructor registry and the A/A alias mechanism. |
| `internal/suite` | The 11 workload definitions (`s1_get_customer` … `c6_low_stock`), each declaring read-only vs mutating, its arg type, and its read-only warm-up counterpart. |
| `internal/argen` | Deterministic pre-generation of per-worker argument slices from `rand.New(rand.NewSource(seed+workerID))`; the only place `math/rand` is used at bench time. |
| `internal/ids` | Loads the live ID space (`min(id)`, `max(id)`, row counts) from the DB at startup and fails loudly on mismatch with the seed manifest — kills §14.20. |
| `internal/pool` | One `pool.Spec` struct applied byte-identically to `pgxpool.Config`, `database/sql`, GORM, and Bun; the ladder `v1` change is a change to defaults here only. |
| `internal/runner` | The open-loop core loop, the N-connection barrier warm-up, `kept_up` computation. Contains the only two `time.Now()` calls that bound an operation. |
| `internal/errs` | Driver-neutral error classification (`ErrNoRows`, `ErrTimeout`, `ErrConn`, `ErrSerialization`, `ErrOther`) via `errors.Is` against `pgx.ErrNoRows`/`sql.ErrNoRows`/`gorm.ErrRecordNotFound` — never string matching (§14.8). |
| `internal/allocs` | Per-op allocation accounting by `runtime/metrics` counter differencing; owns `PerOp{Allocs, Bytes}` and its non-transposition invariant. |
| `internal/capture` | Client-side 250 ms sampler: `runtime/metrics` + normalized pool stats into a preallocated ring buffer → `timeseries.csv`. |
| `internal/dbcapture` | Server-side `pg_stat_*` before/after snapshots + diffs, and the 100 ms `pg_stat_activity` wait-event sampler, on a dedicated out-of-pool connection as role `dblt_observer`. |
| `internal/cloudcapture` | Tier C only: CloudWatch `GetMetricData`, Performance Insights `GetResourceMetrics`, RDS Enhanced Monitoring log pull. Runs in a separate process, never during a timed window. |
| `internal/isolate` | Database state isolation: per-rep template clone + per-suite compensating restore + fingerprint verification + fallback. |
| `internal/counter` | Statement and round-trip counting: pgx `QueryTracer`, `database/sql` driver wrapper, GORM callbacks, plus a `net.Conn` byte-counting wrapper. Armed/disarmed by atomic flag at the window boundaries. |
| `internal/probe` | Network RTT probe (4 methods), DB version/instance discovery, DB↔client clock offset fit. |
| `internal/clock` | Monotonic timebase, wall/mono anchor pairs, Cristian min-RTT offset estimation. |
| `internal/stats` | **The only** definition of throughput and of each percentile in the module. Refuses percentiles below sample floors. |
| `internal/aa` | A/A pairing, noise-floor computation, and the `above_floor` gate applied to every published delta. |
| `internal/results` | Schema types (`schema_version: 2`), writers, gzip, and `Validate()` invariants that refuse to write a physically impossible record. |
| `internal/benchfmt` | Emits `reports/bench.txt` in Go benchmark format with unit metadata for `benchstat`. |
| `internal/orchestrate` | The cell list, the seeded per-rep variant permutation, forking one fresh `bin/dblt-worker` process per (cell, rep), retry/quarantine policy, `manifest.json`. |
| `internal/profile` | Instrumented-pass wiring: pprof, `runtime/trace` window, gctrace, loopback `net/http/pprof`, `perturbation.json`. |
| `internal/env` | `env.json` assembly: git state, Go/lib versions, CPU, kernel, AMI, cgroup, chrony tracking, image digests, terraform outputs. |
| `internal/golden` | Correctness gate: canonical fixture execution, result normalization, SHA-256 per variant, byte-identity assertion. |
| `internal/report` | `results/` → Vega-Lite specs + markdown. Pure function of committed data; no network, no DB. |

`variants/<name>/` packages import `internal/variant`, `internal/pool`, and `internal/counter` and nothing else from `internal/`. Enforced by `internal/variant/imports_test.go`, which parses each variant package's import set with `go/packages` and fails on anything else — that is what stops a variant from reaching into the harness and paying a different tax than its peers.

---

## B. The runner

### B.1 Interfaces

```go
// internal/variant/variant.go
package variant

type Store interface {
    // One method per suite. Every variant returns the SAME concrete result type;
    // no variant wraps another's output in an adapter (§14.4).
    GetCustomerByID(ctx context.Context, id int64) (model.Customer, error)
    GetOrderDetails(ctx context.Context, orderID int64) (model.OrderDetails, error)
    CreateOrder(ctx context.Context, in model.NewOrder) (int64, error)
    // … 8 more

    ConnProbe                 // barrier warm-up (B.3)
    PoolStatser               // normalized pool stats for internal/capture
    Close() error
}

type ConnProbe interface {
    // AcquireProbe pins ONE physical connection and returns its server backend PID.
    // The connection is held until release() is called.
    AcquireProbe(ctx context.Context) (backendPID int32, release func(), err error)
}

type PoolStatser interface{ PoolStat() pool.Sample }

type Ctor func(ctx context.Context, dsn string, spec pool.Spec, tr *counter.Tracer) (Store, error)

var registry = map[string]Ctor{}
func Register(name string, c Ctor)
func Alias(alias, of string)   // A/A: registry[alias] is the SAME func value as registry[of]
```

`internal/aa/alias_test.go` asserts `reflect.ValueOf(registry["sqlc-pgxpool-aa"]).Pointer() == reflect.ValueOf(registry["sqlc-pgxpool"]).Pointer()`. The A/A pair can never drift because it is one function pointer under two names.

### B.2 The core loop

```go
// internal/runner/runner.go
package runner

type Op func(ctx context.Context, a argen.Arg) error

type Worker struct {
    ID       int
    Args     []argen.Arg // pre-generated; len == ops assigned to this worker
    Lat      []int64     // preallocated len(Args): intended -> completion
    Svc      []int64     // preallocated len(Args): dispatch  -> completion
    QDelay   []int64     // preallocated len(Args): intended  -> dispatch
    ErrLat   []int64     // cap len(Args)/100, grows only on the error path
    ErrClass [errs.NumClasses]int32
    NDone    int
}

type Config struct {
    Workers     int           // == pool.Spec.MaxConns; recorded
    RatePerSec  float64       // offered rate, whole run
    Window      time.Duration // 10s (see §G)
    StartDelay  time.Duration // 150ms: lets every goroutine reach its first timer.Reset
}

// Run executes exactly one measurement window. Every scheduled operation is
// issued, however late. Nothing is ever dropped, so the sample count is a
// property of the schedule, not of the system under test.
func Run(ctx context.Context, cfg Config, mk func(workerID int) Op, ws []*Worker) Window {
    // Per-worker period: worker w owns sequence numbers w, w+W, w+2W, ...
    period := time.Duration(float64(time.Second) * float64(cfg.Workers) / cfg.RatePerSec)
    t0 := time.Now().Add(cfg.StartDelay) // carries a monotonic reading; NTP steps cannot corrupt it

    var wg sync.WaitGroup
    for _, w := range ws {
        wg.Add(1)
        go func(w *Worker) {
            defer wg.Done()
            op := mk(w.ID) // closure built ONCE, outside the loop; no per-op closure alloc
            offset := time.Duration(int64(period) * int64(w.ID) / int64(cfg.Workers))
            tm := time.NewTimer(time.Hour)
            defer tm.Stop()

            for i := range w.Args {
                intended := t0.Add(offset + time.Duration(i)*period)

                // ===================== TIMING BOUNDARY OPENS =====================
                // It opens HERE, at `intended` — a wall position, not an event.
                // If the worker is behind, `time.Until` is negative, we do not
                // sleep, and the accumulated lateness is already inside the sample.
                // This is the whole of the coordinated-omission fix (§7, §14.9).
                if d := time.Until(intended); d > 0 {
                    tm.Reset(d)
                    select {
                    case <-tm.C:
                    case <-ctx.Done():
                        return
                    }
                }
                dispatch := time.Now()
                err := op(ctx, w.Args[i])
                done := time.Now()
                // ===================== TIMING BOUNDARY CLOSES ====================

                if err != nil {
                    w.ErrClass[errs.Classify(err)]++
                    w.ErrLat = append(w.ErrLat, done.Sub(intended).Nanoseconds())
                    continue // the RESULT FILE IS STILL WRITTEN (§14.7); only this sample is excluded
                }
                n := w.NDone
                w.Lat[n]    = done.Sub(intended).Nanoseconds()
                w.Svc[n]    = done.Sub(dispatch).Nanoseconds()
                w.QDelay[n] = dispatch.Sub(intended).Nanoseconds()
                w.NDone = n + 1
            }
        }(w)
    }
    wg.Wait()
    return Window{T0: t0, End: time.Now(), Workers: ws}
}
```

**Inside the boundary, deliberately:** connection acquisition from the pool (a pool wait *is* the cost being measured — this is the thesis), protocol encode, network, server execution, row scan into the variant's own structs, and construction of the shared return type. A variant that needs a conversion to produce `model.Customer` pays for it, because the alternative is the reference repo's defect 4 where sqlc paid a `big.Rat` tax GORM did not.

**Outside the boundary, deliberately:** argument generation and every `rand` call (pre-generated in `internal/argen` before the window; the buffers are also allocated before the allocation baseline is taken so they cannot pollute `bytes_per_op`); sample storage (indexed write into a preallocated slice — no `append`, no mutex, no channel on the happy path, which removes the reference repo's global `mu.Lock()` per sample); error classification; result validation and hashing (`make verify` only — `Config` has no `Validate` field, the golden gate is a separate binary, so validation cannot accidentally be on in a timing run).

**Per-worker RNG (§14.3):** `argen.Generate(suite, seed, workerID, n)` constructs `rand.New(rand.NewSource(seed + int64(workerID)))` locally, fills the slice, and drops the `*rand.Rand`. No `*rand.Rand` value ever crosses a goroutine boundary or lives past pre-generation, so `go test -race ./...` cannot find one and `-seed 42` reproduces exactly. `worker_seeds: "seed+workerID"` is recorded in every result file.

### B.3 Warm-up: read-only, excluded, and provably N-connection

Two phases, both before the allocation baseline and before the `dbcapture` snapshot.

**Phase 1 — the barrier, which is the proof.**

```go
// internal/runner/warmup.go

// BarrierWarm forces the pool to materialise exactly n distinct physical
// connections by pinning all n simultaneously, and returns the server-side
// backend PID of each. Distinctness of the PID set is the proof (§14.6).
func BarrierWarm(ctx context.Context, cp variant.ConnProbe, n int) ([]int32, error) {
    pids := make([]int32, n)
    errs_ := make([]error, n)
    arrived := make(chan struct{}, n)
    release := make(chan struct{})
    var wg sync.WaitGroup

    for i := 0; i < n; i++ {
        wg.Add(1)
        go func(i int) {
            defer wg.Done()
            pid, rel, err := cp.AcquireProbe(ctx) // runs SELECT pg_backend_pid()
            pids[i], errs_[i] = pid, err
            arrived <- struct{}{}
            if err != nil { return }
            <-release // hold it: the pool CANNOT hand this conn to another goroutine
            rel()
        }(i)
    }
    for i := 0; i < n; i++ { <-arrived } // all n are now checked out at the same instant
    close(release)
    wg.Wait()

    seen := make(map[int32]struct{}, n)
    for _, p := range pids { seen[p] = struct{}{} }
    if len(seen) != n {
        return pids, fmt.Errorf("warm-up touched %d distinct backends, want %d", len(seen), n)
    }
    return pids, nil
}
```

Because every goroutine holds its connection until the barrier releases, the pool has no choice but to open `n` sockets and Postgres has no choice but to fork `n` backends. `SELECT pg_backend_pid()` is the server's own identity for the socket, so the client cannot fake it. The full PID list goes into the result file as `warmup.backend_pids`, and `warmup.distinct_backend_pids` is asserted `== pool.max_conns` by `results.Validate()`. A run where it is not equal does not get written as a valid record; it is written with `"valid": false` and excluded from the report with a visible line in `reports/excluded.md`.

`AcquireProbe` per variant: `pgxpool.Pool.Acquire`; `sql.DB.Conn`; GORM's `gormDB.DB()` → `*sql.DB` → `Conn`; Bun's `bun.DB.DB` → `*sql.DB` → `Conn`. Four lines each, in `variants/<name>/probe.go`.

**Phase 2 — read-only load warm-up, 6 s at the target rate**, driven by the same `runner.Run` on the suite's declared read-only counterpart (`suite.WarmupOf`). `s5_create_order` warms with `s1`+`c1` reads; **no warm-up ever mutates** (§14.5). This fills each backend's server-side prepared-statement cache, the client-side statement cache, the shared buffer pool, and the plan cache.

**Second, independent proof that warm-up finished:** `pg_stat_statements.plans` differenced over the *measured* window must be ≈0 for a prepared-statement variant. `results.Validate()` sets `warmup.incomplete = true` when `plans_per_op > 0.01`, and the report annotates it. Two orthogonal proofs — PID-set cardinality for connections, plan count for caches.

Everything in warm-up is excluded: the `runtime/metrics` allocation baseline, the `dbcapture` snapshot, the RTT probe, and the `counter` arming all happen *after* Phase 2 returns.

### B.4 `kept_up`

```go
// kept_up is true iff all three hold:
//   1. achieved_rate >= 0.99 * offered_rate
//   2. queue_delay_p99 < 2 * per-worker period
//   3. OLS slope of the per-decile median queue delay < 1e6 ns per second of window
// (3) is the "did the backlog grow monotonically" test; (1) and (2) catch the
// cases where it did not grow but never drained either.
func KeptUp(w Window, cfg Config) (bool, float64 /*slope ns/s*/)
```

`kept_up`, `queue_delay_p99_ns`, `max_queue_delay_ns` and the slope are all in the result file. `internal/report` refuses to draw a latency percentile from a `kept_up == false` cell on any chart; it draws a hatched "failed to keep up" marker at that (variant, rate) coordinate instead, which is exactly what makes the hero chart's knee readable.

### B.5 Errors never shrink the dataset

`errs.Classify` uses `errors.Is` only. No string comparison exists anywhere in the module; `internal/errs/nostrings_test.go` walks the module AST and fails on any `BinaryExpr` comparing an expression whose type is `error`-derived (`err.Error()` call) to a string literal. That is defect 6 / §14.8 made structurally impossible.

`errors_by_class` is written for every cell. `count_errors > 0` never prevents a write. The orchestrator marks a cell `quarantined` only if `count_errors > 0.05 * count_attempted`, and a quarantined cell still writes its full file — it is listed in `reports/excluded.md` with its error histogram.

---

## C. Mutating suites and isolation

Mutating suites: `s4_update_price` (UPDATE), `s5_create_order` (INSERT into `orders` + `order_items`), `s6_batch_create_orders` (the ladder v3 `Batch`/`CreateInBatches` suite). Everything else is read-only and is declared so in `suite.Def.Mutates`; `internal/isolate` is a no-op for those.

### C.1 The mechanisms, and the four rejected ones

| Mechanism | Verdict |
|---|---|
| Transaction + `ROLLBACK` around the timed op | **Rejected for timing.** It removes the commit fsync, which is the dominant cost of an INSERT on gp3, so it measures a different thing. **Used only in `make verify`,** where correctness, not cost, is the question. Stated in `docs/METHODOLOGY.md`. |
| `docker compose down -v` + re-seed | **Rejected both tiers.** ~4M rows takes minutes to re-seed, and it does not exist on Tier C. |
| `pg_restore` of a custom-format dump | **Rejected.** Index rebuild of the ~4M-row set is 60–120 s; 200+ restores blows the entire budget. |
| RDS snapshot restore | **Rejected on Tier C explicitly.** Restore creates a *new instance*, takes 10–25 minutes, and the new instance has a cold EBS volume with lazy-loaded blocks — it changes the machine mid-experiment, which is the same objection that ruled out Aurora Serverless. |

### C.2 What is actually used — the same two mechanisms on both tiers

**Mechanism 1 — template clone, once per repetition.** Works identically on Docker Postgres and on RDS, which is why it is the outer layer.

At seed time the harness builds `dblt_template`, then:

```sql
ALTER DATABASE dblt_template IS_TEMPLATE true;
ALTER DATABASE dblt_template ALLOW_CONNECTIONS false;
```

Before each repetition (not each cell), `internal/isolate.CloneForRep` connects to the `postgres` maintenance database as role `dblt_admin` and runs:

```sql
SELECT pg_terminate_backend(pid) FROM pg_stat_activity
 WHERE datname = 'dblt' AND pid <> pg_backend_pid();
DROP DATABASE IF EXISTS dblt WITH (FORCE);
CREATE DATABASE dblt TEMPLATE dblt_template STRATEGY = FILE_COPY;
ALTER DATABASE dblt SET default_statistics_target = 100;
```

`STRATEGY = FILE_COPY` (PG15+) is required, not optional: the default `WAL_LOG` strategy WAL-logs the entire copy, which on a ~4 GB template is roughly 4× the I/O and 3–5× the wall clock. `DROP DATABASE ... WITH (FORCE)` (PG13+) removes the terminate-loop race. On RDS the master user is in `rds_superuser` and has `CREATEDB` plus `pg_terminate_backend` rights over its own databases, so this works verbatim — **this is the Tier C answer.** Measured cost is recorded as `isolation.clone_ms` in `manifest.json`; budgeted at 25 s.

Because the clone is per-rep, drift can never accumulate across more than one repetition. With 10 reps that is 10 clones per tier per session (~4 min), which the budget absorbs.

**Mechanism 2 — compensating restore, after every mutating cell.** This is the inner layer that makes per-rep cloning sufficient.

The mutating suites are designed so their effect is exactly invertible:

```sql
-- s5_create_order / s6_batch: every row created has id > the baseline high-water mark.
DELETE FROM order_items WHERE order_id > :orders_hwm;
DELETE FROM orders      WHERE id       > :orders_hwm;
SELECT setval('orders_id_seq',      :orders_hwm,      true);
SELECT setval('order_items_id_seq', :order_items_hwm, true);

-- s4_update_price: prices are restored from a narrow baseline table written at seed time.
UPDATE products p SET price_minor = b.price_minor
  FROM products_price_baseline b
 WHERE p.id = b.id AND p.price_minor IS DISTINCT FROM b.price_minor;

VACUUM (ANALYZE) orders, order_items, products;
```

`price_minor` is `BIGINT` minor units, per the schema decision — which is also what removes the `big.Rat`/`Numeric` asymmetry from the timed path (defect 4).

**Verification, which is what makes this credible rather than clever.** Immediately after the per-rep clone, `isolate.Fingerprint` computes and caches:

```sql
SELECT 'orders' AS rel, count(*), coalesce(sum(hashtextextended(o::text, 0)::numeric), 0) FROM orders o
UNION ALL
SELECT 'order_items', count(*), coalesce(sum(hashtextextended(i::text, 0)::numeric), 0) FROM order_items i
UNION ALL
SELECT 'products', count(*), coalesce(sum(hashtextextended(p::text, 0)::numeric), 0) FROM products p;
```

An order-independent sum-of-hashes, so it is stable under physical reordering. After every compensating restore the fingerprint is recomputed and compared. On mismatch: `isolation.fingerprint_ok = false`, `isolation.fallback_used = true`, the harness performs a full template clone, and the *cell that just ran is re-run*. Runtime ~1.5 s on the 4M-row set; charged to `t_restore`.

### C.3 Ordering, and why randomisation alone is not enough

`internal/orchestrate` derives the variant order inside each repetition from a seeded permutation: `rand.New(rand.NewSource(orderingSeed + int64(rep))).Perm(len(labels))`, with `orderingSeed` recorded in `env.json` and `variant_position_in_rep` recorded in every result file.

**Why randomisation alone is not sufficient, stated in `docs/METHODOLOGY.md`:**

1. Randomisation converts a systematic bias into variance. It does not remove it — it *hides* it inside the confidence interval, which then silently widens and makes small real effects unpublishable.
2. With 7 labels × 10 reps you have 10 observations per label per position bucket. A monotone drift of even 1% per position produces a per-label expected bias of up to ±3% that 10 reps cannot average away, and — the real problem — **cannot detect**, because there is no residual to look at.
3. Table bloat is monotone, not random. `DELETE` + `VACUUM` reclaims tuples but not file size; the heap that variant #7 reads is physically larger than the one variant #1 read, so more pages are touched for the same logical rows.

So three additional controls, all published:

- **Per-rep template clone** (C.2) bounds total drift to one repetition's worth of mutation, not the whole session's.
- **`pg_relation_size` and `pg_total_relation_size` for every mutable relation are captured before and after every cell** and written into the result file as `isolation.relation_bytes_before/after`. A reader can plot drift directly. If `relation_bytes_after != relation_bytes_before` for a *read-only* cell, `results.Validate()` fails the run — that is the assertion that read suites are actually read-only.
- **The A/A alias runs twice per repetition: forced to position 0 and to position `n-1`.** The position-0 vs position-last delta of an identical implementation *is* the measured position effect. It is published as `aa.position_effect_pct` next to the noise floor, and any finding smaller than it is flagged by the same machinery as §D. This converts "I randomised, trust me" into a number.

---

## D. Statistics

### D.1 One definition of throughput

```go
// internal/stats/throughput.go
//
// THE definition of throughput in this repository:
//   throughput = successfully completed operations / wall-clock window
// where the window runs from the INTENDED send time of the first operation to
// the completion timestamp of the last operation to finish.
//
// The alternative — count / Σ(per-op latency) — is deleted, not commented out.
// It reports concurrency × real throughput and is meaningless above 1 worker.
func Throughput(completed int, window time.Duration) float64 {
    return float64(completed) / window.Seconds()
}
```

`throughput_definition` is a literal string field in every result file, so the definition ships with the data.

Enforcement of "one definition, dead one deleted" (§14.18): `internal/stats/onedef_test.go` loads all packages with `golang.org/x/tools/go/packages`, walks every function body, and fails if any identifier matching `(?i)^(throughput|qps|opsper|rateper)` is the LHS of an assignment outside `internal/stats`. Five minutes to write, and a second definition can never be reintroduced.

### D.2 One definition of each percentile

```go
// internal/stats/percentile.go
//
// Method: Hyndman & Fan type 7 — linear interpolation of order statistics at
// rank h = p*(n-1), zero-indexed. This is the default of R's quantile(),
// numpy.percentile, and Go's x/perf; naming it is what lets a reader recompute.
//   h = p*(n-1); lo = floor(h); q = x[lo] + (h-lo)*(x[lo+1]-x[lo])
func Percentile(sortedNs []int64, p float64) (int64, error)
```

Sample floors, hard-refused (`ErrInsufficientSamples`):

| Statistic | Minimum n |
|---|---|
| p50, p90 | 100 |
| p99 | 1,000 |
| p99.9 | 20,000 |
| max | 1 (always emitted, always labelled as one sample) |

`method: "hyndman-fan-type-7"` is a field in the `latency` object of every result file. A refused percentile is emitted as JSON `null`, **never `0`**, and `internal/report` renders it `n/a (n=812)`. A run whose window is shorter than 1 s cannot produce a p99 at any rate below 1000/s, which is the §14.16 smoke-run guard made mechanical.

### D.3 Repetitions

`REPS=10` minimum, enforced in `internal/orchestrate`: `make report` exits non-zero if any published cell has fewer than 10 valid reps. Each rep is a **fresh `bin/dblt-worker` process**, exec'd by the orchestrator with the cell encoded in flags — fresh heap, fresh pacer state, fresh pool, fresh server backends. Process-level repetition is what makes GC-config cells honest.

### D.4 `benchstat` integration

`internal/benchfmt` emits `results/<run-id>/bench.txt`, one line per rep, in `golang.org/x/perf/benchfmt` format:

```
goos: linux
goarch: amd64
pkg: github.com/srkyaganti/db-lt
cpu: Intel(R) Xeon(R) Platinum 8488C
Unit ns/op            better=lower
Unit p50-ns/op        better=lower
Unit p99-ns/op        better=lower
Unit p999-ns/op       better=lower
Unit B/op             better=lower
Unit allocs/op        better=lower
Unit stmts/op         better=lower
Unit rt/op            better=lower
Unit poolwait-ns/op   better=lower
Unit gc-cpu-frac      better=lower
Unit ops/sec          better=higher

BenchmarkOp/tier=L/suite=s1_get_customer/variant=gorm-builder/rate=10000/pool=32/gogc=100/mem=host-16	99871	418337 ns/op	409881 p50-ns/op	712004 p99-ns/op	1284119 p999-ns/op	18344 B/op	214 allocs/op	1.000 stmts/op	2.000 rt/op	1766 poolwait-ns/op	0.0210 gc-cpu-frac	4997.4 ops/sec
```

The iteration count is `count_completed`; the `-16` suffix is `GOMAXPROCS`. Every axis is a `/key=value` pair in the name so `benchstat` can pivot on it.

`make report` runs:

```bash
benchstat -col /variant -row "/tier /suite /rate" \
          -filter "/pool:32 AND /gogc:100 AND /mem:host" \
          results/<run-id>/bench.txt > reports/benchstat.txt

benchstat -col /gogc -row "/variant /mem" \
          -filter "/tier:L AND /suite:s1_get_customer AND /rate:40000" \
          results/<run-id>/bench.txt > reports/benchstat-gc.txt

benchstat -col /pool -row /variant \
          -filter "/tier:L AND /suite:s1_get_customer AND /rate:10000" \
          results/<run-id>/bench.txt > reports/benchstat-pool.txt
```

`reports/benchstat-pool.txt` is the thesis in plain text, and it is the file to paste into the HN comment thread.

`bench.txt` is regenerated by `internal/benchfmt` from the committed JSON, so `make report` stays offline and the benchstat output is a pure function of committed data.

### D.5 The A/A test and automatic floor gating

**Execution.** For every tier, the label set includes `<aa_base>-aa` where `aa_base = "sqlc-pgxpool"` (chosen because it is the reference-implementation baseline every other variant is compared against). It runs the identical constructor (B.1 alias, pointer-asserted) at positions 0 and `n-1` of every repetition.

**Noise floor computation** (`internal/aa`):

```go
type Floor struct {
    Metric        string  // "p50_ns", "p99_ns", "bytes_per_op", ...
    Suite, Tier   string
    PointDeltaPct float64 // |median(B) - median(A)| / median(A) over 10 reps each
    CIHiPct       float64 // upper bound of the 95% CI of the delta (Mann-Whitney/bootstrap, 2000 resamples)
    PositionPct   float64 // position-0 vs position-last delta of the SAME alias
    FloorPct      float64 // = max(PointDeltaPct, CIHiPct, PositionPct)
}
```

`FloorPct` takes the **CI upper bound** rather than the point delta because the point delta of two identical things is an unbiased estimate of zero, and using it would under-report the floor exactly when the sample is small.

On Tier C there is a **second floor**: `TransitFloorPct = (network_rtt_p99_us - network_rtt_p50_us) / latency_p50_us`. The effective floor is `max(FloorPct, TransitFloorPct)`.

**Automatic gating.** `internal/report` computes, for every pairwise delta it is about to render:

```go
type Finding struct {
    A, B       string
    Metric     string
    DeltaPct   float64
    FloorPct   float64
    AboveFloor bool   // |DeltaPct| > FloorPct
}
```

- Markdown tables render `AboveFloor == false` rows struck through with the suffix `— below the A/A noise floor of ±X.X% (n=10×2); not a finding.`
- Vega-Lite series with `AboveFloor == false` are rendered in the neutral grey of the palette with a dashed stroke, and the chart's `subtitle` carries the floor value. The floor is drawn as a shaded band on the y-axis of both hero charts.
- **`cmd/report-generator` exits 1** if any value listed in `reports/HEADLINES.yaml` (the hand-maintained list of numbers that appear in the README and the post) resolves to a `Finding` with `AboveFloor == false`. You cannot commit a regenerated README that quotes a sub-floor number; CI runs `make report` and the diff check catches it. This is the item that is not left to the author's judgement.
- `reports/noise-floor.md` is generated unconditionally, first table in the report, before any finding.

---

## E. Allocation accounting

### E.1 Method

**`runtime/metrics` counter differencing**, not `testing.B`, not `ReadMemStats`.

- `testing.B` is rejected: it cannot drive an open-loop rate-limited multi-worker window, and `b.N` auto-scaling makes the sample count a function of speed.
- `ReadMemStats` is rejected by §14.10; it also performs a full heap sweep-termination.

```go
// internal/allocs/allocs.go
package allocs

const (
    mAllocBytes   = "/gc/heap/allocs:bytes"   // cumulative bytes allocated
    mAllocObjects = "/gc/heap/allocs:objects" // cumulative object COUNT
)

type PerOp struct {
    Allocs uint64 `json:"allocs_per_op"` // OBJECT COUNT.  Tens to hundreds.
    Bytes  uint64 `json:"bytes_per_op"`  // BYTES.         Hundreds to tens of thousands.
    Source string `json:"alloc_source"`
}

type Meter struct{ b0, o0 uint64 }

// Start is called AFTER warm-up and AFTER all worker goroutines are created but
// BEFORE the window opens.  Stop is called AFTER wg.Wait(), on the same
// goroutine, with no workers running — so the delta is attributable.
func Start() *Meter
func (m *Meter) Stop(ops int) PerOp
```

`metrics.Read` briefly stops the world, which is precisely why it is correct here: the STW flushes every P's `mcache` allocation statistics, so both counters are exact and mutually consistent at the read instant. Two reads per rep — negligible, and never inside a sampling loop.

The two boundary reads are taken with the workers joined, so no goroutine other than the benchmark's own can contribute — which is the other half of the §8 warning about attributing every goroutine's allocations to your op count. The `internal/capture` sampler is paused across both reads.

**Independent cross-check.** In the instrumented pass, `internal/profile` writes `allocs-<label>-<suite>.pprof`. `internal/report` parses it with `github.com/google/pprof/profile`, computes `alloc_space/alloc_objects`, and fails the report if it differs from `bytes_per_op / allocs_per_op` by more than 3×. Two independent instruments agreeing is the argument; one instrument is an assertion.

### E.2 The tests that make a transposition fail CI

Three layers. Layer 1 catches a swap in the meter, layer 2 in the schema, layer 3 in physics.

```go
// internal/allocs/allocs_test.go
package allocs

const (
    objSize   = 1024
    objsPerOp = 100
    ops       = 2000
)

// TestPerOpMagnitudesNotTransposed is the five-line test §14.1 asks for.
// It allocates a KNOWN shape — 100 objects of 1 KiB per op — so the two
// quantities differ by three orders of magnitude and a swap cannot survive.
func TestPerOpMagnitudesNotTransposed(t *testing.T) {
    var sink []byte
    m := Start()
    for i := 0; i < ops; i++ {
        for j := 0; j < objsPerOp; j++ {
            b := make([]byte, objSize)
            b[0] = byte(i ^ j) // defeat dead-store elimination
            sink = b
        }
    }
    runtime.KeepAlive(sink)
    got := m.Stop(ops)

    if got.Allocs < 95 || got.Allocs > 130 {
        t.Fatalf("allocs_per_op = %d, want ~%d object allocations (transposed?)",
            got.Allocs, objsPerOp)
    }
    wantBytes := uint64(objsPerOp * objSize) // 102400
    if got.Bytes < wantBytes*9/10 || got.Bytes > wantBytes*13/10 {
        t.Fatalf("bytes_per_op = %d, want ~%d bytes (transposed?)", got.Bytes, wantBytes)
    }
    if got.Bytes <= got.Allocs {
        t.Fatalf("bytes_per_op (%d) <= allocs_per_op (%d): the fields are transposed",
            got.Bytes, got.Allocs)
    }
    if mean := float64(got.Bytes) / float64(got.Allocs); mean < 8 || mean > 1<<20 {
        t.Fatalf("mean object size %.1f B is not a physical value", mean)
    }
}

// TestZeroAllocLoopIsZero guards the other direction: a meter that reports a
// constant would pass the test above by luck.
func TestZeroAllocLoopIsZero(t *testing.T) {
    var x uint64
    m := Start()
    for i := 0; i < 1_000_000; i++ { x += uint64(i) }
    runtime.KeepAlive(x)
    if got := m.Stop(1000); got.Allocs > 2 || got.Bytes > 4096 {
        t.Fatalf("non-allocating loop reported %+v", got)
    }
}
```

```go
// internal/results/validate.go — layer 2 and 3, enforced at WRITE time.
func (r *Record) Validate() error {
    if r.AllocsPerOp > 0 && r.BytesPerOp < r.AllocsPerOp*8 {
        return fmt.Errorf(
            "bytes_per_op=%d < 8*allocs_per_op=%d: smallest Go size class is 8 B; "+
            "fields are transposed", r.BytesPerOp, r.AllocsPerOp)
    }
    if r.AllocsPerOp > 100_000 {
        return fmt.Errorf("allocs_per_op=%d implausible for one DB op", r.AllocsPerOp)
    }
    // ... warmup.distinct_backend_pids == pool.max_conns
    // ... read-only suite => relation_bytes_after == relation_bytes_before
    // ... latency.p99_ns == nil whenever count_completed < 1000
    return nil
}
```

```go
// internal/results/golden_json_test.go — a field-order refactor cannot swap them.
func TestJSONFieldsCarryTheRightValues(t *testing.T) {
    b, _ := json.Marshal(Record{AllocsPerOp: 214, BytesPerOp: 18344})
    var m map[string]any
    json.Unmarshal(b, &m)
    if m["allocs_per_op"] != float64(214) || m["bytes_per_op"] != float64(18344) {
        t.Fatal("allocs_per_op / bytes_per_op JSON tags are crossed")
    }
}
```

The reference repo's published file (`allocs_per_op: 2029, bytes_per_op: 18`) fails `Validate()` on the first branch. That record could not be written by this engine.

---

## F. Continuous capture

### F.1 Client side — `internal/capture`

`runtime/metrics` only. 250 ms ticker on a dedicated goroutine locked to no P in particular, writing into a **preallocated** ring buffer sized `ceil(1.5 * (warmup+window) / 250ms)`, floor 512 slots. Zero allocation after `New`.

```go
type slot struct {
    monoNanos int64
    scalar    [numScalar]float64  // fixed-size array, not a map, not a slice
    histP50   [numHist]float64
    histP99   [numHist]float64
    histP999  [numHist]float64
    histMax   [numHist]float64
    pool      pool.Sample
}
type Ring struct { buf []slot; n int; wrapped bool }
```

If the ring wraps, `timeseries_wrapped: true` is set and the report annotates the chart — a truncated series is never presented as complete.

**Scalar metrics sampled (exact names):**

| # | Metric | Why |
|---|---|---|
| 1 | `/cpu/classes/gc/total:cpu-seconds` | numerator of the §9 headline |
| 2 | `/cpu/classes/total:cpu-seconds` | denominator |
| 3 | `/cpu/classes/user:cpu-seconds` | separates driver CPU from GC and idle |
| 4 | `/cpu/classes/idle:cpu-seconds` | on Tier C this is the metric that shows the client asleep on the network |
| 5 | `/gc/cycles/total:gc-cycles` | GC frequency, differenced |
| 6 | `/gc/heap/goal:bytes` | shows `GOMEMLIMIT` taking effect |
| 7 | `/gc/heap/allocs:bytes` | allocation rate |
| 8 | `/gc/heap/allocs:objects` | object churn rate |
| 9 | `/gc/heap/frees:bytes` | with #7, net heap growth |
| 10 | `/gc/heap/objects:objects` | live object count |
| 11 | `/gc/heap/live:bytes` | live heap at last mark term; the pacer's input |
| 12 | `/gc/limiter/last-enabled:gc-cycle` | **the GOGC=off death-spiral guard firing.** Non-zero in a `GOGC=off+GOMEMLIMIT` cell means the cell is invalid as a "run hot to the ceiling" measurement and must be reported as such |
| 13 | `/memory/classes/heap/objects:bytes` | live heap |
| 14 | `/memory/classes/total:bytes` | total footprint vs the cgroup ceiling |
| 15 | `/memory/classes/heap/released:bytes` | scavenger activity under `GOMEMLIMIT` |
| 16 | `/sched/goroutines:goroutines` | leak detector; must be flat at `workers + ~12` |
| 17 | **`/sync/mutex/wait/total:seconds`** | **pool contention.** The `puddle` semaphore and `database/sql`'s `db.mu` both show up here. This is the metric that turns "pinning the pool helped" into a mechanism, and it is always maintained regardless of `SetMutexProfileFraction`, so it is legal in the clean pass |
| 18 | `/cgo/go-to-c-calls:calls` | must be 0; a non-zero value means a cgo build slipped in and the comparison is invalid |

**Histogram metrics** (`metrics.Float64Histogram`, reduced to p50/p99/p99.9/max per sample using the same `internal/stats` interpolation over bucket counts, so there is still only one percentile definition):

| # | Metric | Why |
|---|---|---|
| 19 | `/gc/pauses:seconds` | full pause distribution, not a mean |
| 20 | **`/sched/latencies:seconds`** | goroutine run-queue delay — where pool contention and GC become user-visible tail latency, and the client-side counterpart of a DB wait event |

The final cumulative state of #19 and #20 is additionally dumped verbatim (all bucket boundaries and counts) to `histograms/<label>__<suite>__r<NN>.json`, because a p99 of a histogram is a lossy summary and rule 4 says ship the artifact.

**Pool stats**, sampled on the same tick via `variant.PoolStatser`, normalised across drivers:

```go
type pool.Sample struct {
    Total, Idle, Acquired          int32
    AcquireCount                   int64  // pgx AcquireCount        | sql: reconstructed
    AcquireWaitTotalNs             int64  // pgx AcquireDuration     | sql: WaitDuration
    EmptyAcquireCount              int64  // pgx EmptyAcquireCount   | sql: WaitCount
    CanceledAcquireCount           int64
    NewConnsCount                  int64  // pgx NewConnsCount       | sql: (derived)
    ClosedMaxIdle, ClosedMaxIdleTime, ClosedMaxLifetime int64 // database/sql only; 0 for pgxpool
}
```

`ClosedMaxIdle` is the smoking gun for the reference repo's defect 2: `database/sql` with `MaxIdleConns=2` and 10 workers closes ~8 connections per round. On `ladder/v0` this counter will be enormous and on `ladder/v1` it will be zero. That single column is the post.

Output: `results/<run-id>/timeseries/<label>__<suite>__r<NN>.csv`, one row per 250 ms tick, header line naming every column with its exact metric path.

### F.2 DB side — `internal/dbcapture`

Runs on a **dedicated `*pgx.Conn` outside every pool**, connected as role `dblt_observer` with `application_name='dblt-capture'`. Never shares a connection with the benchmark, so it cannot consume a pool slot or appear in a pool wait.

**Snapshot before and after each cell** (after warm-up, before the window opens; and immediately after `wg.Wait()`), diffed, written to `dbstats/<label>__<suite>__r<NN>.json`:

1. **`pg_stat_statements`** — `WHERE dbid = (SELECT oid FROM pg_database WHERE datname=current_database()) AND userid = (SELECT oid FROM pg_roles WHERE rolname='dblt_bench')`. Columns: `queryid, query, calls, plans, total_plan_time, total_exec_time, mean_exec_time, stddev_exec_time, rows, shared_blks_hit, shared_blks_read, shared_blks_dirtied, shared_blks_written, local_blks_*, temp_blks_*, shared_blk_read_time, shared_blk_write_time, wal_records, wal_fpi, wal_bytes, jit_functions, jit_generation_time`. **Never `pg_stat_statements_reset()`** — it is global, it would corrupt any concurrent observer, and it makes the run non-idempotent. Diff, always.
2. **`pg_stat_database`** for the current DB — `xact_commit, xact_rollback, blks_read, blks_hit, tup_returned, tup_fetched, tup_inserted, tup_updated, tup_deleted, temp_files, temp_bytes, deadlocks, blk_read_time, blk_write_time, session_time, active_time, idle_in_transaction_time, sessions, sessions_abandoned`.
3. **`pg_stat_bgwriter`** — `buffers_clean, maxwritten_clean, buffers_alloc`.
4. **`pg_stat_checkpointer`** — `num_timed, num_requested, write_time, sync_time, buffers_written`. **PostgreSQL 17 moved the checkpoint columns out of `pg_stat_bgwriter` into `pg_stat_checkpointer`.** Both views are queried; `dbcapture` reads `server_version_num` at startup and selects the correct set, and records which it used. Getting this wrong on PG17 silently produces zeros, which is exactly the class of thing HN checks.
5. **`pg_stat_io`** (PG16+) — per `backend_type × object × context`: `reads, read_time, writes, write_time, writebacks, extends, extend_time, hits, evictions, reuses, fsyncs, fsync_time`. This is the best available separation of client-driven I/O from checkpointer I/O and it is what distinguishes "the write suite is slow" from "the checkpointer fired mid-window".
6. **`pg_stat_wal`** — `wal_records, wal_fpi, wal_bytes, wal_buffers_full, wal_write, wal_sync, wal_write_time, wal_sync_time`.
7. **`pg_stat_user_tables`** for the mutable relations — `n_tup_ins/upd/del, n_live_tup, n_dead_tup, last_autovacuum, autovacuum_count`, plus `pg_relation_size` / `pg_total_relation_size` (feeds `isolation.relation_bytes_*`). An autovacuum firing mid-window is recorded and the cell is flagged `autovacuum_during_window: true`.
8. **`pg_settings`** for 24 pinned GUCs (`shared_buffers`, `work_mem`, `max_connections`, `wal_level`, `synchronous_commit`, `checkpoint_timeout`, `max_wal_size`, `effective_io_concurrency`, `random_page_cost`, `jit`, …) — captured once per run into `env.json`, so "you tuned Postgres differently between tiers" is answerable.

**Wait-event sampling**, separate goroutine on the same observer connection, **100 ms** period (a sampler needs finer resolution than a counter):

```sql
SELECT clock_timestamp(), state, wait_event_type, wait_event, count(*)
  FROM pg_stat_activity
 WHERE datname = current_database()
   AND application_name = 'dblt-bench'
   AND pid <> pg_backend_pid()
 GROUP BY 1,2,3,4;
```

Into a preallocated ring → `db_waits/<label>__<suite>__r<NN>.csv`. The top-5 wait events by share are folded into `db.top_wait_events` in the result JSON. The expected Tier C result is `Client:ClientRead` dominating at >60%, which is the server's own testimony that it is waiting on the network — the perfect corroboration for the headline.

### F.3 Avoiding double counting

Four rules, all mechanical:

1. **Role-based exclusion.** Three roles: `dblt_bench` (the only role the variants use), `dblt_observer` (read-only, `pg_monitor`, all capture queries), `dblt_admin` (`CREATEDB`, clone and restore only). Every `pg_stat_statements` diff filters `userid = dblt_bench`; every `pg_stat_activity` sample filters `application_name = 'dblt-bench'`. Capture traffic and isolation DDL therefore cannot appear in the measurement. This is stronger than filtering by query text, which breaks the moment a variant emits a query that resembles a capture query.
2. **Temporal exclusion.** Snapshots bracket the measured window only. Warm-up, the barrier, `BarrierWarm`'s `pg_backend_pid()` calls, and the compensating restore all fall outside both snapshots. The client-side `counter.Tracer` is armed by `atomic.StoreUint32(&armed, 1)` at `t0` and disarmed after `wg.Wait()`, so it counts the same statements the server-side diff counts.
3. **Two independent statement counts must agree.** `statements_per_op` (client tracer) and `statements_per_op_server` (`Σcalls / count_completed` from the `pg_stat_statements` diff) are both published. `internal/report` fails if they differ by more than 0.5%. Disagreement means either the tracer missed a code path (GORM's `Preload` issuing a query outside the callback the tracer hooked — precisely the N+1 claim being tested) or the role filter is wrong. Either way the run is not publishable until it is explained. This is the mechanism that makes the "`Preload` generates N+1, not as a rumour but as something you can see in the data" claim defensible.
4. **No cloud API call from the client process during a timed window** (F.4). CloudWatch/PI traffic on the measured NIC would be counted by the `net.Conn` byte counters and would perturb the very network the tier exists to measure.

### F.4 Tier C — `internal/cloudcapture`

Separate binary `cmd/dblt-cloudpull`, run **after** all reps of a tier complete. AWS SDK v2, profile `personal`, region `us-east-1`.

- **CloudWatch `GetMetricData`**, namespace `AWS/RDS`, dimension `DBInstanceIdentifier=dblt-pg17`, period 60 s, window `[run_start-120s, run_end+300s]`: `CPUUtilization`, `ReadIOPS`, `WriteIOPS`, `ReadThroughput`, `WriteThroughput`, `ReadLatency`, `WriteLatency`, `DatabaseConnections`, `NetworkReceiveThroughput`, `NetworkTransmitThroughput`, `FreeableMemory`, `FreeStorageSpace`, `DiskQueueDepth`, `WriteIOPSLocalStorage`, `EBSIOBalance%`, `EBSByteBalance%`, `BurstBalance`. The last three are captured **to prove they are flat/absent** — a gp3 volume with provisioned IOPS should never throttle, and publishing the proof is cheaper than answering the question. → `cloud/cloudwatch.json`.
- **RDS Enhanced Monitoring at 1 s**, pulled from the CloudWatch Logs group `RDSOSMetrics`, log stream = the instance's `DbiResourceId`, via `FilterLogEvents`. Gives 1 Hz `cpuUtilization{user,system,wait,idle,steal}`, `loadAverageMinute`, `diskIO`, `network`, `memory`. This is far better resolution than 60 s CloudWatch and is the actual server-side timeline. → `cloud/rds_os_metrics.jsonl`.
- **Performance Insights `GetResourceMetrics`**: `db.load.avg` sliced by `db.wait_event.name` and by `db.sql_tokenized.id`, `PeriodInSeconds=1`, falling back to 60 with `pi_granularity_seconds` recorded if the API rejects 1 for the retention tier. → `cloud/pi_db_load.json`.
- **`DescribeDBInstances`** once, for `db_instance_class`, `EngineVersion`, `StorageType`, `Iops`, `StorageThroughput`, `AvailabilityZone`, `MultiAZ`, `PerformanceInsightsEnabled`, `AutoMinorVersionUpgrade` → folded into `env.json`. The engine version there is cross-checked against `SHOW server_version` and the run fails on mismatch.

**PI is corroboration, never a source.** `pg_stat_activity` sampling is the primary wait-event instrument on both tiers, so Tier L and Tier C remain directly comparable; PI's `db.load.avg` is plotted alongside it in the appendix and no headline number comes from it. Stated in `docs/METHODOLOGY.md`.

### F.5 Clock alignment

- **Client samples** carry monotonic nanoseconds. Two anchor pairs — `(wall_unix_nanos, mono_nanos)` from a single `time.Now()` at window open and at window close — let anyone convert to wall time and simultaneously see how far the wall clock drifted against the monotonic clock during the window. No sample is ever timestamped with a bare wall clock.
- **DB samples** carry the server's `clock_timestamp()`. The observer records its own monotonic time immediately before and after each capture round trip and assigns the sample the **midpoint**, storing `db_sample_rtt_ns` so the alignment error is explicitly bounded at ±rtt/2 rather than assumed away.
- **Offset fit.** At the start and end of every run, `internal/probe` executes 200 sequential `SELECT clock_timestamp()` calls and applies Cristian's algorithm to the **minimum-RTT** sample: `offset = t_server - (t_send + rtt_min/2)`. Published as `clock.db_clock_offset_ns` with `clock.db_clock_offset_uncertainty_ns = rtt_min/2`. Both the start and end fits are stored so relative drift over the run is visible.
- **No assumption of NTP agreement between EC2 and RDS.** The EC2 client runs `chronyd` against the Amazon Time Sync Service at `169.254.169.123` (configured in user-data), and `chronyc tracking` output is captured verbatim into `env.json`. The RDS instance's clock is not controllable, which is exactly why the offset is fitted rather than trusted.
- **Alignment rule for charts:** any chart overlaying a client series and a DB series is drawn on the *client* monotonic axis with the DB series shifted by `db_clock_offset_ns`, and the ±uncertainty is drawn as a horizontal error bar in the legend. On Tier C the uncertainty (~200 µs) is comparable to the latencies being plotted, so time-aligned overlays are used for **rate**-shaped quantities only (IOPS, CPU, wait-event share), never for per-operation latency attribution.

---

## G. The GC / throughput / memory matrix, adapted

### G.1 The DB-specific adaptation

A JSON encoder's working set scales with the encode buffer, so the memory ceiling is the interesting axis. A DB client's working set is bounded by *rows in flight*, which is bounded by *pool size*. So the memory axis is demoted and a **pool-size axis** is promoted in its place — and the pool axis is the repo's thesis anyway.

Axes: `variant × suite × offered rate × pool size × GC config × memory ceiling × tier`.

### G.2 The cell list

Measurement window **10 s** at every rate (yields 20k samples at 2k/s — the p99.9 floor — and 400k at 40k/s). Per-rep wall clock:

| Phase | s |
|---|---|
| process start, DSN, pool fill, capture start | 1.5 |
| N-connection barrier | 0.7 |
| read-only warm-up | 6.0 |
| **measurement window** | **10.0** |
| pre/post `pg_stat_*` snapshot + RTT probe | 1.6 |
| gzip + write | 0.4 |
| compensating restore + fingerprint (mutating suites only) | +3.0 |
| **total** | **20.2 read / 23.2 write** |

`REPS=10`. Budget 3.0 h = 10,800 s, less 900 s of fixed overhead (20 template clones @25 s, golden verify, seed check, cloud pull, RTT calibration) = **9,900 s ≈ 49 cells**.

**Tier C — 18 cells, 1,050 reps-seconds… precisely: 150 read reps + 30 write reps = 3,690 s (1.03 h).**

| Group | Labels | Suite | Rate | Cells |
|---|---|---|---|---|
| C-A | all 8 (7 variants + `sqlc-pgxpool-aa`) | `s1_get_customer` | 5,000/s | 8 |
| C-B | 7 variants | `c1_order_details` | 5,000/s | 7 |
| C-C | `pgx-raw`, `sqlc-pgxpool`, `gorm-builder` | `s5_create_order` | 5,000/s | 3 |

Fixed on Tier C: `pool=32`, `GOGC=100`, no cgroup, `GOMEMLIMIT` unset, TLS on. Rate 5,000/s is ~45% of the measured saturation point for the slowest variant, recorded in `env.json` as `rate_selection_basis`.

**Tier L — 31 cells, 280 read reps + 30 write reps = 6,290 s (1.75 h).**

| Group | Labels | Suite | Rate | Pool | GC / mem | Cells |
|---|---|---|---|---|---|---|
| L-A hero rate sweep | `pgx-raw`, `sqlc-pgxpool`, `sqlx-stdlib`, `gorm-builder`, `bun` | `s1_get_customer` | 2k, 10k, 40k | 32 | GOGC=100, host mem | 15 |
| L-B GC / memory | `pgx-raw`, `sqlc-pgxpool`, `gorm-builder` | `s1_get_customer` | 40k | 32 | `GOGC=off` + `GOMEMLIMIT=512MiB` + cgroup `MemoryMax=640M` | 3 |
| L-C pool (the thesis) | `sqlc-stdlib`, `gorm-builder` | `s1_get_customer` | 10k | 8, 128 | GOGC=100, host | 4 |
| L-D ORM-specific | `pgx-raw`, `sqlc-pgxpool`, `sqlc-stdlib`, `gorm-builder`, `bun` | `c1_order_details` | 10k | 32 | GOGC=100, host | 5 |
| L-E write | `pgx-raw`, `sqlc-pgxpool`, `gorm-builder` | `s5_create_order` | 10k | 32 | GOGC=100, host | 3 |
| L-F A/A | `sqlc-pgxpool-aa` | `s1_get_customer` | 10k | 32 | GOGC=100, host | 1 |

**Total: 49 cells, 490 reps, ≈ 9,980 s of rep time + 900 s overhead = 3.02 h.** The budget holds, barely, and only after the reductions below.

### G.3 The budget does not hold for the full matrix. Exactly what is cut, and what is lost

The full matrix — 7 variants + aa × 3 suites × 3 rates × 3 pool sizes × 3 GC configs × 2 memory ceilings × 2 tiers = 2,592 cells, 25,920 reps, **≈ 145 hours.** Reductions, in the order applied:

| # | Axis reduced | From → to | What is lost |
|---|---|---|---|
| 1 | **Suite** | 11 → 3 (`s1`, `c1`, `s5`) in the matrix | The other 8 suites get no matrix coverage. **Recovered in run 2** (below), not abandoned. |
| 2 | **Rate, on Tier C** | 3 → 1 (5,000/s) | No Tier C knee. The cloud claim becomes a single-rate claim and must be worded as one: "at 5,000 ops/s on RDS in the same AZ", never "on RDS". This is a real loss and the post must not paper over it. |
| 3 | **GC config** | 3 → 2, Tier L only (`GOGC=100`, `GOGC=off+GOMEMLIMIT`) | `GOGC=400` is dropped entirely; no statement about whether a laxer pacer helps a DB client. Cheapest thing to add back: 3 cells ≈ 10 min. |
| 4 | **Memory ceiling** | 4 → 2 (host, 512 MiB), 3 labels, one rate | No knee-position claim on the memory axis. The publishable statement shrinks to "at 40k ops/s, a 512 MiB ceiling with `GOGC=off` moved p99 by X% for these three clients." |
| 5 | **Pool size** | 3 × all variants → 2 extra sizes × 2 `database/sql` variants | The pool sweep covers only the two variants where `MaxIdleConns=2` bites. Defensible — it is where the effect lives — but it cannot be stated as a general result across all seven variants. |
| 6 | **GC axis on Tier C** | present → absent | No claim that `GOMEMLIMIT` behaves the same over a network. Mitigation, stated in the post: GC CPU fraction is a client-side property that added network latency can only *mask*, not change, and the Tier L GC plane plus the Tier C `/cpu/classes/idle:cpu-seconds` series together support that reading. It is an argument, not a measurement, and is labelled as one. |

**Run 2, outside this budget.** The 8 remaining suites × 8 labels at Tier L, rate 10k, base config = 64 cells = 3.6 h, published under its own tag `db-lt/<date>-run2` with its own `env.json`. Breadth is a second session, not a compromise inside the first.

**One line on the constraint itself:** at roughly $1.70/h for `c7i.4xlarge` + `db.m7g.2xlarge` on-demand, the full 7-hour ideal matrix costs about $12 — the binding constraint is unattended wall-clock, not money, so if `shutdown -h +480` and an S3 artifact sync are acceptable, raising the budget to 7 h recovers reductions 2, 3, 4 and 6 entirely. Verify current pricing before quoting it in the post (§16).

### G.4 Per-cell reporting

Every cell reports: p50 / p99 / p99.9 latency, throughput, `kept_up`, GC CPU fraction, GC cycles/s, mean and max pause, heap goal, allocation rate (bytes/s and objects/s), `pool_waits`, `mutex_wait_total_ns`, `sched_latency_p99_ns`, `statements_per_op`, `round_trips_per_op`, server `exec_time_ms_per_op`, and the top-5 wait-event shares. `kept_up == false` cells are reported as failures to keep up, never as latency numbers.

### G.5 The two hero charts

**Hero 1 — "It was the pool."** Two panels side by side, shared log-log axes. x = offered rate (2k, 10k, 40k), y = p99 latency (µs). One line per variant. **Left panel: `ladder/v0` (library-default pools). Right panel: `ladder/v1` (pools pinned identically).** Nothing else differs between the panels, and `git diff ladder/v0..ladder/v1` is linked in the caption. The finding is that a fan of five widely separated lines on the left collapses into a bundle on the right. The A/A floor is a shaded band; any line inside the band is drawn dashed grey. It is a shape, not a number, and it is the entire thesis in one image.
*Alt text:* "p99 latency versus offered request rate for five Go Postgres clients, at library-default connection pool settings (left) and with all pools pinned to 32 connections (right). At defaults the clients span 4× at 40,000 requests per second; pinned, they span 1.2×."

**Hero 2 — "The network eats it."** Horizontal stacked bars, one row per variant, two row-groups (Tier L above, Tier C below), x = p50 latency in µs on a linear axis. Each bar decomposes into three measured segments: **client CPU** (from the Tier L p50 minus loopback RTT minus server exec time), **network RTT floor** (from `probe.pg_empty_query_rtt` p50), and **server execution** (`pg_stat_statements.mean_exec_time`). The residual is drawn as a labelled "unattributed" segment rather than hidden. Tier L bars are ~90 µs wide with a visible variant-dependent CPU segment; Tier C bars are ~500 µs wide with the same segment reduced to a sliver against a constant 412 µs network block.
*Alt text:* "p50 latency decomposed into client CPU, network round-trip floor, and server execution time, for seven Go Postgres clients on loopback and on RDS in the same availability zone. On RDS the client-CPU segment that differs between libraries is 3% of the bar; the network segment is identical for all seven."

**Required by §9, kept but demoted:** GC CPU fraction vs offered rate at fixed memory, Tier L. The expected result is a near-flat set of lines below 4%, and **a flat line is the publishable result** — "the GC is not where your ORM overhead goes" is a finding, and per §15 a refuted expectation is worth more than another win.

---

## H. The instrumented pass

`make profile` runs `bin/dblt-worker --profile`, a different code path from `make bench`, at `REPS=3`, one rate (10k Tier L / 5k Tier C), on all 7 variants × 3 suites. Its output directory is `profiles/<run-id>/` and it writes a zero-byte marker file `profiles/<run-id>/PROFILE_ONLY`; `cmd/report-generator` refuses to read any latency number from a directory containing that marker. Headline numbers cannot come from the instrumented pass by construction.

What it turns on that `make bench` does not:

| Setting | Value | Why this value |
|---|---|---|
| `runtime.SetMutexProfileFraction(n)` | **5** | 1-in-5 contention events. `puddle`'s semaphore and `database/sql`'s `db.mu` are hot enough that fraction 1 costs ~5% throughput; 5 keeps it near 1% and still resolves the pool. Reset to 0 before exit. |
| `runtime.SetBlockProfileRate(n)` | **10000** (ns) | Sample one blocking event per 10 µs of blocking. DB waits are 100 µs–1 ms, so essentially every real block is captured while sub-microsecond channel noise is not. |
| `GODEBUG=gctrace=1` | on | One line per GC, free, no code. |
| `pprof.StartCPUProfile` | whole 10 s window | |
| `runtime/trace` | **7 s**, starting at `t0 + 3s` | Fixed 7 s so the file is bounded; started 3 s in so it lands after the pacer settles. `trace_window_sec: 7`, `trace_start_offset_sec: 3` recorded. |
| `net/http/pprof` | `127.0.0.1:6060` | **Loopback only.** On EC2, `0.0.0.0:6060` is a live goroutine dump on the public internet. |
| `cmd/dblt-pprofpull` | sidecar, 10 s cadence | Continuous profiling with no vendor and no agent. |

`GOGC`, `GOMEMLIMIT`, pool spec, rate and seed are identical to the corresponding clean cell, so the pair is comparable.

**Artifacts written** — `profiles/<run-id>/`:

```
env.json                                     # same §5 schema, profiling_enabled: true
PROFILE_ONLY                                 # marker; report-generator refuses latency here
cpu-<label>-<suite>.pprof
heap-<label>-<suite>.pprof                   # inuse_space/inuse_objects, after runtime.GC()
allocs-<label>-<suite>.pprof                 # alloc_space/alloc_objects; cross-checks §E
mutex-<label>-<suite>.pprof
block-<label>-<suite>.pprof
goroutine-<label>-<suite>.txt                # debug=2 full stacks, captured mid-window
threadcreate-<label>-<suite>.pprof
trace-<label>-<suite>.out                    # exactly 7 s
gctrace-<label>-<suite>.log                  # raw GODEBUG output
gctrace-<label>-<suite>.csv                  # parsed: cycle, wall_ms, cpu_ms, pause_us, heap_before/after/goal
pprofpull/<label>-<suite>/cpu-<unix>.pprof
pprofpull/<label>-<suite>/heap-<unix>.pprof
pprofpull/<label>-<suite>/mutex-<unix>.pprof
pprofpull/<label>-<suite>/block-<unix>.pprof
perturbation.json
```

**`perturbation.json` is the honest artifact.** For each (label, suite) it records `p50_clean_ns`, `p50_profiled_ns`, `p99_clean_ns`, `p99_profiled_ns`, `throughput_clean`, `throughput_profiled`, and the percent deltas. It makes "headline numbers come only from the clean pass" a measured claim rather than an assertion, and it pre-empts the HN question "how much did your profiler cost you?" with a number. `internal/report` renders it as a table in `reports/profiling.md`.

`make images` generates `docs/images/flame-<label>-<suite>.png` (`go tool pprof -png`) and `docs/images/trace-<label>-<suite>.png`, and emits the speedscope URLs pinned to the run tag into `reports/profiling.md`.

---

## I. The results schema

### I.1 Run directory layout

```
results/<run-id>/
  env.json                                    # §5 fingerprint + DB/tier/cloud fields
  manifest.json                               # cell list, ordering_seed, per-rep status, clone timings
  bench.txt                                   # benchstat input, regenerated by make report
  probe/rtt.json                              # network RTT probe, per tier (I.3)
  probe/clock.json                            # DB clock offset fits, start and end
  samples/<label>__<suite>__r<NN>.json.gz     # THE artifact: full arrays
  dbstats/<label>__<suite>__r<NN>.json        # pg_stat_* diffs
  timeseries/<label>__<suite>__r<NN>.csv      # §8 runtime/metrics + pool stats @250ms
  db_waits/<label>__<suite>__r<NN>.csv        # pg_stat_activity wait sampling @100ms
  histograms/<label>__<suite>__r<NN>.json     # raw /gc/pauses and /sched/latencies buckets
  cloud/cloudwatch.json                       # Tier C only
  cloud/pi_db_load.json                       # Tier C only
  cloud/rds_os_metrics.jsonl                  # Tier C only, 1 Hz
  summary.json                                # computed percentiles; convenience only
```

Sample files are gzipped, never downsampled (§10). A 400k-sample cell is ~4.8 MB of JSON, ~1.1 MB gzipped; the full 490-rep session is roughly 180 MB committed. That is the asset.

### I.2 Full sample-file example

```json
{
  "schema_version": 2,
  "run_id": "2026-08-14T09-12-33Z-c7i4xl-tierC-run1",
  "git_commit": "b31f0aecb4f2b9d3c8a10e77d4b2f5619a0c3d8e",
  "git_tag": "db-lt/2026-08-14-run1",
  "git_dirty": false,
  "generated_by": "bin/dblt-worker --cell C-A/gorm-builder/s1_get_customer --rep 3",

  "tier": "C",
  "label": "gorm-builder",
  "variant": "gorm-builder",
  "aa_alias_of": null,
  "suite": "s1_get_customer",
  "suite_mutates": false,
  "rep": 3,
  "reps_total": 10,
  "variant_position_in_rep": 5,
  "ordering_seed": 20260814,
  "valid": true,

  "db_engine": "postgres",
  "db_version": "17.5",
  "db_version_num": 170005,
  "db_instance_class": "db.m7g.2xlarge",
  "db_storage": { "type": "gp3", "provisioned_iops": 12000, "provisioned_throughput_mibps": 500 },
  "db_availability_zone": "us-east-1a",
  "db_multi_az": false,
  "db_tls": true,
  "db_tls_version": "TLSv1.3",
  "db_tls_cipher": "TLS_AES_128_GCM_SHA256",
  "client_instance_type": "c7i.4xlarge",
  "client_availability_zone": "us-east-1a",

  "network_rtt_probe": "pg_empty_query",
  "network_rtt_min_us": 388.4,
  "network_rtt_p50_us": 412.7,
  "network_rtt_p99_us": 631.2,
  "network_rtt_p50_us_post": 414.1,
  "network_rtt_extended_delta_us": 6.8,

  "offered_rate_per_sec": 5000,
  "achieved_rate_per_sec": 4998.6,
  "workers": 32,
  "pool": {
    "driver": "database/sql",
    "max_conns": 32, "min_conns": 32, "max_idle_conns": 32,
    "max_conn_lifetime_sec": 0, "max_conn_idle_time_sec": 0,
    "health_check_period_sec": 0, "statement_cache_mode": "prepare",
    "spec_sha256": "9f2c1b…"
  },

  "warmup": {
    "read_only": true, "duration_sec": 6.0, "rate_per_sec": 5000,
    "required_conns": 32, "distinct_backend_pids": 32, "barrier_ok": true,
    "plans_per_op_in_window": 0.0004, "incomplete": false,
    "backend_pids": [12841, 12842, 12843, "… 32 values …"]
  },

  "seed": 42,
  "worker_seeds": "seed+workerID",
  "count_attempted": 50000,
  "count_completed": 49988,
  "count_errors": 12,
  "errors_by_class": { "no_rows": 12, "timeout": 0, "conn": 0, "serialization": 0, "other": 0 },

  "kept_up": true,
  "queue_delay_p99_ns": 210044,
  "max_queue_delay_ns": 1840221,
  "backlog_slope_ns_per_sec": 412.0,

  "duration_sec": 10.0031,
  "clock": {
    "anchor_start_wall_unix_nanos": 1786000353120441000,
    "anchor_start_mono_nanos": 8123441000,
    "anchor_end_wall_unix_nanos": 1786000363123551000,
    "anchor_end_mono_nanos": 18126551000,
    "db_clock_offset_ns": -1842113,
    "db_clock_offset_uncertainty_ns": 194200
  },

  "latency_ns": [412117, 398220, 405881, "… 49988 values …"],
  "service_ns": [401004, 388910, 396440, "… 49988 values …"],
  "queue_delay_ns": [11113, 9310, 9441, "… 49988 values …"],
  "error_latency_ns": [402111, "… 12 values …"],

  "latency": {
    "method": "hyndman-fan-type-7",
    "p50_ns": 409881, "p90_ns": 471220, "p99_ns": 712004, "p999_ns": 1284119,
    "min_ns": 381442, "max_ns": 8412009, "mean_ns": 418337, "stddev_ns": 61220
  },
  "throughput_ops_per_sec": 4997.4,
  "throughput_definition": "count_completed / (t_last_completion - t_first_intended)",

  "allocs_per_op": 214,
  "bytes_per_op": 18344,
  "alloc_source": "runtime/metrics /gc/heap/allocs:objects and /gc/heap/allocs:bytes, differenced across the window with workers joined",

  "statements_per_op": 1.0,
  "statements_per_op_server": 1.0002,
  "round_trips_per_op": 2.0,
  "bytes_sent_per_op": 148,
  "bytes_received_per_op": 402,

  "pool_waits": {
    "count": 4102, "total_ns": 88214003, "mean_ns": 21505, "p99_ns": 41220,
    "empty_acquire_count": 4102, "canceled_acquire_count": 0,
    "new_conns_count": 0, "closed_max_idle": 0, "closed_max_lifetime": 0
  },

  "gc": {
    "cpu_fraction": 0.021, "cycles": 37,
    "pause_p50_ns": 48000, "pause_p99_ns": 214000, "pause_max_ns": 412000,
    "heap_goal_bytes": 1073741824, "live_bytes_p99": 214003712,
    "limiter_last_enabled_cycle": 0
  },
  "sched_latency_p50_ns": 1204,
  "sched_latency_p99_ns": 21004,
  "mutex_wait_total_ns": 91002114,
  "goroutines_max": 47,
  "cgo_calls": 0,

  "db": {
    "exec_time_ms_per_op": 0.211, "plan_time_ms_per_op": 0.0,
    "rows_per_op": 1.0,
    "shared_blks_hit_per_op": 6.0, "shared_blks_read_per_op": 0.0,
    "wal_bytes_per_op": 0, "temp_bytes_per_op": 0,
    "xact_commit": 49988, "xact_rollback": 0,
    "autovacuum_during_window": false,
    "checkpointer_source": "pg_stat_checkpointer",
    "top_wait_events": { "Client:ClientRead": 0.61, "CPU": 0.33, "IO:DataFileRead": 0.06 }
  },

  "isolation": {
    "mode": "none",
    "template_clone_rep_scope": true,
    "clone_ms": 24118,
    "fingerprint_ok": true,
    "fallback_used": false,
    "relation_bytes_before": { "orders": 412000000, "order_items": 1204000000, "products": 388000000 },
    "relation_bytes_after":  { "orders": 412000000, "order_items": 1204000000, "products": 388000000 }
  },

  "gogc": "100",
  "gomemlimit_bytes": 0,
  "cgroup_memory_max_bytes": 0,
  "gomaxprocs": 16,
  "go_version": "go1.26.2",
  "library_versions": { "gorm.io/gorm": "v1.31.1", "gorm.io/driver/postgres": "v1.6.0", "github.com/jackc/pgx/v5": "v5.9.2" },
  "profiling_enabled": false,
  "timeseries_wrapped": false
}
```

`isolation.mode` is `"compensating_restore"` on mutating suites, `"none"` on read-only ones. `manifest.json` carries `db_image_digest` for Tier L (`postgres@sha256:…`, never `17-alpine`) and the RDS identifiers for Tier C.

### I.3 The network RTT probe

Tier C's noise floor for every finding is the client→DB round trip, so it is measured, not assumed, and it is published.

`internal/probe` implements four methods, all written to `probe/rtt.json`:

| Method | What it is | n |
|---|---|---|
| `icmp` | ICMP echo to the RDS endpoint IP | 1,000 |
| `tcp_connect` | raw `net.DialTimeout` to :5432, SYN→SYN-ACK | 200 |
| **`pg_empty_query`** | **the canonical one.** Simple-protocol execution of `";"` — Postgres parses nothing and replies `EmptyQueryResponse` + `ReadyForQuery`. Exactly one round trip, essentially zero server work | 5,000 |
| `pg_select1_extended` | `SELECT $1::int` over the extended protocol on a server-prepared statement — the same protocol the benchmark uses | 5,000 |

Rules:

1. **`network_rtt_p50_us` in every result file is the p50 of `pg_empty_query`.** ICMP is recorded but never used as the floor: AWS deprioritises ICMP, RDS may not answer at all, and it traverses neither the TLS session nor the same socket options. `pg_empty_query` runs on a connection created with the identical DSN, TLS config, and TCP options as the benchmark's pool, so it measures the benchmark's own path.
2. Run **sequentially, concurrency 1**, with no other load, immediately before and immediately after each cell's measurement window. Both p50s are stored (`network_rtt_p50_us`, `network_rtt_p50_us_post`) and the report uses **the larger** as the floor.
3. `pg_select1_extended.p50 − pg_empty_query.p50` is published as `network_rtt_extended_delta_us` — the cost of the extended protocol's extra message exchange, which is a real and rarely-published number and directly supports the ladder v4 `binary params` rung.
4. **The floor is enforced, not narrated.** `internal/aa` computes `TransitFloorPct = (network_rtt_p99_us − network_rtt_p50_us) / latency_p50_us` and the effective floor for every Tier C finding is `max(AAFloorPct, TransitFloorPct)`. Any Tier C variant-to-variant delta below it is auto-struck-through in the generated report and fails the `HEADLINES.yaml` gate (§D.5).
5. **Tier L's floor is published in the same table.** Loopback `pg_empty_query` p50 lands around 25–40 µs against ~412 µs on Tier C. Printing the two floors side by side, before any finding, *is* the headline: the ORM difference that is resolvable at 30 µs is not resolvable at 412 µs, and the reader sees that in the first table of the report rather than in a footnote (§14, framing).