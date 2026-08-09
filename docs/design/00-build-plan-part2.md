## 12. The GC × rate × memory matrix, with wall-clock arithmetic

### 12.1 What the axes are, after the DB adaptation

`BENCHMARK-STANDARD` §9 was written for a JSON encoder, whose working set scales with the encode buffer. A Postgres client's working set is bounded by *rows in flight*, which is bounded by pool size — so the DB adaptation keeps every §9 axis at full cardinality and **adds** pool size as a fifth axis rather than trading memory away for it. Nothing is deleted.

| Axis | Values | Cardinality |
|---|---|---|
| Label (implementation) | `pgx-raw`, `sqlc-pgxpool`, `sqlc-stdlib`, `gorm-builder`, `bun` | 5 |
| Suite | `R1` (point read — the cheapest op, where client CPU is the largest fraction), `R6` (nested — the allocation-heaviest op) | 2 |
| Offered rate | `1× / 2× / 4×` the calibrated base rate from `infra/params/workload.json` (`R1`: 3,000 / 6,000 / 12,000 ops/s; `R6`: 800 / 1,600 / 3,200 ops/s) | 3 |
| Memory ceiling | host (no cgroup, `GOMEMLIMIT` unset), 2 GiB, 1 GiB, 512 MiB — each as a `(cgroup MemoryMax, GOMEMLIMIT)` pair at a fixed 0.8 ratio: `(host,∅)`, `(2560M, 2GiB)`, `(1280M, 1GiB)`, `(640M, 512MiB)` | 4 |
| GC config | `GOGC=100`, `GOGC=off` + `GOMEMLIMIT`, `GOGC=400` | 3 |
| Tier | L | 1 |

Full crossing: **5 × 2 × 3 × 4 × 3 = 360 cells.** Ten of those — `(GOGC=100, host, 1× rate)` for each of the 5 labels × 2 suites — are already produced by the base matrix in run 1 / run 2 and are not re-run. **350 new cells.**

Two axis interactions are *not* collapsed, because collapsing them is where a wrong conclusion would come from:

- `GOGC=off` with **no** memory ceiling is a legal cell (the pacer is then bounded only by host memory) and it is the control that shows what `GOMEMLIMIT` is actually doing. `GOGC=400` at 512 MiB is also legal and is the cell most likely to trip `/gc/limiter/last-enabled:gc-cycle`.
- Every cell where `/gc/limiter/last-enabled:gc-cycle` moves is written, marked `gc_limiter_fired: true`, and reported as *"the death spiral fired"* — not as a latency number. That is a finding about `GOGC=off`, and it is exactly the cell a reader would want and nobody publishes.

Tier C carries no GC axis. The reason is stated as an argument, not a measurement, in `docs/LIMITATIONS.md`: GC CPU fraction is a client-side property that added network latency can only *mask*, never change, and the Tier L GC plane plus the Tier C `/cpu/classes/idle:cpu-seconds` series support that reading. A one-cell confirmation (`gorm-builder`, `R6`, `GOGC=off` + 512 MiB, Tier C) runs in run 5 so the argument has a datapoint attached to it.

### 12.2 Honest per-cell timing

There is no such thing as a 10-second cell. A cell is a fresh process (§10), and the process pays for everything around the window:

| Phase | Tier L (s) | Tier C (s) | Why it exists |
|---|---:|---:|---|
| process start, DSN parse, pool construct, `capture` ring alloc | 1.5 | 1.5 | fresh process per rep (§7) |
| prefill barrier, 16 simultaneous backends | 0.7 | 0.7 | §7.3 |
| warm-up phase 2 (read-only, 6 s) | 6.0 | 6.0 | §10.3 |
| warm-up phase 3 (write prime, mutating suites only) | +1.5 | +1.5 | 8 executions/conn, generic-plan settling |
| **measurement window `W`** | **10 – 25** | **10 – 25** | derived by `WindowFor`, per-suite |
| RTT probe 500×2 + `pg_stat_*` pre/post snapshot | 0.6 | 1.0 | Z0, §14.4 |
| zstd encode, sample write, journal append | 0.4 | 0.4 | |
| per-cell reset — read suites (`CHECKPOINT`, prewarm verify, ENA/`pg_stat` baseline) | 2.0 | 2.0 | R32, §12.5 |
| per-cell reset — mutating suites (`TRUNCATE … RESTART IDENTITY CASCADE`, `VACUUM` scratch, `CHECKPOINT`, fingerprint) | 4.0 | 4.0 | §2.4 |

So a rep costs `W + 11.2` s (Tier L read), `W + 11.6` (Tier C read), `W + 14.7` (Tier L write), `W + 15.1` (Tier C write). GC-matrix cells are `R1` (10 s → 21.2 s) and `R6` (14 s → 25.2 s); **mean 23.2 s per rep.**

Reps per cell are **11**: 10 clean (`RepClean`) plus 1 accounting (`RepAccounting`, every counter armed, latency discarded from every percentile, throughput, A/A and `bench.txt` — §8.1).

**350 cells × 11 reps × 23.2 s = 89,320 s = 24.81 h of matrix cells.**

### 12.3 The A/A block, which is the largest single line item and is non-negotiable

§10.7 requires an A/A floor *at the coordinate the finding lives at*, because percentile noise is strongly n- and rate-dependent and a borrowed floor is simultaneously too tight at low rate and too loose at high. Applied literally to a 3×4×3 configuration cube that would be 4 A/A labels × 2 suites × 36 points × 11 reps × 23.2 s = **20.4 h**, i.e. 82% of the matrix again.

The programme does not skip it and does not run it at every point. It runs it at the **corners and centre of the cube** — 8 corners (`rate ∈ {1×,4×}` × `mem ∈ {host,512MiB}` × `GOGC ∈ {100,off}`) plus the centroid `(2× rate, 1 GiB, GOGC=400)` = 9 points — and the floor at an interior point is taken as **the maximum over the enclosing corners**. That is conservative by construction, it is a stated method rather than a silent skip, and `internal/aa` refuses to supply a floor for any coordinate outside the measured convex hull:

```go
// internal/aa/hull.go
// Floor at an unmeasured configuration point is max over the enclosing measured
// corners — never an interpolation, never a nearest-neighbour, never a borrow
// across suites or tiers.
func (h *Hull) FloorAt(p ConfigPoint) (Floor, error) {
    c := h.EnclosingCorners(p)       // 2^k corners on the axes that are not measured at p
    if len(c) == 0 {
        return Floor{}, fmt.Errorf("no A/A hull encloses %s; refusing to render", p)
    }
    return maxFloor(c), nil
}
```

**4 A/A labels × 2 suites × 9 points × 11 reps × 23.2 s = 18,374 s = 5.10 h.**

**GC matrix total: 24.81 + 5.10 = 29.91 h.**

### 12.4 The whole programme, stated as arithmetic

The reviewers' figure — 8 labels × 2 tiers × 10 reps × ~10 suites × ~15 s = 6.7 h — is the *measured window time only*, for the base matrix only, with one A/A pair at one coordinate and no accounting rep. Adding the per-cell overhead above (which roughly doubles window time), the eleventh rep, and §10.7's A/A rule applied literally gives the following. Per-label-per-rep sums: Tier L cross-tier suites `{Z1,R1,R3,R6,W1,T1}` = 163.2 s; Tier C same = 165.6 s; Tier L-only suites `{R2,R4,R5,A1,W2,N1}` = 153.7 s.

| Run tag | Contents | Tiers up | Cells | Cell time | Overhead | **Wall clock** | **$** |
|---|---|---|---:|---:|---:|---:|---:|
| `db-lt/<d>-run1` | base matrix, 6 cross-tier suites, **tiers interleaved in one session** | L + C | 154 | 11.90 h | 2.42 h | **14.3 h** | $28.2 |
| `db-lt/<d>-run2` | base matrix, 6 Tier-L-only suites | L | 72 | 5.23 h | 1.17 h | **6.4 h** | $7.6 |
| `db-lt/<d>-run3a` | pool axis `{lib-default, 8, 64}` × `{R1,R6}` + its A/A | L + C | 108 | 5.70 h | 2.40 h | **8.1 h** | $16.0 |
| `db-lt/<d>-run3b` | `stmt_mode ∈ {exec, cache_describe}` + GORM `PrepareStmt` + A/A | L + C | 104 | 5.15 h | 2.40 h | **7.6 h** | $15.0 |
| `db-lt/<d>-run3c` | `plan_cache_mode`, `txn ∈ {explicit, library_default}`, Poisson arrivals + A/A | L + C | 96 | 5.63 h | 2.40 h | **8.0 h** | $15.8 |
| `db-lt/<d>-run4a/b/c` | the §9 GC × rate × memory matrix, split three ways | L | 422 | 29.91 h | 3.60 h | **33.5 h** | $40.0 |
| `db-lt/<d>-run5` | secondary suites, `tierl-notls`, `tierl-noseccomp`, `plantime` calibration, instrumented pass | L + C | 46 | 2.08 h | 2.40 h | **4.5 h** | $8.9 |
| | | | **1,002** | **65.6 h** | **16.8 h** | **82.4 h** | **≈ $134** |

Rates used: compute $1.7704/h dual-tier (`r7i.4xlarge` $1.0584 + `db.m7i.2xlarge` $0.712); all-in $1.9699/h dual-tier and $1.1949/h Tier-L-only once EBS and the public IPv4 are added (§15.7). **At $1.97/h, 82 hours is $134. Cost is not the binding constraint; unattended wall clock and operator attention are.** The post ships from `run1` + `run2` — 20.7 h, $35.80 — and every later run is additive, separately tagged, and publishable on its own.

Two decisions fall out of this table and are recorded here:

1. **Run 1 keeps both tiers up and interleaves them inside the permuted cell order.** RDS sits idle during Tier L cells, which costs 12.5 extra RDS-hours ≈ $8.90. In exchange, every cross-tier delta becomes a *within-session, rep-group-paired* comparison instead of a cross-session one, which removes the single largest statistical weakness in the repo's headline claim. `$8.90` to convert the central finding from "two sessions plus a bracket" to "one session, paired" is the best value in the budget. The cross-session bracket still runs at session open and close, because `run2`…`run5` are separate sessions and the cross-run floor is needed to say anything that spans them.
2. **The GC matrix is not a shell loop over `make bench`.** `BENCHMARK-STANDARD` §3 suggests a shell loop, and a shell loop is wrong here: each invocation would be one `(GOGC, mem)` point, so the GC axis would be perfectly confounded with wall-clock position and any thermal or neighbour drift over ten hours would read as a GC effect. Instead `make bench AXIS=infra/params/axes/gc-matrix.json` hands the orchestrator the full axis-point list, and the orchestrator permutes cells across *all* axes including GC and memory, forking `systemd-run --scope -p MemoryMax=… env GOMEMLIMIT=… GOGC=… ./bin/dblt-bench` per cell. The shell loop survives as a documented convenience for exploration and is labelled as unpublishable.

### 12.5 Cell ordering — permuted, recorded, and position-corrected

```go
// internal/orchestrate/order.go
//
// Rep is the OUTER loop. Within each rep the full cell list for the session
// (label × suite × tier × axis-point) is permuted by a seeded shuffle.
//
//   ordering_seed = fnv64a(run_id) ^ uint64(rep)
//   perm          = rand.New(rand.NewPCG(orderingSeed, 0)).Perm(len(cells))
//
// Position 0 of every rep is a DISCARDED settle cell (pgx-raw / R1 / base
// config) whose result file is written with valid:false, settle:true. It
// absorbs template-clone recovery and cold client caches so that
// aa.position_effect_pct measures residual drift rather than warm-up.
//
// The A/A probes are pinned to positions 1 and n-1 of every rep, so the floor
// brackets the rep rather than sampling one end of it.
func Plan(cells []Cell, rep int, runID string) []Scheduled
```

Every sample file carries `order_index`, `order_seed`, `rep_group_id`, and `variant_position_in_rep`. `internal/aa` fits `metric ~ label + position` over the whole session and publishes `position_adjusted_delta_pct` beside every raw delta; where the two disagree by more than the floor, `internal/report/subtractions.go` prints the disagreement **in the same sentence as the number**, never as a footnote.

Randomisation converts a systematic bias into variance; it does not remove it. The position fit is what states how much variance it converted.

### 12.6 Journal, resume, and equal *n*

Every completed cell appends one line to `results/<run-id>/journal.ndjson`:

```json
{"ts":"2026-08-14T11:42:09.113Z","run_id":"2026-08-14T09-12-33Z-r7i4xl-run1",
 "tier":"L","label":"gorm-builder","suite":"R6","rep":3,"rep_kind":"clean",
 "axis":{"pool":16,"gogc":"100","gomemlimit_bytes":0,"cgroup_max_bytes":0,
         "stmt_mode":"cache_statement","plan_cache_mode":"auto","txn":"explicit",
         "arrival":"uniform-deterministic","rate_per_sec":800},
 "order_index":37,"order_seed":13205841002,"status":"ok",
 "file":"samples/gorm-builder__R6__r03.lat.zst","sha256":"…",
 "pg_postmaster_start_time":"2026-08-14T09:31:02.114Z",
 "ena_allowance_delta":0,"oom_kill":0,"temp_files_delta":0,
 "checkpoint_in_window":false,"plan_mixed":false,"cache_miss":false,
 "network_drift":false,"clock_step":false,"pool_churn":false,
 "elapsed_sec":25.4,"deadline_remaining_min":611}
```

- **Resume.** `make bench` reads the journal and skips any `(label, suite, tier, axis-point, rep)` already `status:"ok"` unless `FORCE=1`. Nothing reseeds; the template database and `/mnt/pgbase` survive a crashed orchestrator.
- **Retry, so *n* is equal per label.** A cell whose post-cell gates fire is written with `status:"invalid"` and the named reason. The orchestrator queues it for retry at the *end of the current rep's permutation*, with a fresh `order_index` and `retry_of` / `retry_attempt` recorded; two attempts maximum.
- **The equal-*n* rule, and it is a hard one.** `internal/report/load.go` requires `len(validReps) == REPS` for **every** label at a coordinate before it will render *any* delta at that coordinate. If a label is short after retries, the coordinate is dropped **for every label**, never for the short one, and listed in `reports/excluded.md` with the reason and the per-label valid counts. Unequal *n* across the arms of a paired bootstrap silently narrows the interval on whichever arm survived, which is a defect that produces confident wrong findings.

```go
// internal/report/load.go
func (m *Model) gateEqualN(coord Coord) error {
    counts := m.validRepCounts(coord)          // label -> n
    for lbl, n := range counts {
        if n != m.RepsTotal {
            return &Excluded{Coord: coord, Reason: "unequal n after retries",
                Detail: counts, Culprit: lbl}   // drops the coordinate for ALL labels
        }
    }
    return nil
}
```

### 12.7 The two hero charts for the DB case

**Hero A — `gc-knee`. "A lower-allocating client buys headroom, not speed."**
Line + point. x = offered rate (log₁₀, 3 points per suite); y = p99 latency in µs (log₁₀). One line per label. Column-facet = memory ceiling (host, 2 GiB, 1 GiB, 512 MiB); row-facet = suite (`R1`, `R6`). Fixed to `GOGC=off` + `GOMEMLIMIT`. The A/A floor at each rate is a shaded band; any line inside the band is drawn dashed in muted ink. Points where `kept_up=false` are open circles in the critical status colour and the segment beyond them is `strokeDash: [4,3]`. Cells where the GC limiter fired carry a 45° hatch mark and are annotated by name.
*Alt text:* "p99 latency against offered request rate for five Go Postgres clients, at four memory ceilings, with the Go garbage collector's pacer disabled and bounded only by GOMEMLIMIT. At the host ceiling every client is flat across the rate range. As the ceiling drops to 512 MiB the flat portion of each line stays where it was and the upward bend arrives earlier: GORM bends at 6,000 requests per second, raw pgx is still flat at 12,000."
*The finding is the knee position, and §9's interpretation discipline is printed in the generated caption:* at a fixed ceiling a lower-allocating client buys headroom rather than raw speed, so the expected result is that **the knee moves right, not that the flat part moves down**. If the flat part moves by more than the A/A floor, `internal/report/chart.go` emits an automatic warning paragraph naming measurement error as the first hypothesis.

**Hero B — `gc-cpu-fraction`. "Where the allocations actually go."**
Line. x = offered rate (log₁₀); y = `/cpu/classes/gc/total:cpu-seconds` ÷ `/cpu/classes/total:cpu-seconds` as a percentage, **linear from zero**. Column-facet = GC config (`GOGC=100`, `GOGC=off+GOMEMLIMIT`, `GOGC=400`), memory fixed at 512 MiB; one line per label, capped at ≤4 lines per facet (`bun` folds into a fifth facet rather than a fifth colour). Direct end-of-line labels on all series.
*Alt text:* "Fraction of client CPU spent in garbage collection against offered request rate, at a 512 MiB memory ceiling, under three garbage-collector configurations. Every line sits below four per cent across the whole range. With GOGC=100 the reflective clients rise from one to three per cent; with the pacer disabled and bounded by GOMEMLIMIT they rise from one to five; raw pgx stays under two per cent everywhere."
*The finding may well be a flat line, and a flat line is publishable:* "the GC is not where your ORM overhead goes" is a result, it is the counterweight to the correction the post owes on allocations, and `BENCHMARK-STANDARD` §15 requires a refuted expectation where one exists.

---

## 13. Instrumented pass and profiling artifacts

### 13.1 What `make profile` does that `make bench` does not

`make profile` runs `./bin/dblt-bench --profile`, a different code path, at `REPS=3`, on the base rate only, over 8 labels × 3 suites (`R1`, `R3`, `R6`) × 2 tiers. It writes to `profiles/<run-id>/` and **nowhere else**: the flag `-out /dev/null` is passed, so the instrumented pass structurally cannot write a sample file. It also drops a zero-byte marker `profiles/<run-id>/PROFILE_ONLY`, and `cmd/report-generator` exits 3 if asked to read a latency number from a directory containing it. "Headline numbers come only from the clean pass" is therefore a property of the file system, not a discipline anyone has to remember.

| Setting | Value | Why this value |
|---|---|---|
| `runtime.SetMutexProfileFraction` | **5** | `puddle`'s semaphore and `database/sql`'s `db.mu` are hot enough that fraction 1 costs ~5% throughput; 5 keeps it near 1% and still resolves the pool. Reset to 0 before exit. |
| `runtime.SetBlockProfileRate` | **10000** ns | One sample per 10 µs of blocking. Pool waits are 100 µs–1 ms so every real block is captured; sub-microsecond channel noise is not. This is the **only** place a `pool_waits` *distribution* exists (§7.6 — neither `sql.DBStats` nor `pgxpool.Stat` exposes one). |
| `GODEBUG=gctrace=1` | on | One line per GC, free, no code. |
| `pprof.StartCPUProfile` | whole window | |
| `runtime/trace` | **7 s starting at `t0 + 3 s`** | Bounded file; starts after the pacer settles. `trace_window_sec` and `trace_start_offset_sec` recorded. |
| `net/http/pprof` | `127.0.0.1:6060` | **Loopback only.** `0.0.0.0:6060` on EC2 is a live goroutine dump on the public internet. |
| `cmd/dblt-pprofpull` | sidecar, 10 s cadence | Continuous profiling, no vendor, no agent. |
| `pgx.QueryTracer` + `countingConn` byte counter | **armed** | Off in every clean rep (see §13.2). |
| server session | `SET log_min_duration_statement = 0` | Per session, never a parameter-group change, so both passes run against the same server. |

`GOGC`, `GOMEMLIMIT`, `CGROUP_MAX`, pool spec, rate, seed, `stmt_mode` and `plan_cache_mode` are copied verbatim from the corresponding clean cell so the pair is comparable.

### 13.2 Why statement counting lives here and not in the clean pass

The instruments are **per-variant asymmetric**, and they are asymmetric in the direction of the pre-announced hypothesis, which is the worst possible direction:

- A `pgx.QueryTracer` costs two callbacks *per statement*. `gorm-builder` issues 4 statements on `R6`; `pgx-raw` issues 1. The tracer therefore taxes GORM 4× on the suite that carries the post.
- A `database/sql` `driver.Rows` wrapper interposes on `Next()` **once per row**, so it taxes the 20-row and 100-row suites and not the point reads.
- A `net.Conn` wrapper interposes on every syscall.
- A GORM callback is heavier than either.

Hence the split, which is precise about what moves and what cannot:

| Instrument | Clean reps | Accounting rep (1/cell) | Instrumented pass |
|---|---|---|---|
| `DialCounter` (2 atomics per connection *lifetime*) | **yes** | yes | yes |
| `pgx.QueryTracer` (statements, normalised SQL, per-op attribution) | no | yes | yes |
| `countingConn` (round trips, bytes sent/received) | no | yes | yes |
| GORM callback hooks | no | no | yes |
| `pg_stat_statements` **extension loaded** | yes (cannot be toggled) | yes | yes |
| `pg_stat_statements` **read inside the window** | no | no | yes |

Two things this makes explicit that a looser design would blur:

1. **`pg_stat_statements` cannot move to the instrumented pass.** It is in `shared_preload_libraries` and toggling it requires a restart, which would mean the clean and instrumented passes ran against different servers. It is loaded in both passes and **its cost is measured rather than hidden**: `reports/instrument-cost.txt` publishes, from a Tier L A/B on `R1` and `R6`, the per-statement `pg_stat_statements` overhead and the client tracer overhead as two separate numbers. The post carries the sentence.
2. **The published `statements_per_op` needs no client tracer at all.** It comes from the server-side shape query (§8.3) keyed on the normalised shape, run by `dblt-observer` in a separate process on a separate connection. The client tracer exists only to *cross-check* it in the accounting rep, at `|client − server| / server ≤ 0.5%` after `utility_statements_per_op` is accounted separately. A failure writes `opcount_crosscheck: "FAIL: tracer=190231 pgss=190235 delta=4"` and marks the suite `trusted:false`; `make report` refuses to publish a statements/op from an untrusted suite. The gate and the finding are different mechanisms and neither can silently substitute for the other.

`profiles/<run-id>/perturbation.json` closes the loop: per `(label, suite, tier)` it records `p50_clean_ns`, `p50_profiled_ns`, `p99_clean_ns`, `p99_profiled_ns`, `throughput_clean`, `throughput_profiled`, and percent deltas — and `counter_overhead_pct`, the accounting rep's p50 against the clean reps'. "How much did your own instrumentation cost you?" is answered with a number before anyone asks.

### 13.3 Every artifact filename

```
profiles/<run-id>/
  env.json                                       # §5 schema, profiling_enabled: true
  PROFILE_ONLY                                   # 0 bytes; report-generator refuses latency here
  perturbation.json
  cpu-<label>__<suite>__<tier>.pprof
  heap-<label>__<suite>__<tier>.pprof            # inuse_space/inuse_objects, after runtime.GC()
  allocs-<label>__<suite>__<tier>.pprof          # alloc_space/alloc_objects; cross-checks internal/alloc
  mutex-<label>__<suite>__<tier>.pprof
  block-<label>__<suite>__<tier>.pprof           # the ONLY source of a pool-wait distribution
  goroutine-<label>__<suite>__<tier>.txt         # debug=2 full stacks, captured mid-window
  threadcreate-<label>__<suite>__<tier>.pprof
  trace-<label>__<suite>__<tier>.out             # exactly 7 s
  gctrace-<label>__<suite>__<tier>.log           # raw GODEBUG output
  gctrace-<label>__<suite>__<tier>.csv           # cycle, wall_ms, cpu_ms, pause_us, heap_before/after/goal
  pgstatstatements-<tier>.csv                    # full dump at pass end
  pgprepared-<label>__<suite>__<tier>.json       # generic_plans/custom_plans per pooled connection
  wireformat-<label>__<suite>__<tier>.json       # negotiated result format code per column (§2.7)
  pprofpull/<label>__<suite>__<tier>/cpu-<unix>.pprof
  pprofpull/<label>__<suite>__<tier>/heap-<unix>.pprof
  pprofpull/<label>__<suite>__<tier>/mutex-<unix>.pprof
  pprofpull/<label>__<suite>__<tier>/block-<unix>.pprof
docs/images/
  flame-<label>__<suite>__<tier>.png             # go tool pprof -png
  trace-<label>__<suite>__<tier>.png             # go tool trace screenshot
  pair-preload-vs-lateral.png                    # the before/after flamegraph pair, README-level
  pair-pool-default-vs-pinned.png                # the second pair; the thesis in two images
```

`trace-*.out` is committed for **`pgx-raw` and `gorm-builder` only** (traces are megabytes, pprof files are tens of kilobytes); the rest are regenerable with `make profile` and that is stated in `docs/RETENTION.md`. Everything else in the tree is committed for published runs.

### 13.4 Speedscope links, pinned to tags

`make images` emits, into `reports/profiling.md`, one line per profile:

```
https://www.speedscope.app/#profileURL=https://raw.githubusercontent.com/<user>/db-lt/db-lt%2F2026-08-14-run1/profiles/2026-08-14T09-12-33Z-r7i4xl-run1/cpu-gorm-builder__R6__L.pprof
```

The **tag** is in the URL, URL-escaped (`/` → `%2F`), never a branch — a branch link breaks the day `main` moves. The weekly `links.yml` workflow (§19.3) fetches every such URL and asserts HTTP 200 with an `access-control-allow-origin` header, because speedscope depends on the raw host's CORS policy and that policy is not ours. A failure opens an issue; it never turns a push red.

---

## 14. Results schema

### 14.1 Run directory layout — `schema_version: 2`

```
results/<run-id>/
  env.L.json                                   # §5 fingerprint + DB/tier fields, tier="L"
  env.C.json                                   # ditto, tier="C"
  manifest.json                                # cell list, axis points, ordering seed, per-rep status
  journal.ndjson                               # §12.6, append-only, includes invalid cells
  attest.json                                  # §17.4 named booleans; make bench refuses without it
  preflight.json                               # environmental gate output
  seed-manifest.json  seed-fingerprint.json  seed_timings.json
  pg_settings_diff.txt                         # the cross-tier proof (§15.6)
  probe/rtt.L.json  probe/rtt.C.json           # §14.4
  probe/rtt-continuous.csv                     # 10 Hz, whole session, monotonic-stamped
  probe/clock.json                             # DB clock offset fits, session open and close
  probe/instrument.json                        # nop: pacer error, harness alloc floor (§10.5)
  probe/plantime.json                          # out-of-band server planning time (§15.5)
  samples/<label>__<suite>__r<NN>.meta.json    # everything except the arrays
  samples/<label>__<suite>__r<NN>.lat.zst      # uint32 ns, byte-plane shuffled, zstd-19
  samples/<label>__<suite>__r<NN>.json.gz      # audit subset only: the ~40 headline cells
  dbstats/<label>__<suite>__r<NN>.json         # pg_stat_* diffs, from dblt-observer
  timeseries/<label>__<suite>__r<NN>.csv       # runtime/metrics + pool stats @250 ms
  db_waits/<label>__<suite>__r<NN>.csv         # pg_stat_activity wait sampling @100 ms
  histograms/<label>__<suite>__r<NN>.json      # raw /gc/pauses and /sched/latencies buckets
  plancache/<label>__<suite>__r<NN>.json       # generic_plans/custom_plans deltas per conn
  cloud/cloudwatch.json  cloud/pi_db_load.json  cloud/rds_os_metrics.jsonl   # Tier C only
  bench.txt                                    # benchstat input, one line per rep
  summary.json                                 # convenience only; the generator NEVER reads it
```

`summary.json` being unread by the generator is deliberate — one definition of every statistic, computed in one place (§14.18 of the standard). It exists for `jq` users.

Encoding decision, and it is **not** downsampling: arrays are stored as `uint32` nanoseconds (clamped at 4.29 s with an `overflow_count` field that must be zero for a publishable run), transposed into four byte planes so the high-order plane is near-constant, then zstd-19 — ≈0.85 B/sample against ≈8 B for plain JSON. Every cell that backs a number printed in `reports/report.md` is *additionally* committed as plain `samples/*.json.gz` in the §10 schema, so a reader with nothing but `gzip` and `jq` can check the headline. `cmd/dblt-samples --json <file.lat.zst>` converts any cell on demand and a CI round-trip test asserts byte-identity against the committed `.json.gz` for every audit cell.

### 14.2 The sample file, in full

`samples/gorm-builder__R6__r03.meta.json`, Tier C, run 1:

```json
{
  "schema_version": 2,
  "run_id": "2026-08-14T09-12-33Z-r7i4xl-run1",
  "git_commit": "b31f0aecb4f2b9d3c8a10e77d4b2f5619a0c3d8e",
  "git_tag": "db-lt/2026-08-14-run1",
  "git_dirty": false,
  "generated_by": "bin/dblt-bench -label gorm-builder -suite R6 -tier C -rep 3",
  "dataset_id": "9f2c1b7ad304",

  "tier": "C",
  "label": "gorm-builder",
  "variant": "gorm-builder",
  "aa_alias_of": null,
  "settle": false,
  "suite": "R6",
  "suite_name": "nested_one_to_many",
  "suite_mutates": false,
  "rung": "main",
  "rep": 3,
  "rep_kind": "clean",
  "reps_total": 10,
  "rep_group_id": "r03",
  "order_index": 37,
  "order_seed": 13205841002,
  "variant_position_in_rep": 5,
  "retry_of": null,
  "retry_attempt": 0,
  "valid": true,
  "trusted": true,

  "axis": {
    "pool_size": 16, "gogc": "100", "gomemlimit_bytes": 4294967296,
    "cgroup_memory_max_bytes": 6442450944, "stmt_mode": "cache_statement",
    "plan_cache_mode": "auto", "txn": "explicit",
    "arrival": "uniform-deterministic", "key_distribution": "uniform"
  },

  "db_engine": "postgres",
  "db_version": "17.10",
  "db_version_num": 170010,
  "db_instance_class": "db.m7i.2xlarge",
  "db_cpu_model": "Intel Xeon (Sapphire Rapids)",
  "db_vcpus": 8, "db_physical_cores": 4, "db_memory_bytes": 34359738368,
  "db_storage": { "type": "gp3", "allocated_gib": 400,
                  "provisioned_iops": 12000, "provisioned_throughput_mibps": 500 },
  "db_availability_zone": "us-east-1a", "db_availability_zone_id": "use1-az4",
  "db_multi_az": false, "db_parameter_group": "db-lt-pg17-20260814091233",
  "db_tls": true, "db_tls_version": "TLSv1.3", "db_tls_cipher": "TLS_AES_128_GCM_SHA256",
  "db_role": "dblt_bench", "db_role_is_superuser": false,
  "db_application_name": "dblt-pool-gorm-builder",
  "db_postmaster_start_time": "2026-08-14T09:31:02.114Z",
  "db_locale": { "datcollate": "C", "datctype": "C", "datlocprovider": "c",
                 "daticulocale": null, "icu_version": null, "collversions_sha256": "3c81…" },
  "db_shared_buffers_bytes": 4294967296,
  "db_settings_sha256": "7ae0…",

  "client_instance_type": "r7i.4xlarge",
  "client_availability_zone": "us-east-1a",
  "client_ami_id": "ami-0b4f379d1f2c9e1a7",
  "client_cpu_model": "Intel(R) Xeon(R) Platinum 8488C",
  "client_cpuset": "0-3", "server_cpuset": "4-7,12-15", "housekeeping_cpuset": "8-11",
  "client_smt_siblings_idle": true, "numa_nodes": 1, "thp": "never",
  "mtu": 9001, "clocksource": "tsc",
  "clock_overhead_ns": 22, "clock_resolution_ns": 21,

  "network_rtt_probe": "pg_empty_query",
  "network_rtt_n_per_side": 500,
  "network_rtt_min_us": 388.4,
  "network_rtt_p50_us": 412.7,
  "network_rtt_p90_us": 468.1,
  "network_rtt_p99_us": null,
  "network_rtt_p99_us_scope": "session",
  "network_rtt_p99_us_session": 631.2,
  "network_rtt_p50_us_post": 414.1,
  "network_rtt_extended_delta_us": 6.8,
  "network_rtt_icmp_p50_us": 301.0,
  "network_rtt_tcp_connect_p50_us": 402.2,
  "ena": { "bw_in_allowance_exceeded_delta": 0, "bw_out_allowance_exceeded_delta": 0,
           "pps_allowance_exceeded_delta": 0, "conntrack_allowance_exceeded_delta": 0,
           "linklocal_allowance_exceeded_delta": 0 },

  "offered_rate_per_sec": 800,
  "rate_selection_basis": "0.40 x min_over_variants(closed_loop_capacity), capped at 0.60 x R_max",
  "achieved_rate_per_sec": 799.7,
  "load_workers": 64,
  "pool": {
    "impl": "database/sql", "max_conns": 16, "min_conns": 16, "max_idle_conns": 16,
    "max_conn_lifetime_sec": 86400, "max_conn_idle_time_sec": 86400,
    "max_conn_lifetime_jitter_sec": 0, "health_check_period_sec": 60,
    "exec_mode": "cache_statement", "statement_cache_capacity": 512,
    "description_cache_capacity": 512, "gorm_prepare_stmt": false,
    "spec_sha256": "9f2c1b8d44e0c2a1"
  },
  "warmup": {
    "read_only_phase_sec": 6.0, "write_prime_ops": 0, "restored_before_window": true,
    "required_conns": 16, "distinct_backend_pids": 16, "barrier_ok": true,
    "conns_closed_after_barrier": 0, "prepared_statements_per_conn": 9,
    "backend_pids": [12841, 12842, "… 16 values …"]
  },

  "seed": 42, "worker_seeds": "rand.NewPCG(seed, workerID)",
  "count_attempted": 11200, "count_completed": 11188, "count_errors": 12,
  "errors_by_class": { "no_rows": 12, "timeout": 0, "conn": 0,
                       "constraint": 0, "stale_stmt": 0, "other": 0 },
  "rows_returned_total": 55940,
  "sink_fold": { "sum": 14022038114459122301, "xor": 8811492003114226117, "count": 11188 },

  "kept_up": true,
  "kept_up_failure_reason": null,
  "queue_delay_p99_ns": 210044,
  "max_queue_delay_ns": 1840221,
  "backlog_slope_ns_per_sec": 412.0,
  "stall_events": 0,
  "op_timeout_ms": 2000,
  "truncated": false,

  "window_sec": 14.0,
  "duration_sec": 14.0031,
  "clock": { "anchor_start_wall_unix_nanos": 1786000353120441000,
             "anchor_start_mono_nanos": 8123441000,
             "anchor_end_wall_unix_nanos": 1786000367123551000,
             "anchor_end_mono_nanos": 22126551000,
             "db_clock_offset_ns": -1842113,
             "db_clock_offset_uncertainty_ns": 194200 },

  "arrays": {
    "latency_ns":     "samples/gorm-builder__R6__r03.lat.zst#plane=latency",
    "service_ns":     "samples/gorm-builder__R6__r03.lat.zst#plane=service",
    "queue_delay_ns": "samples/gorm-builder__R6__r03.lat.zst#plane=queue",
    "error_latency_ns": [402111, "… 12 values …"],
    "overflow_count": 0,
    "order": "completion order, not sorted"
  },

  "latency": {
    "method": "hyndman-fan-type-7",
    "mean_ns": 468337, "stddev_ns": 61220,
    "p50_ns": 459881, "p90_ns": 521220, "p99_ns": 712004, "p999_ns": null,
    "p999_suppressed_reason": "count x (1-q) = 11.2 < 100",
    "min_ns": 431442, "max_ns": 8412009
  },
  "throughput_ops_per_sec": 798.9,
  "throughput_definition": "count_completed / (t_last_completion - t_first_intended)",
  "achieved_rate_definition": "(completed + errors) / window_sec",

  "allocs_per_op": 214,
  "bytes_per_op": 18344,
  "alloc_source": "runtime/metrics /gc/heap/allocs:objects and /gc/heap/allocs:bytes, differenced across the window",
  "client_cpu_user_sec": 1.884, "client_cpu_sys_sec": 0.612,

  "statements_per_op": 4.0,
  "statements_per_op_server": 4.0002,
  "utility_statements_per_op": 0.0,
  "opcount_crosscheck": "OK",
  "round_trips_per_op": 4.0,
  "round_trip_definition": "net.Conn Read following >=1 Write since the previous Read",
  "bytes_sent_per_op": 612, "bytes_received_per_op": 1904,
  "statement_shapes": { "a91c4f20e8d1": 1, "0c72ab13ff40": 1,
                        "5e18d9c3a221": 1, "b7042e6c19aa": 1 },
  "distinct_shapes": 4,
  "counter_source": "accounting rep r00; clean reps carry no tracer",

  "pool_waits": {
    "count": 4102, "total_ns": 88214003, "mean_ns": 21505,
    "empty_acquire_count": 4102, "canceled_acquire_count": 0,
    "new_conns_count": 0, "closed_max_idle": 0, "closed_max_lifetime": 0,
    "pool_wait_source": "driver counters; totals only, no distribution available"
  },
  "dials": 16, "closes": 0, "pool_churn": false,

  "gc": { "cpu_fraction": 0.021, "cycles": 37,
          "pause_p50_ns": 48000, "pause_p99_ns": 214000, "pause_max_ns": 412000,
          "heap_goal_bytes": 1073741824, "live_bytes_p99": 214003712,
          "limiter_last_enabled_cycle": 0, "gc_limiter_fired": false },
  "sched_latency_p50_ns": 1204, "sched_latency_p99_ns": 21004,
  "mutex_wait_total_ns": 91002114, "goroutines_max": 76, "cgo_calls": 0,
  "hist_source": "runtime/metrics buckets; never plotted on the same axis as sample percentiles",

  "db": {
    "exec_time_ms_per_op": 0.211, "plan_time_ms_per_op_source": "probe/plantime.json",
    "rows_per_op": 5.0,
    "shared_blks_hit_per_op": 24.0, "shared_blks_read_per_op": 0.0,
    "wal_bytes_per_op": 0, "temp_bytes_per_op": 0, "temp_files_delta": 0,
    "xact_commit": 11188, "xact_rollback": 0,
    "autovacuum_during_window": false,
    "checkpointer_source": "pg_stat_checkpointer", "stats_column_set": "pg17",
    "pgss_dealloc_delta": 0, "pgss_stats_reset_moved": false,
    "generic_plans_delta": 44752, "custom_plans_delta": 0,
    "slru_multixact_member_delta": 0,
    "top_wait_events": { "Client:ClientRead": {"share": 0.61, "wilson_lo": 0.54, "wilson_hi": 0.68},
                         "CPU":               {"share": 0.33, "wilson_lo": 0.27, "wilson_hi": 0.40},
                         "IO:DataFileRead":   {"share": 0.06, "wilson_lo": 0.03, "wilson_hi": 0.11} },
    "wait_denominator": "active + idle-in-transaction backend-observations only"
  },

  "taints": { "checkpoint_in_window": false, "pool_churn": false, "plan_mixed": false,
              "cache_miss": false, "network_drift": false, "ena_throttled": false,
              "clock_step": false, "client_saturated": false, "keyspace_miss": false,
              "fsync_skew": false, "fpw_skew": false },

  "gomaxprocs": 4, "go_version": "go1.26.2", "goos": "linux", "goarch": "amd64",
  "library_versions": { "gorm.io/gorm": "v1.31.1", "gorm.io/driver/postgres": "v1.6.0",
                        "github.com/jackc/pgx/v5": "v5.9.2", "github.com/uptrace/bun": "v1.2.14" },
  "profiling_enabled": false,
  "instrumented": false,
  "timeseries_wrapped": false
}
```

`internal/results.Validate()` rejects the file on: any negative `pg_stat_*` diff component; `timeseries_wrapped: true`; `allocs_per_op >= bytes_per_op`; `allocs_per_op > 10000`; `allocs_per_op` outside [5, 5000]; `bytes_per_op` outside [200, 500000]; `len(latency_ns) != count_completed`; a missing `sink_fold`; a `p999_ns` that is non-null when `count × 0.001 < 100`. The magnitude assertions are the five-line defence against the transposition that inverted every allocation claim in the reference harness, and they run in CI over the *committed dataset*, so a transposition in a published run fails the build.

### 14.3 The `env.json` extension

`env.L.json` / `env.C.json` carry the full `BENCHMARK-STANDARD` §5 field set plus:

```json
{
  "schema_version": 2,
  "tier": "C",
  "deviations": [
    {"id": "smt-enabled", "rule": "BENCHMARK-STANDARD §5.2 disable hyperthreading",
     "what": "SMT left enabled on the host; client cpuset is one thread of each of 4 physical cores with siblings idle; server cpuset is both threads of 4 physical cores to match db.m7i.2xlarge exactly",
     "why": "matching the RDS core:thread ratio removes a larger confound than SMT-off removes variance; the client is effectively SMT-free"},
    {"id": "pg-1710", "rule": "BUILD-PLAN §0 pins 17.5",
     "what": "17.10", "why": "latest minor orderable on RDS on 2026-08-09"},
    {"id": "unlogged-scratch", "rule": "realistic write path",
     "what": "bench_orders/bench_order_items are UNLOGGED",
     "why": "with synchronous_commit=on every write op is one WAL fsync, identical for all seven, forcing every write subtraction below the A/A floor by construction"}
  ],
  "database": {
    "server_version": "17.10", "server_version_num": 170010,
    "settings": { "…all 47 pinned GUCs, read from a live pg_settings query, never from Terraform…" },
    "settings_source": "live pg_settings",
    "pending_restart_count": 0,
    "extensions": {"pg_stat_statements": "1.11", "pg_prewarm": "1.2", "pg_trgm": "1.6"},
    "locale": {"datcollate": "C", "datctype": "C", "datlocprovider": "c",
               "daticulocale": null, "icu_version": null,
               "collversions": {"default": "", "C": ""}},
    "template_oid": 16482, "dataset_id": "9f2c1b7ad304",
    "seed_fingerprint_sha256": "5b0c…",
    "instance_class": "db.m7i.2xlarge", "parameter_group": "db-lt-pg17-20260814091233",
    "storage": {"type": "gp3", "allocated_gib": 400, "iops": 12000, "throughput_mibps": 500},
    "az": "us-east-1a", "az_id": "use1-az4",
    "tls": {"enabled": true, "version": "TLSv1.3", "cipher": "TLS_AES_128_GCM_SHA256",
            "sslmode": "verify-full", "ca": "rds-ca-rsa2048-g1"},
    "auth_method": "role-password-tmpfs",
    "master_secret_arn": "arn:aws:secretsmanager:us-east-1:…:secret:rds!db-…"
  },
  "tierl_container": {
    "image": "postgres@sha256:<platform digest, linux/amd64>",
    "index_digest": "sha256:<multi-arch index digest>",
    "cpuset": "4-7,12-15", "mem_limit_bytes": 34359738368,
    "network_mode": "host", "seccomp": "docker-default",
    "started_at": "2026-08-14T09:31:00.882Z"
  },
  "instance": { "instance_type": "r7i.4xlarge", "ami_id": "ami-0b4f379d1f2c9e1a7",
                "cpu_options": {"core_count": 8, "threads_per_core": 2},
                "az": "us-east-1a", "az_id": "use1-az4",
                "kernel": "6.1.…", "clocksource": "tsc", "thp": "never",
                "mtu": 9001, "tcp_slow_start_after_idle": 0,
                "client_cpuset": "0-3", "server_cpuset": "4-7,12-15",
                "housekeeping_cpuset": "8-11", "gomaxprocs": 4 },
  "terraform": { "outputs_file": "infra/runs/<run-id>.outputs.json",
                 "tfvars_file": "infra/runs/<run-id>.tfvars",
                 "module_sha256": "…", "provider_versions": {"aws": "6.7.0"} },
  "budget": { "planned_cells": 154, "planned_minutes": 858,
              "shutdown_deadline_minutes": 1203, "extensions_granted": 0 },
  "wall_clock_start": "…", "wall_clock_end": "…",
  "estimated_cost_usd": 28.17, "cost_source": "infra/pricing/us-east-1.json x measured wall clock"
}
```

`cmd/report-generator` refuses to emit **any** cross-tier chart unless `instance_type`, `ami_id`, `cpu_options`, `client_cpuset`, `gomaxprocs`, `go_version`, `dataset_id`, `seed_fingerprint_sha256`, `db_version_num`, `database.locale`, and `db_shared_buffers_bytes` are identical in both env files, and it names the mismatched field on failure.

### 14.4 The network RTT probe

Tier C's noise floor for every finding is the client→DB round trip, so it is measured and published, never assumed.

| Method | What it is | n |
|---|---|---|
| `icmp` | ICMP echo to the resolved RDS endpoint IP | 1,000, session-level only |
| `tcp_connect` | raw `net.DialTimeout` to :5432, SYN→SYN-ACK | 200, session-level only |
| **`pg_empty_query`** | **canonical.** Simple-protocol execution of `";"` — Postgres parses nothing and replies `EmptyQueryResponse` + `ReadyForQuery`. Exactly one round trip, essentially zero server work | **500 immediately before and 500 immediately after every window**, plus 10 Hz continuously for the whole session |
| `pg_select1_extended` | `SELECT $1::int` over the extended protocol on a server-prepared statement — the benchmark's own protocol | 500 per window |

1. `network_rtt_p50_us` in every result file is the p50 of `pg_empty_query`, on a connection built with the **identical DSN, TLS config and TCP options** as the benchmark pool. ICMP is recorded but never used as the floor: AWS deprioritises it, RDS may not answer, and it traverses neither TLS nor the same socket options.
2. Runs sequentially, concurrency 1, with no other load. Both p50s are stored and **the report uses the larger** as the floor.
3. `pg_select1_extended.p50 − pg_empty_query.p50` is published as `network_rtt_extended_delta_us` — the cost of the extended protocol's extra message exchange, a real and rarely-published number that directly supports the `ladder/v4` binary-params rung.
4. **n = 500 per side cannot support a p99** (reportable ceiling: `count × (1−q) ≥ 100`). So `network_rtt_p99_us` is `null` in every sample file, and the transit-floor p99 comes from the **continuous 10 Hz probe pooled over the session's Tier C phase** (≈500,000 samples), recorded as `network_rtt_p99_us_session` with `network_rtt_p99_us_scope: "session"`. A per-window drift gate covers what the session p99 cannot: `guard.Network` compares the window's probe p50 to the session median and sets `network_drift: true` above 10%.
5. **The floor is enforced, not narrated.** `TransitFloorPct = (rtt_p99_session − rtt_p50_window) / latency_p50`, and the effective floor for a Tier C finding is `max(AAFloorPct, CIHiPct, PositionPct, PacerFloorPct, TransitFloorPct)`. Any Tier C variant-to-variant delta below it renders as `— (below noise: floor = X µs, delta CI = [a,b])` and fails the `HEADLINES.yaml` gate.

### 14.5 Percentiles are not additive — how the subtraction table is actually computed

This is the one place where getting the statistic wrong would produce a table that looks rigorous and is arithmetic nonsense.

**p50 is not additive.** `p50(A) − p50(B)` is not the median of the per-op difference, and a chain of median differences does not telescope to the total's median difference except by coincidence. A residual computed from six median differences is *median non-additivity*, not layer interaction — and publishing it under the label "the layers do not sum to the measured total" is the one number in the document a careful reader would check with a calculator.

**Means are additive, exactly, by linearity of expectation.** So:

```go
// internal/stats/subtract.go
//
// The subtraction table T7a is computed on per-rep ARITHMETIC MEANS of the
// latency array, paired by rep_group_id, bootstrapped with BCa.
//
//   for each rep r:  m_A[r] = mean(latency_ns of A at rep r)   // errors excluded;
//                    m_B[r] = mean(latency_ns of B at rep r)   // error latencies live
//                                                              // in latency_ns_err
//   Delta = BCa(paired m_A - m_B, iters=10000, seed=rand.NewPCG(0x64622d6c74, 42))
//
// Additivity then holds EXACTLY, per rep, before any aggregation:
//   mean(gormb) - mean(pgx) == sum over the chain of adjacent mean differences.
// The reported point is the median across reps of the paired per-rep difference;
// the CI is BCa over those 10 paired values. Pairing is verified by
// stats.Pairable (same rep_group_id, same window, interleaved order), and an
// unpaired fallback renders "(unpaired)" in the CI column.
func MeanSubtraction(a, b *Cell) (Delta, error)
```

Consequences that appear in the generated output, not in a footnote:

- **`reports/report.md` §6 carries two tables.** `T7a-mean` is the additive partition and is the one the waterfall chart is drawn from; its per-rep residual is *identically zero by construction* and the generated caption says so: *"This is a partition, not a hypothesis: on per-rep means the terms sum to the measured total exactly. The additivity assumption is tested in T7b."* `T7a-p50` is printed beside it, labelled **descriptive only**, with a generated caption stating that any nonzero residual in it is median non-additivity and not evidence of layer interaction.
- **The mean is tail-sensitive**, so `T7a-mean` carries a `tail_share` column: the fraction of each per-rep mean contributed by samples above that rep's p99. Where `tail_share > 0.15` for either side, the row is annotated and the reader is pointed at the `latency-shape` chart.
- **T7b, the interaction test, runs on means too** — `predicted(pgx-reflect) = mean(sqlc-pgxpool) + (mean(sqlx-stdlib) − mean(sqlc-stdlib))`, measured minus predicted, paired, BCa. That residual *can* be nonzero and it tests exactly what the decomposition assumes. `decompose.go` emits the automatic demotion paragraph keyed to **this** number, and the waterfall's alert bar is driven by it, never by the identically-zero partition residual.
- Every single-variant *reported* statistic remains the median-across-reps of that rep's percentile (§10.6). Only the subtraction chain moves to means, and `docs/METHODOLOGY.md` states the reason in the same paragraph as the definition.

---

## 15. Infra: Terraform, both tiers, secrets, cost

### 15.1 The hardware, and why

Verified live on 2026-08-09 against profile `personal`, account 475559502807, region `us-east-1`. Quota: 32 On-Demand Standard vCPU, 40 RDS instances.

| Component | Choice | Override of | Reason, one line |
|---|---|---|---|
| Client | **`r7i.4xlarge`** — 16 vCPU / 128 GiB Sapphire Rapids, $1.0584/h, available `us-east-1a` | infra design's `m7g.4xlarge` | Same microarchitecture as the RDS instance; 128 GiB gives the host page cache room for pgdata, `/mnt/pgbase` and per-rep template clones outside the container's 32 GiB ceiling. 16 vCPU is exactly half the 32-vCPU quota, leaving headroom for a second concurrent session. |
| Database | **`db.m7i.2xlarge`** — 8 vCPU / 32 GiB Sapphire Rapids, $0.712/h | infra design's `db.m7g.2xlarge` ($0.674/h) | $0.038/h removes an ISA/microarchitecture confound from the headline Tier L vs Tier C comparison, since the client is also Sapphire Rapids. Cheapest possible purchase of a clean comparison. |
| Engine | **PostgreSQL 17.10** | `BUILD-PLAN` §0's 17.5, infra design's 17.6 | Latest minor orderable on RDS on 2026-08-09; `auto_minor_version_upgrade = false`. Recorded in `env.json.deviations[]`. |
| RDS storage | gp3, **400 GiB, 12,000 IOPS, 500 MiB/s** | — | 400 GiB is the threshold above which gp3 IOPS/throughput may be provisioned above the 3,000/125 baseline; 12,000/500 are then included at no charge. Max is 64,000 / 4,000. |
| Tier L pgdata | gp3, **400 GiB, 12,000 IOPS, 500 MiB/s** | infra design's 200 GiB | Identical storage provisioning on both tiers, so the storage stack differs only in the parts we cannot control. Costs $0.126/h; worth it. |
| EBS pricing | gp3 **$0.08/GB-month** (verified) | — | |

### 15.2 The cross-tier control, in full

**The claim the repo is entitled to make is: the only *controlled* difference between the tiers is the network path.** Here is the machinery that earns it and the exhaustive list of what it does not cover.

**CPU.** `db.m7i.2xlarge` is 8 vCPU on **4 physical Sapphire Rapids cores** with SMT. The Tier L container is given `cpuset: "4-7,12-15"` — both hardware threads of physical cores 4–7 — which is 8 vCPU on 4 physical cores, **exactly** the RDS shape. The cpusets are *derived*, never hardcoded:

```bash
# scripts/derive-cpusets.sh — run by user-data, output consumed by compose + systemd
# Fails loudly if the topology is not 8 cores x 2 threads.
n_cores=$(lscpu -p=CORE | grep -vc '^#' )
[ "$(lscpu -b -p=CORE | grep -vc '^#')" -eq 16 ] || { echo "expected 16 vCPU"; exit 1; }
[ "$(lscpu -p=CORE | grep -v '^#' | sort -u | wc -l)" -eq 8 ] || { echo "expected 8 cores"; exit 1; }
# thread_siblings_list of cpu0 must be "0,8" for the derivation below to hold
grep -qx '0,8' /sys/devices/system/cpu/cpu0/topology/thread_siblings_list || { echo "unexpected sibling map"; exit 1; }
echo "CLIENT_CPUS=0-3"          >  /opt/db-lt/cpusets.env   # one thread of cores 0-3
echo "PG_CPUS=4-7,12-15"        >> /opt/db-lt/cpusets.env   # both threads of cores 4-7
echo "HOUSEKEEPING_CPUS=8-11"   >> /opt/db-lt/cpusets.env   # idle siblings of cores 0-3
```

The client gets **one thread of each of four physical cores**, with the siblings (8–11) reserved for housekeeping — `dblt-observer`, `dblt-rttprobe`, `dblt-orchestrator`, dockerd, chronyd, amazon-ssm-agent — via `systemd`'s `AllowedCPUs` on `system.slice` and `user.slice`. So the benchmark client is *effectively SMT-free* (its siblings never run benchmark work), which satisfies the intent of `BENCHMARK-STANDARD` §5 rule 2, while the server matches RDS's core:thread ratio. **This is a deviation from the letter of §5.2 and is recorded in `env.json.deviations[]` with this reasoning.** Housekeeping placement is identical on both tiers, so it cancels in every cross-tier delta and in every subtraction.

**Memory.** `mem_limit: 32g`, `memswap_limit: 32g` on the container — `db.m7i.2xlarge`'s 32 GiB exactly. `shared_buffers = 4GB` **pinned identically on both tiers** (`BUILD-PLAN` §2.9; this overrides the infra design's 8 GB, one line of reason: an explicit literal is reproducible where RDS's memory-derived default is not, and 4 GB comfortably exceeds the 2.13 GB working set). `effective_cache_size = 24GB` on both — planner input only, allocates nothing, identical so plans are identical.

**Everything else** comes from one file, `infra/params/postgres17.params`, which feeds both the RDS parameter group and the Tier L `postgresql.conf`, and is verified rather than trusted: `make verify` runs `SELECT name, setting, unit, source, boot_val FROM pg_settings ORDER BY name` on both tiers, diffs them into `results/<run-id>/pg_settings_diff.txt`, and **fails the run** on anything not in `infra/params/unmatchable.txt`. That committed diff file is what entitles the post to its central sentence.

**What still cannot be matched, and what each does to the conclusion:**

| # | Unmatchable | Consequence for the conclusion | Treatment |
|---|---|---|---|
| 1 | **RDS-managed GUCs.** `shared_preload_libraries` always contains RDS's own `rds*` entries; the `rds.*` namespace has no Tier L counterpart; `archive_command`, `data_directory`, `log_directory`, `ssl_ciphers` are RDS-set | These rows are always in the diff. If one of them were silently a *performance* GUC the tier comparison would be void | Every row is enumerated by name in `unmatchable.txt` with a one-line reason; CI asserts the allowlist has not grown without a commit message explaining the addition |
| 2 | **Storage stack.** ext4 `noatime` on a gp3 400/12000/500 volume vs RDS's undocumented filesystem, mount options and WAL layout on the same nominal gp3 | The **write** suites' tier delta is network **plus** fsync, not network alone | `track_wal_io_timing = 1` on both; `pg_stat_wal.wal_sync_time / wal_sync` published per tier as mean fsync cost; the write-suite tier delta is reported net of the difference and the raw number is committed so a reader can disagree |
| 3 | **Collation / ICU build.** Debian glibc in the container vs RDS's OS glibc | Would change sort order, `lower()`/`upper()`, and `pg_trgm` behaviour, breaking the golden fixture for a reason unrelated to any driver | **Closed, not declared.** Both tiers use `TEMPLATE template0 LC_COLLATE 'C' LC_CTYPE 'C'`, `datlocprovider='c'`, no ICU collation anywhere; every indexed/ordered/unique text column carries `COLLATE "C"` explicitly. `TestCorpusIsASCII` asserts the seed corpus is pure ASCII, which removes the residual for the measured suites. `env.json.database.locale` records `datcollate`, `datctype`, `datlocprovider`, `daticulocale`, ICU version and every `pg_collation.collversion`; the generator refuses any cross-tier chart on mismatch, naming the field |
| 4 | **Background workers.** RDS runs Enhanced Monitoring (5 s), the RDS control agent, and Performance Insights sampling; Tier L runs none | A small constant server-side tax on Tier C only, biasing the tier delta *upward* — i.e. against the null hypothesis the repo is trying to reject | `enabled_cloudwatch_logs_exports = []` removes in-band log shipping; `monitoring_interval = 5` not 1; PI's documented <1% is compared against the published Tier C A/A floor and, if it is not below the floor, the comparison is labelled floor-limited in the same sentence as the number |
| 5 | **Container seccomp + cgroup v2 accounting.** ~1–2% syscall tax on Tier L only | Inflates Tier L latency, biasing the tier delta *downward* — the opposite direction to #4 | **Quantified, not argued:** control cell `tierl-noseccomp` (`--security-opt seccomp=unconfined`) runs `pgx-raw` on `R1` in run 5 and the delta is published |
| 6 | **Host OS and kernel.** RDS's patched OS is not inspectable; `version()` gives a build string, not a kernel | Scheduler behaviour and network-stack tunables differ | None available. Declared in `docs/TIERS.md` |
| 7 | **Transparent huge pages.** `never` on Tier L, unknown and unsettable on RDS | Occasional allocation-stall tail events on Tier C with no Tier L counterpart | Visible only at p99.9, which is **suppressed everywhere** by the reportable-ceiling rule (`count × (1−q) ≥ 100`), so it cannot reach a published number |
| 8 | **OpenSSL build.** Debian container vs RDS host, same TLS 1.3 cipher, different implementations | TLS record-processing cost differs slightly | Bounded by control cell `tierl-notls` in run 5 |
| 9 | **LLC and memory-bandwidth sharing.** On Tier L the client and the server share one socket's L3 and memory controllers; on Tier C they do not. Intel CAT/RDT is not exposed on Nitro, so there is no way to partition it | A high-allocation client steals cache and bandwidth from the co-resident server, **inflating the Tier L ORM penalty superlinearly** — in the direction of the hypothesis | Declared prominently in `docs/TIERS.md` and in the post's first third, with the direction of bias named. Tier C is the counterweight: it has no such coupling, and the tier disagreement is the finding |
| 10 | **Security-group and ENA datapath.** Tier L traffic never traverses either | This *is* the thing under test | Not a defect. Measured by `Z0` and gated by the ENA allowance counters |
| 11 | **Storage encryption.** Both encrypted; Nitro-offloaded EBS vs RDS's opaque KMS path | Small, unquantifiable | Declared |
| 12 | **Clock.** Tier L measures against the same clock as its server; Tier C spans two machines | **Non-issue, stated explicitly to kill the objection.** Every latency sample is a client-side `CLOCK_MONOTONIC` delta, so no cross-machine clock synchronisation is ever involved. The DB-side observer's `clock_timestamp()` samples are aligned by midpoint with `db_sample_rtt_ns` recorded, bounding alignment error at ±rtt/2 | |

Item 9 is the honest weak point and it is the one that must not be buried: it biases Tier L in the direction the post predicts. That is why the post's headline is the *disagreement* between the tiers, not the Tier L number.

### 15.3 File layout

```
infra/
  README.md                     the one-time AMI resolution command; explicitly forbids wiring it into TF
  versions.tf providers.tf backend.tf variables.tf locals.tf outputs.tf
  network.tf  main.tf  s3.tf  guardrails.tf
  bootstrap/main.tf             one-time tfstate bucket; local state, gitignored
  modules/bench-host/{main,variables,outputs}.tf  user-data.sh.tftpl  MODULE.sha256
  modules/bench-rds/{main,variables,outputs}.tf
  params/postgres17.params      THE single source of truth for both tiers
  params/unmatchable.txt        allowlist for the pg_settings diff gate
  params/workload.json          committed, hashed output of `make calibrate`
  params/axes/{base,gc-matrix,pool,stmtmode,plancache,txn,arrival}.json
  pricing/us-east-1.json        rate table; feeds cmd/dblt-cost
  envs/{tier-l,tier-c,tier-lc}.tfvars
  tierl/{docker-compose.yml,postgresql.conf,pg_hba.conf}     conf is GENERATED, committed
  runs/<run-id>.tfvars  runs/<run-id>.outputs.json           committed per published run
```

**`bench-infra` is not created.** `infra/` is vendored in every repo, structured as local modules so promotion is a `git mv`, with `modules/bench-host/MODULE.sha256` recomputed by `make infra-drift-check`. A `source = "github.com/…?ref=v0.3.0"` makes `terraform init` a network fetch against a second repo and makes a reader open a second tab to see what provisioned the machine; the tagged tree must contain everything that produced the numbers. Promotion happens when a **third** repo needs `bench-host` unchanged, and not before.

### 15.4 Load-bearing HCL

```hcl
# versions.tf — exact "=" pins, not "~>": a provider minor can change a resource
# default and silently change the machine between runs. .terraform.lock.hcl is committed.
terraform {
  required_version = ">= 1.11.0, < 2.0.0"          # 1.11 = S3 native lockfile GA
  required_providers {
    aws = { source = "hashicorp/aws", version = "= 6.7.0" }
  }
}

# providers.tf
provider "aws" {
  profile = "personal"
  region  = "us-east-1"
  default_tags { tags = { Project = "db-lt", ManagedBy = "terraform", Owner = "srkyaganti" } }
}
# run_id is deliberately NOT in default_tags — it would re-tag every resource on every apply.
# Project=db-lt is what makes `make verify-teardown` possible.

# backend.tf — S3 with native locking; no DynamoDB table to leave behind.
terraform {
  backend "s3" {
    bucket       = "db-lt-tfstate-475559502807"
    key          = "db-lt/infra.tfstate"
    region       = "us-east-1"
    profile      = "personal"
    encrypt      = true
    use_lockfile = true
  }
}
```

```hcl
# network.tf — dedicated VPC (NOT the default vpc-00c72fe7a650e2989: its CIDRs,
# route tables and NACLs differ per account, so a reader reproducing gets a
# different network). AZ pinned by ZONE ID, never by name — us-east-1a is
# randomised per account and a name pin does not reproduce for anyone else.
data "aws_availability_zones" "all" { state = "available" }
locals {
  az_name   = [for i, id in data.aws_availability_zones.all.zone_ids :
               data.aws_availability_zones.all.names[i] if id == var.az_id][0]
  az_name_b = [for i, id in data.aws_availability_zones.all.zone_ids :
               data.aws_availability_zones.all.names[i] if id == var.az_id_secondary][0]
}
resource "aws_vpc" "bench" { cidr_block = "10.42.0.0/16", enable_dns_hostnames = true }
resource "aws_subnet" "client" { vpc_id = aws_vpc.bench.id, cidr_block = "10.42.1.0/24",
  availability_zone = local.az_name, map_public_ip_on_launch = true }
resource "aws_subnet" "db_a"  { vpc_id = aws_vpc.bench.id, cidr_block = "10.42.10.0/24",
  availability_zone = local.az_name }
resource "aws_subnet" "db_b"  { vpc_id = aws_vpc.bench.id, cidr_block = "10.42.11.0/24",
  availability_zone = local.az_name_b }   # holds nothing; a DB subnet group requires >=2 AZs
# No NAT gateway, no VPC interface endpoints: the client sits in a public subnet with
# ZERO ingress rules and reaches SSM outbound. $0.005/h for the IPv4 beats $0.045/h for NAT.
```

```hcl
# modules/bench-host/main.tf
resource "aws_instance" "client" {
  ami                                  = var.ami_id                 # literal ami-0…, never data.aws_ami
  instance_type                        = var.instance_type          # r7i.4xlarge
  subnet_id                            = var.subnet_id
  vpc_security_group_ids               = [aws_security_group.client.id]
  iam_instance_profile                 = aws_iam_instance_profile.client.name
  key_name                             = null                       # no key pair: nothing to leak
  associate_public_ip_address          = true
  ebs_optimized                        = true
  monitoring                           = false
  instance_initiated_shutdown_behavior = "stop"                     # pgdata survives the deadline
  disable_api_termination              = false                      # make down must work
  user_data_replace_on_change          = true
  user_data = templatefile("${path.module}/user-data.sh.tftpl", {
    run_id                = var.run_id
    shutdown_deadline_min = var.shutdown_deadline_minutes           # COMPUTED, see 15.8
    postgres_image_digest = var.postgres_image_digest               # PLATFORM digest, linux/amd64
    go_toolchain_url      = var.go_toolchain_url
    go_toolchain_sha256   = var.go_toolchain_sha256
    artifacts_bucket      = var.artifacts_bucket_name
  })

  cpu_options { core_count = 8, threads_per_core = 2 }  # explicit; SMT ON, see 15.2

  metadata_options {
    http_endpoint = "enabled", http_tokens = "required"   # IMDSv2 only
    http_put_response_hop_limit = 2, instance_metadata_tags = "enabled"
  }
  root_block_device { volume_type = "gp3", volume_size = 60, iops = 3000,
                      throughput = 125, encrypted = true, delete_on_termination = true }
  tags = { Name = "${var.name_prefix}-client", RunId = var.run_id }
}

# pgdata is a SEPARATE volume resource, not a second ebs_block_device, so it
# survives the instance stop the deadline causes. Created empty and never
# restored from a snapshot, so there is no gp3 first-touch lazy-load penalty
# to accidentally measure instead of Postgres.
resource "aws_ebs_volume" "pgdata" {
  availability_zone = data.aws_subnet.client.availability_zone
  type = "gp3", size = 400, iops = 12000, throughput = 500, encrypted = true
  tags = { Name = "${var.name_prefix}-pgdata" }
}
resource "aws_volume_attachment" "pgdata" {
  device_name = "/dev/sdf", volume_id = aws_ebs_volume.pgdata.id
  instance_id = aws_instance.client.id, force_detach = true   # destroy must never hang
}
```

```hcl
# modules/bench-rds/main.tf
resource "aws_db_instance" "bench" {
  identifier     = "${var.name_prefix}-bench"       # no run_id: it would force replacement
  engine         = "postgres"
  engine_version = "17.10"                          # MINOR pinned
  instance_class = "db.m7i.2xlarge"

  auto_minor_version_upgrade  = false
  allow_major_version_upgrade = false
  apply_immediately           = true

  multi_az            = false                       # no synchronous standby commit hop
  availability_zone   = var.az_name                 # same AZ as the client; verified post-apply
  publicly_accessible = false
  network_type        = "IPV4"
  db_subnet_group_name   = aws_db_subnet_group.bench.name
  vpc_security_group_ids = [aws_security_group.rds.id]
  ca_cert_identifier     = "rds-ca-rsa2048-g1"

  storage_type          = "gp3"
  allocated_storage     = 400     # <400 GiB pins gp3 at 3000/125 and forbids provisioning
  max_allocated_storage = 0       # autoscaling OFF: it resizes the machine mid-run
  iops                  = 12000   # == included baseline at >=400 GiB, therefore $0
  storage_throughput    = 500     # ditto
  storage_encrypted     = true

  parameter_group_name = aws_db_parameter_group.pg17.name

  manage_master_user_password = true       # plaintext never enters state; see 15.6
  username = "dblt_master"
  db_name  = "dblt"
  iam_database_authentication_enabled = true   # operator path only, NOT the benchmark path

  performance_insights_enabled          = true
  performance_insights_retention_period = 7    # free tier
  monitoring_interval  = 5                     # NOT 1: 1 s Enhanced Monitoring is an agent
  monitoring_role_arn  = aws_iam_role.rds_monitoring.arn   # sampling /proc INSIDE the window
  enabled_cloudwatch_logs_exports = []         # no in-band log shipping during a measured window

  backup_retention_period  = 0
  skip_final_snapshot      = true              # a final snapshot bills indefinitely
  delete_automated_backups = true
  deletion_protection      = false
  maintenance_window       = "sun:07:00-sun:07:30"
}

# The parameter group is generated from ONE pipe-delimited file that also
# renders infra/tierl/postgresql.conf, so the two consumers cannot drift.
# Format:  name | tierl_value | rds_value | apply_method | matchable | why
locals {
  param_rows = [for l in split("\n", file(var.parameter_file)) :
                split("|", l) if trimspace(l) != "" && !startswith(trimspace(l), "#")]
}
resource "aws_db_parameter_group" "pg17" {
  name_prefix = "${var.name_prefix}-pg17-"
  family      = "postgres17"
  dynamic "parameter" {
    for_each = { for r in local.param_rows : trimspace(r[0]) => r }
    content {
      name         = trimspace(parameter.value[0])
      value        = trimspace(parameter.value[2])
      apply_method = trimspace(parameter.value[3])
    }
  }
  lifecycle { create_before_destroy = true }
}
```

The group is attached **at instance creation**, so static parameters are in effect from first boot and no reboot is required. **Rule: a parameter change means a new instance and a new run-id.** Cells that ran under different parameter groups are never compared, and `report-generator` refuses to merge them (`db_settings_sha256` differs).

### 15.5 Every non-default GUC, and the ones that must not be tuned

| Parameter | Value | Why |
|---|---|---|
| `shared_preload_libraries` | `pg_stat_statements,pg_prewarm` | `pg_stat_statements` is the central instrument: it proves `gorm-builder` and `pgx-raw` sent equivalent SQL with equivalent server-side execution, so the delta is client-side. Without it the headline claim is an assertion. `pg_prewarm` makes "fully cached" a fact |
| `pg_stat_statements.max` | `10000` | far above the ~45 distinct shapes in play |
| `pg_stat_statements.track` | **`top`** | Overrides the infra design's `all`. With `SkipDefaultTransaction:true` and explicit transactions there are no nested statements to catch, and `all` would double-count on exactly the write suites under test |
| `pg_stat_statements.track_utility` | `0` | `BEGIN`/`COMMIT` out of the top-N; `utility_statements_per_op` is accounted separately |
| `pg_stat_statements.track_planning` | `0` | Its cost is asymmetric across statement counts. The planning term in T7a therefore comes from `probe/plantime.json` — a dedicated out-of-band `make plantime` pass, `track_planning` on, `pg_stat_statements` freshly reset, 1,000 serial executions per suite, run outside every measured window and labelled an **upper bound** (with `plan_cache_mode` settled, in-window planning should be ~0, and `guard.Plan` asserts `custom_plans_delta == 0`) |
| `pg_stat_statements.save` | `0` | never persist across restart |
| `track_io_timing` | `1` | separates server CPU from server I/O. `pg_test_timing` recorded in `env.json` and gated at <50 ns/loop |
| `track_wal_io_timing` | `1` | `pg_stat_wal.wal_sync_time` is the only way to quantify the Tier L/Tier C storage difference from outside |
| `track_activity_query_size` | `4096` | GORM emits long SQL; the 1024 default truncates it and breaks shape matching |
| `max_connections` | `400` | identical on both tiers, far above any pool size used (max 64). Deliberately **not** tuned low: a server ceiling turns a pool-sizing experiment into a queueing experiment. Pinning a literal also removes RDS's `LEAST({DBInstanceClassMemory/9531392},5000)` expression, which is not a recordable constant |
| `shared_buffers` | `4GB` | the ~2.13 GB working set is fully resident with headroom for the scratch tables. Identical on both tiers |
| `effective_cache_size` | `24GB` | planner input only; identical so plans are identical |
| `work_mem` | `64MB` | the analytical suite must never spill. Gate: `pg_stat_database.temp_files` delta must be 0 across every window or the cell is invalid |
| `maintenance_work_mem` | `2GB` | seeding and index builds only, entirely outside every window |
| `random_page_cost` / `seq_page_cost` | `1.1` / `1.0` | SSD-appropriate; legitimate only because plans are an artifact — `EXPLAIN (COSTS OFF, VERBOSE, FORMAT JSON)` per suite per tier is committed and `make verify` fails on any node-type difference between tiers or variants |
| `jit` | `0` | PG17 JITs above cost 100000; `A1` straddles that threshold non-deterministically and JIT adds a bimodal 5–30 ms compile spike that would dominate p99 and has nothing to do with the driver. **Stated loudly in the post's first third** |
| `max_parallel_workers_per_gather` | `0` | parallel query makes per-query latency depend on worker-slot availability under concurrency — load-dependent, bimodal, allocated differently on the two tiers. **Stated loudly** |
| `plan_cache_mode` | `auto` (an explicit published axis; `force_custom_plan` in run 3c) | the prepared-statement rung otherwise conflates a planner effect with a parse-avoidance effect |
| `max_wal_size` | `16GB` | a checkpoint landing mid-cell is a large unreproducible latency event; pushed beyond any cell window |
| `checkpoint_timeout` | `30min` | same, plus an explicit `CHECKPOINT;` in every per-cell preamble so all cells start from the same WAL and dirty-buffer state and pay the same first-touch full-page-write tax |
| `checkpoint_completion_target` | `0.9` | |
| `log_checkpoints`, `log_lock_waits`, `log_autovacuum_min_duration=0`, `log_temp_files=0` | on | evidence for post-hoc invalidation; `log_temp_files` is the enforcement arm of the `work_mem` gate |
| `log_min_duration_statement` | `-1` | **the clean pass writes no statement log.** The instrumented pass uses `SET log_min_duration_statement = 0` per session, so both passes run against the same server |
| `statement_timeout` | `30000` | a hung suite fails loudly instead of eating the budget. Timeouts are counted as `errors`, never used to skip a result file |
| `idle_in_transaction_session_timeout` | `60000` | a leaked transaction blocks vacuum and silently changes later cells |
| `timezone`, `DateStyle`, `IntervalStyle`, `client_encoding`, `extra_float_digits`, `lc_numeric`, `bytea_output` | `UTC`, `ISO, MDY`, `iso_8601`, `UTF8`, `3`, `C`, `hex` | these change **text-format wire bytes**; `ladder/v4` compares binary against text, and a `DateStyle` disagreement between tiers would fail the golden gate for a reason unrelated to any driver |
| `password_encryption` | `scram-sha-256` | identical handshake cost on both tiers |
| `ssl_min_protocol_version` | `TLSv1.3` | fixes the cipher-suite set |
| `rds.force_ssl` | `1` | RDS only; the client uses `sslmode=verify-full` on **both** tiers |
| `default_statistics_target` | `100` | pinned for the record; raising it changes plans |

**Must NOT be tuned:**

- **`synchronous_commit` stays `on`.** `off` makes every write suite ~10× faster and converts a driver benchmark into a durability-semantics benchmark, and it would make Tier L and Tier C differ in a way that is entirely about fsync and not at all about the network. Non-negotiable. (The scratch tables being `UNLOGGED` is the *declared adversarial choice* that isolates driver cost on the write path; it is stated in the post's first third and in `docs/ADVERSARIAL.md`, and `synchronous_commit` is not touched to achieve it.)
- **`fsync`, `full_page_writes`, `wal_level` stay at defaults.** Same argument, more so.
- **`autovacuum` stays on at defaults.** Disabling it is tempting because background vacuum is a variance source, but with writes routed into scratch tables there is nothing for it to bloat, and disabling it would make late-ordered variants measure a different database — anti-pattern #5 exactly. Bloat is controlled by restoring state between cells, not by disabling the thing that cleans it up. The per-table `autovacuum_enabled=false` on the two scratch tables is the one exception and is declared.
- **Nothing is tuned per-suite or per-variant, ever.** One parameter set for the whole matrix, committed, diffed against the live server.

### 15.6 Secrets — and a verdict on IAM token refresh

**Decision: `manage_master_user_password = true` for the admin credential; a tmpfs-only, never-persisted password for the benchmark role; IAM database authentication enabled but used only on the operator path.**

`random_password` puts plaintext in Terraform state, and `aws_secretsmanager_secret_version.secret_string` puts it there a second time. `manage_master_user_password = true` has RDS generate the password, store it in a secret it owns, and hand Terraform back **only the ARN** — the plaintext never exists in state, in a plan file, in a `.tfvars`, or on a terminal.

**Verdict on IAM auth for the benchmark path: token refresh does *not* perturb the measurement, and IAM auth is rejected anyway for a different reason.** `rds.BuildAuthToken` is a *local* SigV4 signing operation (~50 µs, no network call); tokens are valid 15 minutes; expiry gates only *new* connections; every pool here is pre-filled at a barrier before the window and never recycled during a ≤40 s cell, with a fresh process per rep minting a fresh token at startup. There is no measurable perturbation and saying otherwise would be wrong.

It is rejected because **the credential-callback shim is asymmetric across variants.** `pgxpool` has `BeforeConnect`, which is clean; `database/sql` needs a wrapped `driver.Connector`; GORM needs the same wrapper underneath; `bun` a third variant of it. That is harness code present on some sides of the comparison and absent on others — anti-pattern §14.4 exactly, in a repo whose entire claim is that connection setup is identical across variants. So the benchmark DSN is the plain, idiomatic string a reader would write, byte-identical across all seven except the driver prefix.

The benchmark credential:

```
make seed  →  GetSecretValue for the master ARN, in-process, never echoed
           →  PW=$(openssl rand -base64 24)
           →  CREATE ROLE dblt_bench LOGIN PASSWORD :'pw' NOSUPERUSER;
              GRANT pg_monitor, pg_read_all_stats TO dblt_bench;    -- identical on BOTH tiers
           →  umask 077; printf '%s' "$PW" > /dev/shm/db-lt/bench.pw
```

`/dev/shm` is tmpfs, mode 0600, never touches EBS, gone at instance stop. If the run dies, the credential dies with it. `env.json` records `"db_auth_method": "role-password-tmpfs"` and the master secret **ARN** — never a value. The operator path (`psql` for plan capture and `pg_stat_statements` snapshots) uses `rds-db:connect` as `dblt_admin`, so no human ever handles the master password. `make verify` asserts `rolsuper = false` for `dblt_bench` on both tiers — running Tier L as `postgres` and Tier C as a plain role would silently change what `pg_stat_statements` returns.

Hygiene: `.gitignore` covers `*.tfstate*`, `.terraform/`, `*.pw`, `.env`, `.run-id`, `bin/`; `.terraform.lock.hcl` is **committed**; `*.tfvars` ignored except `!infra/runs/*.tfvars` and `!infra/envs/*.tfvars`. A CI check asserts run tfvars contain only `ami_id`, `instance_type`, `az_id`, `cpu_options`, image digests and toolchain hashes. `gitleaks` runs in CI and as a pre-commit hook. **`make scrub`** removes the AWS account ID from every artifact before commit — the RDS endpoint hostname is published as-is (it is not a secret and the instance no longer exists), but the account ID is a persistent account-scoped identifier with no reason to ship.

### 15.7 Cost, line by line

Rates verified 2026-08-09, `us-east-1`, on-demand, no reserved capacity. `cmd/dblt-cost` reads `infra/pricing/us-east-1.json` and multiplies by measured wall clock; `make cost-actual`, run ≥48 h after teardown, queries Cost Explorer filtered on `Project = db-lt` and commits the real number beside the estimate in `reports/cost.md`.

| Item | Monthly | **Hourly** | Note |
|---|---:|---:|---|
| EC2 `r7i.4xlarge` | — | **$1.05840** | verified |
| RDS `db.m7i.2xlarge`, PostgreSQL, Single-AZ | — | **$0.71200** | verified |
| **Compute subtotal, both tiers** | | **$1.77040** | the task's $1.77/h |
| EBS root gp3, 60 GiB @ $0.08/GB-mo | $4.80 | $0.00658 | verified rate |
| EBS pgdata gp3, 400 GiB | $32.00 | $0.04384 | |
| EBS pgdata IOPS, (12,000−3,000) × $0.005 | $45.00 | $0.06164 | |
| EBS pgdata throughput, (500−125) × $0.04 | $15.00 | $0.02055 | |
| Public IPv4 | $3.65 | $0.00500 | |
| RDS gp3 storage, 400 GiB @ $0.115/GiB-mo | $46.00 | $0.06301 | **not independently verified — re-check before publishing** |
| RDS provisioned IOPS / throughput | $0.00 | $0.00000 | 12,000 / 500 are the included baseline at ≥400 GiB |
| **All-in, both tiers up** | | **$1.96902** | |
| **All-in, Tier L only (RDS destroyed)** | | **$1.19501** | |

Fixed per session: CloudWatch Logs + Enhanced Monitoring @5 s ≈ $0.02/h·session; Performance Insights $0.00 (7-day free tier); Secrets Manager ≈ $0.01; S3 artifacts (<2 GiB) ≈ $0.10; two CloudWatch alarms ≈ $0.01; EC2↔RDS same-AZ transfer **$0.00**; internet egress <$0.05. **Incidentals ≈ $0.20 per session.**

| Programme | Wall clock | Cost |
|---|---:|---:|
| `run1` (both tiers, the post's headline) | 14.3 h | **$28.36** |
| `run1` + `run2` (everything the post needs) | 20.7 h | **$36.16** |
| Full programme, 9 tagged runs (§12.4) | 82.4 h | **≈ $134** |
| Reader: `make all` — Tier L in Docker on their own machine | ~35 min | **$0.00** |
| Reader: `make up WHERE=aws TIER=L` — Tier L on the pinned hardware | ~7 h | **≈ $8.40** |
| Reader: `make up WHERE=aws TIER=LC` — the full published dual-tier run | ~15 h | **≈ $29.75** |

README sentence, verbatim:

> **Reproducing the published run costs about $30.** One `r7i.4xlarge` and one `db.m7i.2xlarge` in `us-east-1`, about 14 hours end to end, came to $28.36 on-demand (priced 2026-08-09; re-check before you trust it — `reports/cost.md` has the estimate and the Cost Explorer actual side by side). Reproducing Tier L on your own machine with `make all` costs nothing and needs only Docker.

Guardrails: `aws_budgets_budget.db_lt` at **$250/month** filtered on `TagKeyValue = user:Project$db-lt`, notifying at 50% and 100% of actual; `aws_cloudwatch_metric_alarm.idle_terminate` at `CPUUtilization < 2%` for 9 × 5-minute periods with `alarm_actions = ["arn:aws:automate:us-east-1:ec2:terminate"]`, $0.10/month.

### 15.8 The auto-shutdown deadline — computed, not constant

`shutdown -h +90` is wrong here and would kill the box mid-run on every single session in §12.4. The deadline is derived from the planned cell list before a single resource is created:

```
# scripts/plan-deadline.sh — run inside `make preflight`, output feeds terraform
projected=$(./bin/dblt-budget -axis "$AXIS" -reps "$REPS" -variants "$VARIANTS" \
              -tiers "$TIERS" -suites "$SUITE" -workload infra/params/workload.json \
              -format minutes)                       # 858 for run1
deadline=$(( (projected * 135 / 100) + 45 ))         # 35% slack + 45 min for seed/verify/teardown
[ "$deadline" -le "${MAX_SESSION_MINUTES:-1440}" ] || {
  echo "projected deadline ${deadline}m exceeds MAX_SESSION_MINUTES; split the run"; exit 1; }
echo "$deadline"                                      # 1203 for run1
```

`user-data.sh.tftpl` line 1 after `set -euxo pipefail` is `shutdown -h +${shutdown_deadline_min}` — the bill is capped before anything else can fail. Then, in flight:

- After every completed cell the orchestrator computes `remaining_projected` from the journal's measured per-cell times (not the estimate) and writes `deadline_remaining_min` into the journal line.
- If `deadline_remaining < remaining_projected × 1.2`, it calls `scripts/extend.sh N` — `shutdown -c && shutdown -h +N` — and **appends a journal line recording the extension**, so an extended run is visible in the published artifact.
- Extension refuses past `MAX_SESSION_MINUTES` (default 1440). At that point the orchestrator finishes the **current repetition** and stops at a rep boundary, so the dataset is always a whole number of complete reps.
- `make extend MINUTES=N` is the operator's sanctioned manual override, with the same journal line.
- `instance_initiated_shutdown_behavior = "stop"` means the deadline stops rather than terminates, so pgdata and `/mnt/pgbase` survive. But a stop/start relocates the instance to a different physical host, so `make resume-box` mints a **new run-id** with `resumed_from: <old-run-id>`, and `report-generator` refuses to merge cells across run-ids. Only within-boot resumption reuses a run-id. That is the honest rule and it is exactly what a hostile reader looks for.

---

## 16. Makefile contract (real bodies)

```make
# Makefile — the seven targets of BENCHMARK-STANDARD §3.
#
# POSIX sh, not bash: CI runners symlink /bin/sh to dash and a recipe that only
# works under bash is a documented command that does not work (§14.19).
# No `pipefail` (dash has none), no `[[ ]]`, no arrays, no ${!var}.
SHELL        := /bin/sh
.SHELLFLAGS  := -eu -c
.ONESHELL:
MAKEFLAGS    += --warn-undefined-variables --no-builtin-rules
.DEFAULT_GOAL := help

AWS_PROFILE ?= personal
AWS_REGION  ?= us-east-1
export AWS_PROFILE AWS_REGION

# ---- the §3 overrides ------------------------------------------------------
WHERE        ?= local            # local | aws
TIER         ?= L                # L | C | LC
REPS         ?= 10
RATE         ?= auto             # auto = infra/params/workload.json per (suite,tier)
GOMEMLIMIT   ?= 4GiB
GOGC         ?= 100
CGROUP_MAX   ?= 6G               # GOMEMLIMIT is held at 0.8 x this; both recorded
GOMAXPROCS   ?= 4
VARIANT      ?= all
SUITE        ?= all
POOL         ?= 16
STMT_MODE    ?= cache_statement
SEED         ?= 42
SCALE        ?= 1                # 0.02 on a laptop / in CI; stamps publishable:false
AXIS         ?= infra/params/axes/base.json
MAX_SESSION_MINUTES ?= 1440
PG_IMAGE     ?= postgres@sha256:0000000000000000000000000000000000000000000000000000000000000000
RENDER_IMAGE ?= node:22.11.0-bookworm-slim@sha256:0000000000000000000000000000000000000000000000000000000000000000
export GOMEMLIMIT GOGC GOMAXPROCS

VARIANTS_ALL := pgx-raw sqlc-pgxpool sqlc-stdlib sqlx-stdlib gorm-builder gorm-raw bun
VARIANTS     := $(if $(filter all,$(VARIANT)),$(VARIANTS_ALL),$(VARIANT))
TIERS        := $(if $(filter LC,$(TIER)),L C,$(TIER))
TIER_LC      := $(shell printf '%s' '$(TIER)' | tr 'A-Z' 'a-z')
TFVARS       := infra/envs/tier-$(TIER_LC).tfvars
RUN_ID_FILE  := .run-id
RUN_ID        = $(shell cat $(RUN_ID_FILE) 2>/dev/null)

.PHONY: help up verify bench profile report down all build preflight calibrate \
        seed plantime images sync ingest tag extend cost-actual verify-teardown

build:
	go build -trimpath -o bin/ ./cmd/...
```

### `make up`

```make
up:
	if [ ! -f $(RUN_ID_FILE) ]; then
	  printf '%s-%s-%s\n' "$$(date -u +%Y-%m-%dT%H-%M-%SZ)" \
	    "$$([ "$(WHERE)" = aws ] && echo r7i4xl || echo local)" "$${RUN_TAG:-run1}" \
	    > $(RUN_ID_FILE)
	fi
	echo "run-id: $(RUN_ID)"
	if [ "$(WHERE)" = aws ]; then
	  $(MAKE) preflight
	  DEADLINE=$$(scripts/plan-deadline.sh)
	  echo "computed shutdown deadline: $${DEADLINE} minutes"
	  terraform -chdir=infra init -input=false
	  terraform -chdir=infra apply -input=false -auto-approve \
	    -var-file=envs/tier-$(TIER_LC).tfvars \
	    -var="run_id=$(RUN_ID)" -var="shutdown_deadline_minutes=$${DEADLINE}"
	  mkdir -p infra/runs
	  terraform -chdir=infra output -json > infra/runs/$(RUN_ID).outputs.json
	  cp $(TFVARS) infra/runs/$(RUN_ID).tfvars
	  scripts/wait-ssm.sh infra/runs/$(RUN_ID).outputs.json
	  printf 'now: aws ssm start-session --profile %s --target %s\n' "$(AWS_PROFILE)" \
	    "$$(jq -r .instance_id.value infra/runs/$(RUN_ID).outputs.json)"
	else
	  scripts/gen-tierl-conf.sh infra/params/postgres17.params > infra/tierl/postgresql.conf
	  scripts/gen-tierl-tls.sh
	  PG_IMAGE=$(PG_IMAGE) docker compose -f infra/tierl/docker-compose.yml up -d --wait
	  scripts/migrate.sh L
	fi
```

`WHERE=local` is the default, so `make up` on a stranger's laptop brings up the digest-pinned container and costs nothing. That is what makes "Tier L is the default" real.

### `make verify`

```make
verify: build
	scripts/assert-host.sh any
	go test ./... -run 'TestAllocUnits|TestPercentile|TestRNGSequence|TestCorpusChecksum' \
	  -count=1 -race
	mkdir -p results/$(RUN_ID)
	./bin/dblt-verify \
	  -run-id $(RUN_ID) -tiers "$(TIERS)" -variants "$(VARIANTS)" \
	  -golden testdata/golden -scale $(SCALE) \
	  -params infra/params/postgres17.params \
	  -unmatchable infra/params/unmatchable.txt \
	  -manifest results/$(RUN_ID)/seed-manifest.json \
	  -out results/$(RUN_ID)
	jq -e 'to_entries|map(select(.value==false))|length==0' \
	   results/$(RUN_ID)/attest.json > /dev/null || {
	     echo "ATTESTATION FAILED:"
	     jq 'to_entries|map(select(.value==false))' results/$(RUN_ID)/attest.json
	     exit 1
	   }
```

`make verify-fast` (AST and parity tests only) runs in seconds and is what a contributor runs. The full gate against the 1/100-scale `testdata/fixture.sql` takes **2–4 minutes on a laptop**; on the bench host at `SCALE=1` it takes **12–18 minutes**, and both numbers are in the README. Claiming 30 seconds for a target that includes `-race` across nine variant packages, three golden regenerations and ~48,000 serial fixture round trips would be a false claim in a document whose entire purpose is credibility.

### `make bench`

```make
bench: verify
	./bin/dblt-budget \
	  -axis $(AXIS) -reps $(REPS) -variants "$(VARIANTS)" -tiers "$(TIERS)" \
	  -suites "$(SUITE)" -rate $(RATE) -workload infra/params/workload.json \
	  -max-session-minutes $(MAX_SESSION_MINUTES) \
	  -out results/$(RUN_ID)/manifest.json
	mkdir -p results/$(RUN_ID)/samples results/$(RUN_ID)/dbstats \
	         results/$(RUN_ID)/timeseries results/$(RUN_ID)/db_waits \
	         results/$(RUN_ID)/histograms results/$(RUN_ID)/probe
	./bin/dblt-observer -run-id $(RUN_ID) -tiers "$(TIERS)" -daemon &
	./bin/dblt-rttprobe -run-id $(RUN_ID) -tiers "$(TIERS)" -hz 10 -daemon &
	./bin/dblt-orchestrator \
	  -run-id $(RUN_ID) -manifest results/$(RUN_ID)/manifest.json \
	  -reps $(REPS) -seed $(SEED) \
	  -pool $(POOL) -stmt-mode $(STMT_MODE) \
	  -gogc $(GOGC) -gomemlimit $(GOMEMLIMIT) -cgroup-max $(CGROUP_MAX) \
	  -gomaxprocs $(GOMAXPROCS) \
	  -client-cpus "$$(. /opt/db-lt/cpusets.env; echo $$CLIENT_CPUS)" \
	  -bench ./bin/dblt-bench \
	  -journal results/$(RUN_ID)/journal.ndjson \
	  -out results/$(RUN_ID) \
	  $${FORCE:+-force} $${FORCE_INVALID:+-force-invalid} $${SKIP_AA:+-skip-aa}
	ls results/$(RUN_ID)/samples/aa-*.meta.json > /dev/null 2>&1 || {
	  echo "refusing: no A/A samples; the noise floor gates every finding"; exit 1; }
	./bin/dblt-env -run-id $(RUN_ID) \
	  -tf-outputs infra/runs/$(RUN_ID).outputs.json -tiers "$(TIERS)" \
	  -out results/$(RUN_ID)
```

Every axis override reaches the cell: the orchestrator forks one process per `(rep, label, suite, tier, axis-point)` as

```
systemd-run --scope --quiet --collect \
  -p MemoryMax=$CGROUP_MAX -p AllowedCPUs=$CLIENT_CPUS \
  env GOMAXPROCS=$GOMAXPROCS GOMEMLIMIT=$GOMEMLIMIT GOGC=$GOGC TZ=UTC \
  ./bin/dblt-bench -run-id … -label … -suite … -tier … -rep … -pool … -rate …
```

`systemd-run --scope -p MemoryMax -p AllowedCPUs` satisfies §5's cgroup-plus-`GOMEMLIMIT` requirement and replaces `taskset` in one call. `GOMEMLIMIT` is held at 0.8 × `CGROUP_MAX` so the pacer reacts before the OOM killer, and **both** numbers land in `env.json` — "`GOMEMLIMIT` equal to the cgroup limit" is a different experiment that produces OOM kills rather than GC pressure.

The §9 matrix is one invocation with an axis file, not a shell loop (§12.4 decision 2):

```console
$ make bench AXIS=infra/params/axes/gc-matrix.json TIER=L REPS=10 RUN_TAG=run4a
```

The shell-loop form still works and is documented as exploration-only, with the confound named in the same paragraph:

```bash
# UNPUBLISHABLE: each invocation is one axis point, so the GC axis is perfectly
# confounded with wall-clock position. Use AXIS= for anything that ships.
for mem in 512MiB 1GiB 2GiB; do
  for gc in 100 off 400; do
    make bench VARIANT="pgx-raw gorm-builder" SUITE=R1 REPS=3 \
         GOGC=$gc GOMEMLIMIT=$mem CGROUP_MAX="$(scripts/ceiling.sh $mem)"
  done
done
```

### `make profile`

```make
PROFILE_LABELS ?= pgx-raw sqlc-pgxpool sqlc-stdlib sqlx-stdlib gorm-raw gorm-builder bun gorm-raw-buildersql
PROFILE_SUITES ?= R1 R3 R6

profile: verify
	mkdir -p profiles/$(RUN_ID) docs/images
	: > profiles/$(RUN_ID)/PROFILE_ONLY
	for t in $(TIERS); do
	  for v in $(PROFILE_LABELS); do
	    for s in $(PROFILE_SUITES); do
	      scripts/reset-db.sh "$$t"
	      scripts/pg-session.sh "$$t" 'SET log_min_duration_statement = 0'
	      systemd-run --scope --quiet --collect \
	        -p MemoryMax=$(CGROUP_MAX) \
	        -p AllowedCPUs="$$(. /opt/db-lt/cpusets.env; echo $$CLIENT_CPUS)" \
	        env GOMAXPROCS=$(GOMAXPROCS) GOMEMLIMIT=$(GOMEMLIMIT) GOGC=$(GOGC) \
	            TZ=UTC GODEBUG=gctrace=1 \
	        ./bin/dblt-bench --profile \
	          -run-id $(RUN_ID) -label "$$v" -suite "$$s" -tier "$$t" \
	          -rep 1 -reps 3 -rate $(RATE) -seed $(SEED) -pool $(POOL) \
	          -mutex-fraction 5 -block-rate 10000 \
	          -trace-seconds 7 -trace-start-offset 3 \
	          -http-pprof 127.0.0.1:6060 \
	          -profile-dir profiles/$(RUN_ID) \
	          -out /dev/null \
	        2> "profiles/$(RUN_ID)/gctrace-$$v__$$s__$$t.log"
	    done
	  done
	  scripts/pg-stat-statements-dump.sh "$$t" \
	    > "profiles/$(RUN_ID)/pgstatstatements-$$t.csv"
	done
	./bin/report-generator -perturbation -results results -profiles profiles/$(RUN_ID) \
	  -out reports/profiling.md
	$(MAKE) images
```

`-out /dev/null` means the instrumented pass writes **no sample file, structurally**. It cannot contaminate the headline dataset, which is stronger than remembering to label it.

### `make report` — offline, from committed data

```make
RUNS ?= $(notdir $(wildcard results/*))

report:
	for v in DATABASE_URL PGHOST PGPORT PGUSER PGPASSWORD TIER_C_DSN; do
	  if env | grep -q "^$$v="; then
	    echo "make report must not see a database ($$v is set)"; exit 1
	  fi
	done
	go run ./cmd/report-generator \
	  -results-dir results -runs "$(RUNS)" \
	  -baseline pgx-raw -bootstrap 10000 -seed 42 \
	  -out-reports reports -out-charts charts -readme README.md -offline
	docker run --rm -v "$$PWD:/w" -w /w $(RENDER_IMAGE) sh -c \
	  'node scripts/render-charts.mjs --no-install && node scripts/svg-normalize.mjs'
	go run ./cmd/report-generator -benchstat -results-dir results -runs "$(RUNS)" \
	  > reports/benchstat.txt
	go run ./cmd/dblt-cost -runs "$(RUNS)" -pricing infra/pricing/us-east-1.json \
	  > reports/cost.md
	sha256sum $$(git ls-files reports charts) > reports/index.sha256
```

Three things make "offline" a property rather than a claim:

1. the environment guard above — the most likely accident is a shell that still has `DATABASE_URL` exported from `make bench`;
2. `report-generator` has no database driver in its import graph, and CI enforces it with `go list -deps ./cmd/report-generator | grep -q pgx && exit 1`;
3. **CI runs `unshare -rn make report` and requires success**, and the chart render runs in the digest-pinned Node container with `--no-install` against a committed `package-lock.json`, so the target can never reach the network.

`RUNS` defaults to every committed run, so `make report` works on a fresh clone with no `.run-id` — which is the entire point: a reader regenerates every chart and table from the committed dataset having provisioned nothing. Every generated file's first line is `generated by <command> from results/<run-id> at <commit>`, where `<commit>` is `env.json.git_commit` (the commit of the *run*), never `HEAD` — if it were `HEAD`, every commit would dirty every generated file and the no-diff determinism check would be unrunnable.

### `make down`

```make
down:
	if [ "$(WHERE)" = aws ]; then
	  scripts/guard-artifacts-committed.sh $(RUN_ID)
	  terraform -chdir=infra destroy -auto-approve \
	    -var-file=$(TFVARS) -var="run_id=$(RUN_ID)" \
	    -var="shutdown_deadline_minutes=0"
	  SECRET=$$(jq -r '.master_user_secret_arn.value // empty' \
	              infra/runs/$(RUN_ID).outputs.json)
	  if [ -n "$$SECRET" ]; then
	    aws secretsmanager delete-secret --force-delete-without-recovery \
	      --secret-id "$$SECRET" || true
	  fi
	  aws logs delete-log-group \
	    --log-group-name /aws/rds/instance/db-lt-bench/postgresql || true
	  $(MAKE) verify-teardown
	fi
	docker compose -f infra/tierl/docker-compose.yml down -v --remove-orphans || true
	rm -f $(RUN_ID_FILE)
```

### `make all`

```make
all:
	if [ "$(WHERE)" != local ]; then
	  echo "make all is the local path only; the cloud lifecycle is docs/RUNBOOK.md §17"; exit 2
	fi
	$(MAKE) up
	$(MAKE) verify
	$(MAKE) bench
	$(MAKE) profile
	$(MAKE) report
	$(MAKE) down
```

`make all` is deliberately local-only: on the cloud path the middle three targets run in a different shell on a different machine, so a single `make all` would be a documented command that does not work. CI runs the local `make all` with `SCALE=0.02 REPS=2 SUITE="R1 R6"` on every push, which is what keeps every command in the README true.

---

## 17. Run lifecycle, tagging, teardown

Two shells. **The workstation** runs `preflight / up / ingest / report / tag / down / verify-teardown / cost-actual`. **The bench host**, reached over SSM Session Manager inside `tmux`, runs `seed / verify / calibrate / plantime / bench / profile / sync`. Every target calls `scripts/assert-host.sh`, which checks for `/opt/db-lt/ON_BENCH_HOST` and exits naming the correct machine if you are in the wrong shell. The split exists because a 14-hour matrix must not die with a laptop's Wi-Fi.

**0. `make preflight`** — workstation, before spending anything. Any failure exits non-zero before a resource exists.

```
aws sts get-caller-identity --profile personal                      # account 475559502807
aws ec2 describe-instance-type-offerings --location-type availability-zone-id \
    --filters Name=instance-type,Values=r7i.4xlarge                 # available in use1-az4
aws service-quotas get-service-quota --service-code ec2 --quota-code L-1216C47A  # >= 16 vCPU of 32
aws rds describe-account-attributes                                 # DBInstances headroom >= 1
aws rds describe-db-engine-versions --engine postgres --engine-version 17.10   # still orderable
aws budgets describe-budgets                                        # the $250 guardrail exists
terraform -chdir=infra fmt -check && terraform -chdir=infra validate
make infra-drift-check                                              # MODULE.sha256 matches
git status --porcelain                                              # MUST be empty
scripts/plan-deadline.sh                                            # <= MAX_SESSION_MINUTES
```

**1. `make up WHERE=aws TIER=LC RUN_TAG=run1`** — mints `.run-id` (gitignored; every later target reads it and errors if absent), computes the deadline, applies, captures `terraform output -json` and the tfvars into `infra/runs/`, waits for SSM.

**2. Get on the box.**

```console
$ aws ssm start-session --profile personal --target "$(jq -r .instance_id.value infra/runs/*.outputs.json)"
$ sudo -iu ec2-user; tmux new -s run
$ git clone https://github.com/<user>/db-lt && cd db-lt && git checkout <sha>
```

**3. `make seed SCALE=1`** — applies migrations `0001`–`0003` to both tiers, generates the dataset **once** at `-seed 42`, binary-`COPY`s it into Tier L, applies `0004`–`0006`, `VACUUM (FREEZE, ANALYZE)`, builds `dblt_template`, then `pg_dump -Fc` → `/mnt/pgsnap/base.dump` → `pg_restore` into Tier C — so **both tiers hold data produced by one generation**, not two independent ones. Creates role `dblt_bench` on both with identical grants. Prewarms every relation and index with `pg_prewarm`. Stops the container and `cp -a /mnt/pgdata /mnt/pgbase` (the pristine byte-level copy). Writes `seed-manifest.json`, `seed_timings.json`, and the two-level-fold `seed-fingerprint.json`, asserted against `testdata/golden/seed-fingerprint.json` **on both tiers**. `report-generator` refuses any cross-tier chart if the two differ. That one file is what converts the repo's central claim from an assumption to a verified statement.

**4. `make calibrate`** — closed-loop capacity per `(suite, tier)` for the **slowest** variant → `infra/params/workload.json`, committed and hashed. `rate = 0.40 × min_over_variants(capacity)`, independently capped at `0.60 × R_max` where `R_max = MaxConns / (round_trips × rtt_p50 + server_exec_p50)`. This is the control that stops "GORM issues 4 round trips" becoming "GORM saturated a 16-connection pool" wearing the label "ORM overhead".

**5. `make plantime`** — the out-of-band planning-time pass (§15.5), once per tier, into `probe/plantime.json`.

**6. `make verify`** — the attestation gate. Writes `results/<run-id>/attest.json` with a named boolean per check. **`make bench` refuses to start unless it exists and every value is `true`.** Checks: EC2 AZ == RDS AZ · topology is 8 cores × 2 threads with `cpu0` siblings `0,8` · derived cpusets match `env.json` · NUMA nodes == 1 · running AMI == `runs/<run-id>.tfvars` · container platform digest == pinned · `pg_settings` diff (both tiers) ⊆ `unmatchable.txt` · `pending_restart` count == 0 · `pg_database_size('dblt')` ≤ 3 GiB both tiers · `last_analyze IS NOT NULL` for every table · `pg_test_timing` < 50 ns/loop · clocksource == `tsc` · `chronyc tracking` offset < 1 ms, no recent step · `ip link` MTU == 9001 · `tcp_slow_start_after_idle == 0` · THP `never` · swap empty · ENA allowance counters recorded as baseline · all nine variant slots byte-identical on `testdata/golden` · golden stability across three planner configurations · plan-shape equivalence across tiers and variants · `FieldDescription` name lists identical across all seven · driver startup parameters captured per variant · `rolsuper = false` for `dblt_bench` both tiers · row counts == `seed-manifest.json` · `sql.Drivers()` contains only `pgx`.

**7. `make bench`** — the A/A block runs automatically (`SKIP_AA=1` exists only for CI smoke runs, and the guard immediately after it means a real matrix can never be written without a floor). `dblt-budget` refuses to start when the projection exceeds the computed deadline. Every completed cell appends a journal line (§12.6).

**8. `make profile`** — reduced label set, `REPS=3`, `-out /dev/null`.

**9. `make sync`** (bench host) → **`make ingest`** (workstation).

```make
sync:
	scripts/assert-host.sh bench
	aws s3 sync results/$(RUN_ID)  s3://db-lt-artifacts-$$ACCT/$(RUN_ID)/results/  --only-show-errors
	aws s3 sync profiles/$(RUN_ID) s3://db-lt-artifacts-$$ACCT/$(RUN_ID)/profiles/ --only-show-errors
	aws s3api head-object --bucket db-lt-artifacts-$$ACCT \
	  --key $(RUN_ID)/results/env.L.json > /dev/null
```

Via S3 rather than SCP because the box has no inbound port, SSM file transfer is awkward for thousands of files, and S3 gives an immutable second copy that survives an accidental early `terraform destroy`. **Artifacts are pushed before anything is destroyed**, and `make down` will not run until they are (below).

**10. `make report`** — workstation, offline.

**11. `make tag` — the `git_dirty` gate.** The subtlety, spelled out because it is easy to get backwards: `git_dirty` is captured by `cmd/dblt-bench` **at bench start**, describing the tree that produced the numbers. It is *normal* for the tree to be dirty at tag time — the results were just written.

```make
tag:
	jq -e '.git_dirty == false' results/$(RUN_ID)/env.L.json > /dev/null || {
	  echo "REFUSING: the tree was dirty when the run started. Unpublishable."
	  jq -r '.git_dirty_files[]' results/$(RUN_ID)/env.L.json
	  exit 1
	}
	jq -e 'to_entries|map(select(.value==false))|length==0' \
	   results/$(RUN_ID)/attest.json > /dev/null
	test -s reports/noise-floor.md
	test "$$(jq -r .git_commit results/$(RUN_ID)/env.L.json)" = "$$(git rev-parse HEAD~0^{commit})" \
	  || test -n "$$ALLOW_COMMIT_DRIFT"
	git add results/$(RUN_ID) profiles/$(RUN_ID) reports charts \
	        infra/runs/$(RUN_ID).tfvars infra/runs/$(RUN_ID).outputs.json README.md
	git commit -m "results($(RUN_ID)): $$(jq -r .headline reports/index.json)"
	git tag -a "db-lt/$$(date -u +%Y-%m-%d)-$${RUN_TAG:-run1}" \
	  -m "$$(scripts/tag-message.sh $(RUN_ID))"
	git push origin HEAD --follow-tags
```

`scripts/tag-message.sh` emits the machine and the headline result: instance types, AMI ID, container platform digest, engine version, `dataset_id`, cell count, and the one-line finding.

**12. `make down`** — refuses until artifacts are durable:

```
scripts/guard-artifacts-committed.sh <run-id>
  exits non-zero unless BOTH are true:
    git log -1 --oneline -- results/<run-id>        is non-empty
    aws s3api head-object …/<run-id>/results/env.L.json  succeeds
```

`force_destroy = true` on the artifacts bucket is safe **only** because of that guard: the bucket is the second copy, never the only one.

**13. `make verify-teardown` — proving nothing is still billing.** Exits non-zero and prints every survivor. Each query is here because the corresponding resource is a real way to keep paying after a "successful" destroy:

```
aws ec2 describe-instances    --filters Name=tag:Project,Values=db-lt \
      Name=instance-state-name,Values=pending,running,stopping,stopped
aws ec2 describe-volumes      --filters Name=tag:Project,Values=db-lt
aws ec2 describe-snapshots    --owner-ids self --filters Name=tag:Project,Values=db-lt
aws ec2 describe-addresses    --filters Name=tag:Project,Values=db-lt
aws ec2 describe-nat-gateways --filter  Name=tag:Project,Values=db-lt
aws ec2 describe-vpc-endpoints --filters Name=tag:Project,Values=db-lt
aws rds describe-db-instances --query "DBInstances[?starts_with(DBInstanceIdentifier,'db-lt')]"
aws rds describe-db-snapshots --snapshot-type manual      # a stray final snapshot bills forever
aws rds describe-db-snapshots --snapshot-type automated   # retention 0 should mean none
aws secretsmanager list-secrets --include-planned-deletion  # PendingDeletion STILL BILLS $0.40/mo
aws logs describe-log-groups --log-group-name-prefix /aws/rds/instance/db-lt
aws cloudwatch describe-alarms --alarm-name-prefix db-lt
aws s3api list-buckets --query "Buckets[?starts_with(Name,'db-lt-artifacts')]"
terraform -chdir=infra state list                          # must be empty
```

Named gotchas, each the reason for one line above: automated backups survive instance deletion when retention > 0 (we set 0); a final snapshot bills indefinitely (we `skip_final_snapshot`); Enhanced Monitoring and Performance Insights leave CloudWatch log groups that bill for storage; a Secrets Manager secret in `PendingDeletion` still costs $0.40/month, which is why deletion is forced. **The only proof that actually proves it is `make cost-actual` ≥48 h later**, which must show $0.00 for `Project = db-lt` on the day after teardown — and it is on the publication checklist. The tfstate bucket is *not* destroyed by `make down`; `make nuke-state` exists and is documented as the last thing you ever run.

### Partial failure and resumption — no case reseeds

| Failure | What happens | Resume |
|---|---|---|
| Cell returns DB errors / `statement_timeout` | The result file **is still written** with `errors: N`. Cell is `ok` | Nothing; the errors are data |
| Bench process crashes or is OOM-killed | No journal line | `make bench` — only that cell reruns |
| Postgres container down (`restart: "no"`) | Per-cell health check aborts the run loudly | Fix, then `make bench` resumes from the journal |
| A post-cell gate fires (`temp_files`, `oom_kill`, ENA allowance, checkpoint, `plan_mixed`, `cache_miss`, `network_drift`) | Cell written with `status:"invalid"` and the reason | Auto-retried at the end of the current rep, ≤2 attempts; then `make bench FORCE_INVALID=1` |
| RDS host replacement / restart | `pg_postmaster_start_time()` compared per cell; **every cell since the last matching value is marked invalid** | Those cells rerun |
| Deadline stops the instance mid-run | pgdata and `/mnt/pgbase` survive (separate volume, `shutdown_behavior = "stop"`) | `make resume-box` starts it, waits for SSM, and mints a **new run-id** with `resumed_from` — a stop/start relocates the instance to a different physical host, so it is no longer the same machine, and `report-generator` refuses to merge across run-ids. Only within-boot resumption reuses a run-id |
| `terraform apply` fails midway | State is consistent | Rerun `make up`; it converges |
| Budget projection exceeds the deadline | `make bench` refuses to start | Reduce the axis file, or `make extend MINUTES=N` first |

---

## 18. Report generator and charts

### 18.1 Package structure

```
cmd/report-generator/main.go        flags, exit codes, wiring. ~120 lines, no logic.
internal/report/load.go             fs.FS -> RunSet. Validation, magnitude asserts, zstd decode.
internal/report/model.go            RunSet -> Model. The intermediate model.
internal/report/stat.go             Summarize, MedianOfReps, BCaCI, PairedDelta, MeanSubtraction.
internal/report/noise.go            A/A -> NoiseFloor + Hull; Annotate.
internal/report/decompose.go        the mean-based partition, T7b interaction, auto-demotion.
internal/report/subtractions.go     the three labelling rules; refuses illegal rows.
internal/report/table.go            Table type + one func per table (T1..T15).
internal/report/markdown.go         Table -> GFM; Stamp headers; report.md assembly.
internal/report/csv.go              Table -> reports/tables/<slug>.csv; chart data -> charts/data/.
internal/report/chart.go            Model -> []chartkit.Spec (the eight charts).
internal/report/readme.go           the delimited generated headline block in README.md.
internal/report/prereg.go           PREREGISTRATION.md -> reports/prereg-scorecard.md, mechanically.
internal/report/manifest.go         reports/index.json {path, sha256, stamp} for every file.
internal/report/report_test.go      golden test against internal/report/testdata/run-fixture/.
internal/chartkit/                  the copyable style package (§18.4).
```

`internal/report` imports stdlib, `github.com/klauspost/compress/zstd`, and `internal/chartkit`. **Nothing else.** `TestNoAmbientNondeterminism` parses the package AST and fails on `time.Now`, any `rand` without an explicit seed, `os.Getenv`, and any import outside the allowlist. Exit codes: `0` ok · `1` `-check` found a diff · `2` bad flags · `3` malformed or incomplete results · `4` sanity assertion failed.

### 18.2 `reports/report.md` — section order

1. Stamp, headline (three sentences), hero chart, tag permalink.
2. What was measured — T1 labels, T2 suites, T3 tiers and rigs.
3. **Adversarial configuration** (T14), verbatim from `docs/ADVERSARIAL.md` front matter, before any number.
4. **The noise floor** (T4) — before any finding, per rule 2. Three blocks: `within_window`, `within_session`, `cross_session`.
5. **Pool equivalence** (T5) — the proof table, before any latency number.
6. Correctness gate (T6) — golden hashes and `sink_fold` per label.
7. Latency by label, Tier L (T7), one block per suite.
8. **Decomposition** (T8a additive/means, T8b descriptive/p50, T8c interaction).
9. **Statements per operation** (T9) — the N+1 evidence, with the shared-SQL disclosure.
10. Allocations and GC (T10).
11. Offered rate and `kept_up` (T11).
12. **Tier L vs Tier C** (T12) — the punchline.
13. The ladder v0→v4 (T13).
14. Errors and exclusions (T15) + `reports/tainted.md`, `reports/excluded.md`.
15. **Pre-registration scorecard** — SUPPORTED / REFUTED / INCONCLUSIVE, computed, no human verdicts.
16. Provenance — both `env.json` rendered, digests, AMI, pool configs verbatim, `estimated_cost_usd`, `pg_settings_diff.txt`.

### 18.3 The exact tables

**T4 — A/A noise floor.** Source of every annotation in the document.

| Tier | Suite | Rate | Config point | A p50 | A′ p50 | Δp50 | Δp50 95% CI | Δmean | Δmean 95% CI | Δp99 | Δp99 95% CI | **Floor p50** | **Floor mean** | **Floor p99** | Pair |
|---|---|---:|---|---:|---:|---:|---|---:|---|---:|---|---:|---:|---:|---|
| L | R6 | 800 | base | 84.1 µs | 84.7 µs | +0.6 | [−1.1, +2.4] | +0.9 | [−1.4, +3.1] | +3.9 | [−6.2, +14.0] | **2.4 µs** | **3.1 µs** | **14.0 µs** | `aa-pgx` |
| L | R6 | 800 | base | 118.2 µs | 119.9 µs | +1.7 | [−2.9, +6.8] | … | | +11.4 | [−9.1, +31.2] | **6.8 µs** | | **31.2 µs** | `aa-gorm` |

Two pairs per coordinate, always: `gorm-builder`'s run-to-run scatter is not `pgx-raw`'s, and gating a GORM finding on a pgx floor makes sub-floor differences look like findings. `FloorPct = max(PointDeltaPct, CIHiPct, PositionPct, PacerFloorPct, TransitFloorPct)` — the CI upper bound rather than the point delta, because the point delta of two identical things is an unbiased estimate of zero and would under-report the floor exactly when the sample is small.

Annotation, implemented in `noise.go` and applied to **every** delta cell in the document:

```go
func (nf NoiseFloor) Annotate(t Tier, suite string, rate int, cp ConfigPoint,
                              stat string, d Delta) Annotated
// |d.Point| <= floor  -> renders "— (below noise: floor = 2.4 µs, delta CI = [−1.1, +2.4]) †"
// CI straddles zero   -> suffix " ‡"
// no floor at this coordinate -> ERROR, refuse to render (never a silent omission)
```

A bare "below noise" is not enough; both quantities appear. CSV carries `below_noise_floor` and `ci_straddles_zero` as boolean columns so nobody has to parse a dagger. **The floor is never borrowed** across suite, tier, rate or config point:

```go
if f.Floor == nil {
    return fmt.Errorf("finding %s vs %s on %s/%s@%g/%s has no A/A floor measured at its "+
        "own coordinate; refusing to render", f.A, f.B, f.Tier, f.Suite, f.Rate, f.ConfigPoint)
}
```

**T5 — Pool equivalence.** Nine rows, one column per knob, all identical across the seven, plus the observed `ServerBackends` column from the barrier's distinct `pg_backend_pid()` list. **This table is the first table in the report, before any latency number, and it also goes in the README.** It is the proof, and it costs nothing to print.

**T8a — the subtraction table (additive, per-rep paired means).**

| Layer | Isolated by | Δmean | 95% CI | % of `gorm-builder` total | Tail share | Below floor? |
|---|---|---:|---|---:|---:|---|
| network + protocol floor | `Z0` p50 (bare `pgconn`, simple protocol, harness's own connection) | 26.1 µs | [25.8, 26.4] | 22% | — | — |
| server execution | `pg_stat_statements.total_exec_time/calls`, R6's shape set | 14.2 µs | [13.9, 14.6] | 12% | — | — |
| server planning (out-of-band upper bound) | `probe/plantime.json` | 0.4 µs | — | 0.3% | — | — |
| pgx client encode/decode/scan | `pgx-raw` − floor − server | measured | | | | |
| generated scan + typed mapping | `sqlc-pgxpool` − `pgx-raw` | measured | | | | |
| `database/sql` call overhead | `sqlc-stdlib` − `sqlc-pgxpool` | measured | | | | |
| reflective row mapping | `sqlx-stdlib` − `sqlc-stdlib` | measured | | | | |
| ORM scan + callbacks (identical SQL) | `gorm-raw` − `sqlx-stdlib` | measured | | | | |
| Preload assembly − hand assembly | `gorm-builder` − `gorm-raw[builder-sql]` | measured | | | | |
| cost of the SQL GORM chose (4 RTs vs 1) | `gorm-raw[builder-sql]` − `gorm-raw` | measured | | | | |
| **Σ layers** | | | | 100% | | |
| **measured `gorm-builder` mean** | | | | | | |
| **residual** | | **0.0 µs, exactly, per rep** | | | | |

Generated caption: *"This is a partition, not a hypothesis: computed on per-repetition arithmetic means and paired by repetition, the terms sum to the measured total exactly. The additivity **assumption** — that a layer's cost does not depend on which other layers are present — is what T8c tests."*

Three labelling rules, enforced by `subtractions.go` and not by an editor:

1. **Any subtraction whose two sides have different captured SQL shapes is refused**, unless SQL difference is the stated subject — only the last two rows and the R6 suite are on the allow-list, and the generator reads the committed shape-hash files to decide.
2. **Any difference smaller than the A/A floor renders as the two-quantity form above, never as a number.**
3. **`gorm-raw` is not a baseline.** Any sentence of the form "GORM costs X" must name the two labels subtracted. `gorm-raw − pgx-raw` crosses two layers at once and appears in the appendix with an explicit *not attributable* marker. `bun` is excluded from the chain entirely — its design does not differ from a neighbour by exactly one layer, and including it would be arithmetic theatre.

**T8b** is the same chain on p50, printed beside it, labelled **descriptive only**, with the generated caption: *"Percentiles are not additive. Any nonzero residual in this table is median non-additivity, not evidence of layer interaction; see T8a for the additive partition and T8c for the interaction test."*

**T9 — statements per operation.**

| Suite | Label | stmts/op | round trips/op | distinct shapes | rows/op | × vs `pgx-raw` | exec mode | prepared | source |
|---|---|---:|---:|---:|---:|---:|---|---|---|
| R6 | `pgx-raw` | 1.00 | 1.00 | 1 | 5.00 | 1.00× | cache_statement | yes | server shape query |
| R6 | `bun` | 2.00 | 2.00 | 2 | 5.00 | 2.00× | cache_statement | yes | server shape query |
| R6 | `gorm-builder` | **4.00** | **4.00** | 4 | 5.00 | **4.00×** | cache_statement | yes | server shape query |

Every value is `statements_total ÷ count`, derived, never hardcoded. `rows/op` sits beside `stmts/op` deliberately: it is the column that pre-empts "you compared different work", and a `rows_returned_total` mismatch above 0.5% fails the run. A collapsible `<details>` block lists the normalised SQL text of every shape — that block is what converts "N+1 as a rumour" into "counted", and it also proves the other direction, via the auto-generated shared-SQL disclosure:

> *In R2, labels {`pgx-raw`, `sqlx-stdlib`, `gorm-raw`} issued identical SQL (shape `a91c4f20e8d1`, 1 call/op). The delta between them is scan and mapping cost only.*

No human writes that sentence; the generator groups labels by observed shape multiset per suite and emits it.

**T12 — Tier L vs Tier C.**

| Suite | Tier | Network floor (`Z0` p50) | Best label p50 | Worst label p50 | Spread | Spread ÷ floor | A/A floor | Transit floor | **Verdict** |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| R6 | L | 0.026 ms | 0.084 ms | 0.261 ms | 0.177 ms | 6.8× | 0.007 ms | — | **visible** |
| R6 | C | 0.413 ms | 0.451 ms | 0.512 ms | 0.061 ms | 0.15× | 0.031 ms | 0.053 ms | **invisible — below the effective floor** |

`Verdict` is computed: `invisible` when the cross-label spread ≤ `max(AA floor, transit floor)`; `visible` otherwise; `partly visible` when the spread exceeds the floor but is under 20% of the network floor. **No hand-written verdicts exist anywhere in `reports/`.**

T1–T3, T6, T7, T10, T11, T13, T14, T15 follow the same pattern: every number derived, every delta annotated, every table also a CSV at `reports/tables/<slug>.csv`.

### 18.4 `internal/chartkit` — the copyable style

```
internal/chartkit/
  VERSION                 "chartkit v1"
  README.md               "Copy this directory verbatim into every program repo. Do not fork per-repo."
  palette.md              the values below + the validator command that proved them
  theme.light.json        Vega config for the GitHub light surface #FFFFFF
  theme.dark.json         Vega config for the GitHub dark surface #0D1117
  theme.print.json        greyscale-safe: ordinal blue ramp + shape + dash, no categorical hues
  spec.go                 type Spec struct{ Name, Title, Alt string; VL map[string]any }
  build.go                LogLatencyAxis(), CountAxis(), FractionAxis(), FacetRow(), CIErrorBar(),
                          FloorBand(), KeptUpOverlay(), DirectLabels()
  palette_test.go         runs the same six checks the validator runs, in Go, over the theme files
```

`make chartkit-check` diffs `internal/chartkit/` against the canonical copy and fails on drift. That is how "one style across all repos" stays true after the third repo.

**Specs contain zero hex colours.** All colour lives in the three theme configs; the generator emits one `.vl.json` per chart and the renderer produces `<name>.light.svg`, `<name>.dark.svg` and `<name>.print.svg` from it.

**Two colour roles, not one — and this is the correction to the earlier chartkit draft.** A single-hue luminance ramp used as a categorical scale fails the categorical checks outright (validated: lightness band FAIL, chroma floor FAIL — five stops of one hue read as grey to a full-colour reader). So:

*`range.category` — identity (label, tier, driver family).* The validated eight-hue reference palette, first five slots, assigned **in fixed order, never cycled**:

| Slot | Hue | Light (on `#FFFFFF`) | Dark (on `#0D1117`) |
|---|---|---|---|
| 1 | blue | `#2a78d6` | `#3987e5` |
| 2 | orange | `#eb6834` | `#d95926` |
| 3 | aqua | `#1baf7a` | `#199e70` |
| 4 | yellow | `#eda100` | `#c98500` |
| 5 | magenta | `#e87ba4` | `#d55181` |

Validated against the actual GitHub surfaces, not the library defaults:

```console
$ node scripts/validate_palette.js "#2a78d6,#eb6834,#1baf7a,#eda100,#e87ba4" --mode light --surface "#ffffff"
  [PASS] Lightness band  [PASS] Chroma floor
  [PASS] CVD separation      worst adjacent #eda100↔#1baf7a ΔE 9.1 (protan)
  [PASS] Normal-vision floor worst adjacent #e87ba4↔#eda100 ΔE 19.6
  [WARN] Contrast vs surface below 3:1: #1baf7a 2.82, #eda100 2.17, #e87ba4 2.69
$ node scripts/validate_palette.js "#3987e5,#d95926,#199e70,#c98500,#d55181" --mode dark --surface "#0d1117"
  ALL CHECKS PASS   (worst adjacent CVD ΔE 8.4, normal-vision 19.3, all >= 3:1)
```

The light-mode contrast WARN is **not dismissable**: it obligates relief, and the relief is already mandatory here — every series carries a direct end-of-line label and every chart has a CSV twin at `reports/tables/`.

*`range.ordinal` — genuinely ordered dimensions only* (waterfall layer index, pool size, memory ceiling, rung `v0..v4`). A single-hue blue ramp, luminance-monotone, capped at four steps so the light end clears 2:1 against the surface: light `#86b6ef, #3987e5, #1c5cab, #0d366b`; dark `#cde2fb, #86b6ef, #3987e5, #184f95`. Both pass all four ordinal checks against `#FFFFFF` / `#0D1117`.

*Status, reserved, never a series colour:* good `#0ca30c`, warning `#fab219`, serious `#ec835a`, critical `#d03b3b`. `kept_up=false`, `gc_limiter_fired`, the T8c interaction bar and above-floor callouts use **critical**, always with an icon and a label — never colour alone.

*Neutrals:* grid light `#e1e0d9` / dark `#2c2c2a`; text light `#0b0b0b` / dark `#ffffff`; muted `#898781` both; baseline light `#c3c2b7` / dark `#383835`.

**Greyscale survival, which the categorical palette does not provide on its own.** `BENCHMARK-STANDARD` §11 requires it, and the honest mechanism is secondary encoding plus a third theme, not a compromised palette:

1. Every categorical series binds **shape** (`circle, square, triangle-up, diamond, cross`) and **stroke-dash** (`[], [6,3], [2,2], [8,3,2,3], [1,3]`) to the *same field* as colour, in the same fixed order.
2. **Series are capped at ≤4 per facet.** Charts with seven labels facet by driver family (pgx / `database/sql` / ORM) rather than adding a sixth and seventh hue.
3. Direct end-of-line labels on every series in every line chart.
4. `theme.print.json` renders the *same spec* with `range.category` replaced by the four-step ordinal blue ramp plus the hatch texture at 45°/135° for the fifth. Every chart commits `.print.svg` alongside `.light.svg` and `.dark.svg`, and `docs/CHARTS.md` says which to use where.
5. Tier is *never* colour-only: Tier L is a filled circle, Tier C a square with a 45° hatch, in every chart where both appear.

**Axis treatment** (one, verbatim in all three themes): horizontal gridlines only; y-title unrotated at top-left (`titleAngle: 0, titleAlign: "left", titleX: 0, titleY: -10`); `labelFontSize: 11`, `titleFontSize: 12`; latency axes `{"type":"log","base":10}` with explicit `values` and the title suffixed `(log scale)`; fractions, counts and statements-per-op linear from zero. **Never a dual axis** — two measures of different scale become two charts or small multiples.

**Legend** (one position, verbatim): `{"orient":"top","direction":"horizontal","legendX":0,"title":null,"offset":6,"labelFontSize":11,"symbolSize":90,"symbolStrokeWidth":1.5}`. Present whenever there are ≥2 series; absent for one (the title names it).

**Determinism**: `"config": {"font": "DejaVu Sans"}`; rendering inside the digest-pinned `node:22.11.0-bookworm-slim@sha256:…` container with `fonts-dejavu-core` baked in, so text-metric layout is byte-identical everywhere; `scripts/svg-normalize.mjs` strips the Vega version comment and rewrites `clip-N` and gradient ids to a stable hash of their content; SVG `font-family` emitted as `"DejaVu Sans", "Bitstream Vera Sans", sans-serif`. No timestamps, no random ids — so a regeneration with unchanged data produces an empty `git diff`.

### 18.5 The eight charts

**1. `hero` — HERO. "3× on loopback, invisible over the network."**
Bar with `errorbar` overlay. Row-facet = tier (L above, C below, shared x). y = label, sorted by Tier L mean, **sort order fixed across facets**. x = p50 latency, log₁₀. A `rule` per facet at that tier's `Z0` p50, labelled "network floor". Suite fixed to R6. Bars below the tier's effective floor are drawn with a hatch and annotated.
*Alt:* "Median latency for seven Go Postgres access layers on one four-table join. On loopback the bars span 84 to 261 microseconds — GORM's builder is about three times raw pgx. Against RDS in the same availability zone every bar sits between 0.45 and 0.51 milliseconds, on top of a 0.41 millisecond network floor, and the seven are indistinguishable."
*Why this and not p99-vs-rate:* §9 nominates the rate chart as the default hero, and `latency-shape` is the more beautiful image — but this repo's thesis is a *comparison of comparisons*, and only this chart states both halves without a paragraph of setup. A hero gets three seconds.

**2. `gc-knee` — HERO for §9.** As specified in §12.7.

**3. `gc-cpu-fraction` — the mechanism.** As specified in §12.7.

**4. `latency-shape` — the raw sample shape, not three numbers.**
Row-facet per label, height 34 each, shared x; column-facet = pool config (`lib-default` | `pinned`). Layer 1: `area` over log-spaced latency bins (density, `interpolate: "monotone"`) — a ridgeline. Layer 2: `tick` marks of a seeded 1-in-500 subsample of the raw array at `opacity: 0.12`, so the reader sees actual points. Layer 3: `rule` at p50 and p99 with small labels. Tier L, suite R1.
*Alt:* "Latency distributions for each access layer, drawn from the raw sample arrays. At library-default connection-pool settings, GORM's distribution has two humps — one near 90 microseconds and a second near 900. With the pool pinned, the second hump disappears and the distribution is single-peaked, like every other layer."
*Finding: the bimodality is the unpinned pool made visible* — the second mode is connection establishment under `MaxIdleConns=2`. The most persuasive image in the repo, and the one the post's section 4 is built on.

**5. `tier-paired` — the network floor swallows the difference.**
Dumbbell: row per label, column-facet per suite. `rule` from Tier L p50 to Tier C p50; filled circle at Tier L, hatched square at Tier C. A translucent band spanning Tier C's `Z0` p50→session-p99 sits behind every row. x log₁₀.
*Alt:* "Each access layer's median latency on loopback joined by a line to the same layer's median against RDS. Every line is roughly the same length, about 0.37 milliseconds, and every Tier C endpoint falls inside the shaded band that marks the measured network round trip."

**6. `statements-per-op` — the N+1 bar.**
Horizontal bar, y = suite, colour = driver family, `yOffset` grouping, `text` layer with the exact value, x linear from 0, `rule` at 1.0 labelled "one statement per operation".
*Alt:* "Statements issued per operation, by suite. Every access layer issues exactly one statement everywhere except the nested-object suite, where GORM's Preload issues four and Bun's relation loading issues two, against one for the hand-written lateral json_agg query. The count does not grow with the number of items returned."
*Finding: it is a constant round-trip multiplier, not N+1, and it is confined to one suite out of twelve.*

**7. `decomposition-waterfall` — where the microseconds go.**
Waterfall on the **mean-based** partition: `bar` with `y`/`y2` from running cumulative sums, x = ordered layer, colour = the four-step ordinal ramp, `errorbar` on each step, `text` labels of each Δ. The T8c **interaction** bar (not the identically-zero partition residual) is drawn in the critical status colour with an icon.
*Alt:* "A waterfall from the 26-microsecond loopback protocol floor up to GORM's 118-microsecond mean on one four-table join. Server execution adds 14 microseconds, pgx's own encode and scan 44, the database/sql layer 5.4, reflective mapping 3.0, GORM's scan and callbacks 6.7, Preload's assembly 4.9, and the three extra round trips GORM chose 14.0. A separate interaction test finds 1.7 microseconds of non-additivity against a 3.1 microsecond noise floor."

**8. `ladder` — the one change that bought the speedup.**
Line + point, x = rung `v0..v4` (ordinal), y = p99 log₁₀, one line for the pgx side and one for the GORM side, `errorband` for the CI, `text` annotations naming each rung's single change.
*Alt:* "p99 latency across five tuning rungs. The GORM line drops sharply from rung zero to rung one — the only change is pinning both connection pools identically — and then moves little. The pgx line is nearly flat throughout."

---

## 19. README, docs/, CI

### 19.1 `README.md` — the actual first three lines

```markdown
# db-lt — what a Go ORM actually costs

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/hero.dark.svg">
  <img alt="Median latency for seven Go Postgres access layers on one four-table join. On loopback the bars span 84 to 261 microseconds; against RDS in the same availability zone every bar sits between 0.45 and 0.51 milliseconds on top of a 0.41 millisecond network floor, and the seven are indistinguishable." src="charts/hero.light.svg">
</picture>

<!-- db-lt:headline:begin -->
**On loopback, GORM's query builder is 3.1× the p50 of raw `pgx` on a four-table join — and pinning
both connection pools to the same numbers, a one-file diff, removes 2.15× of that gap before a
single line of ORM code changes.**
**What survives pool pinning is 34 µs, split across five layers this repo measures separately, with
an interaction test that could have failed and didn't.**
**Against RDS in the same availability zone the entire seven-layer spread is 61 µs against a 413 µs
network floor and a 53 µs transit floor — below noise. The overhead that is 3× on loopback is not
resolvable at all over a real network, and that disagreement is the finding.**
<!-- db-lt:headline:end -->

```bash
make up && make verify && make bench && make report   # Tier L, Docker, ~35 min, $0
```
```

The block between the markers is written by `report-generator -readme` from `results/`; CI fails if it is stale. That is how the README's headline numbers cannot drift from the dataset.

**Outline:**

1. Title, hero, generated headline block, `make bench` (above).
2. **What this answers** — four questions in four lines; link to the post.
3. **Read the honest version first** — the seven adversarial choices, verbatim from `docs/ADVERSARIAL.md`, deliberately in the first third of the page.
4. **The pool-equivalence table** (T5) — nine knobs, seven labels, all identical, plus observed backend counts. The proof, above the findings.
5. **The variant / branch / tag table** — one row per `variants/<name>/`, one per `ladder/v0..v4` branch with its compare link, and the tag for the current published run.
6. **The findings** — six one-line findings each with its chart and a link to the report section, **including the refuted one and the pre-registration scorecard**.
7. **Reproduce this** — Tier L block (free, ~35 min), Tier C block (cost line, ~14 h), expected runtimes, `make down`, and the note that `shutdown` is armed regardless.
8. **The dataset** — what is in `results/`, how to read a `.lat.zst`, the `.json.gz` audit subset, speedscope links pinned to the tag, the before/after flamegraph pair.
9. **Methodology in one paragraph** + link to `docs/METHODOLOGY.md`; the sentence *"nine implementations, one golden fixture, byte-identical output."*
10. **Layout**, **Licences** (Apache-2.0 code, CC-BY-4.0 data), **Cite this**, **Prior art and who I disagree with**.

### 19.2 Every file under `docs/`

| File | Contents |
|---|---|
| `METHODOLOGY.md` | Trimmed `BENCHMARK-STANDARD`. **Cut** (with the reason in an HTML comment at the top, so the next repo's copy is easy): the header naming `srkyaganti@gmail.com` and `the private programme plan`; every mention of the other program repos and the "consistency is the branding" framing; §2's program-wide rationale → a 12-line map of this repo; §6's broker topology; §9's JSON-encoder examples; §14's "derived from verified defects in the existing private harnesses" → "each of these has bitten a real harness"; §17's three open decisions, all resolved here and stated as decisions. **Added** (~40%): the 13-suite catalogue with per-suite op counts, workers, parameter ranges and mutation status; the pool matrix at every rung; the statement-counting mechanism and its measured overhead; the statistics definitions from §14.5, normatively; the A/A protocol and floor propagation; `Z0` as the network-floor definition and the exact subtraction it anchors; golden-fixture canonicalisation; Tier C specifics and why not Aurora, not Serverless, not RDS Proxy; the mean-vs-percentile additivity rule. |
| `PREREGISTRATION.md` | YAML front matter of claims, predictions, falsifiers and suites; annotated-tagged `db-lt/prereg-<date>` **before the first cloud run**. |
| `RISKS.md` | §20 of this plan, R1–R58, published. |
| `FAIRNESS.md` | Why all nine slots speak pgx; why `lib/pq`, `pgdriver` and `go-pg` are excluded; that GORM inherits pgx's statement cache by default, in the first paragraph. |
| `ADVERSARIAL.md` | YAML front matter listing every deliberately-adversarial configuration; `verify:adversarial` asserts every key corresponds to a value actually present in `env.json`, and v

| `ADVERSARIAL.md` | YAML front matter listing every deliberately-adversarial configuration; `verify:adversarial` asserts every key corresponds to a value actually present in `env.json`, **and the reverse** — a config the author changed but did not declare fails the build. `report-generator` renders the list verbatim as §3 of `reports/report.md`, before any number. |
| `DATATYPES.md` | One section per column family, each ending in a one-line justification and a "what changes if you pick the other thing" line: money as `BIGINT` minor units, `SMALLINT` enums with `0 = unspecified`, `TEXT` + named `CHECK`, `TIMESTAMPTZ` everywhere, one `TEXT[]` column, two `JSONB` sizes, the `NUMERIC` quarantine, and UUID keys declared out of scope. |
| `DECOMPOSITION.md` | (1) the claim; (2) the chain, and why each adjacent pair differs by exactly one layer, with the `diff` between the two variant directories as evidence; (3) the four threats — different SQL text between neighbours, exec-mode differences, per-variant inlining, pool state carrying across a pair — and how each is controlled; (4) **why the table is computed on means and not percentiles**; (5) the interaction test as the falsification criterion and the automatic demotion rule; (6) why `bun` is outside the chain; (7) what would make me abandon the decomposition entirely. |
| `TIERS.md` | The two rigs; the cross-tier control from §15.2 in full, including the twelve unmatchable rows with the direction of bias named for each; the committed `pg_settings_diff.txt`; the `tierl-notls` and `tierl-noseccomp` control-cell numbers. |
| `POOLING.md` | The thesis in long form: pool defaults across `pgxpool`, `database/sql`, GORM and bun; why `MinConns` and `MaxIdleConns` are not the same concept; the prefill barrier and why a bare `ServerBackends == MaxConns` assertion fires at random; why there is no `pool_waits.p99`. |
| `VARIANTS.md` | Per-variant construction notes, the banned-API list for `pgx-raw`, the `gorm-raw[builder-sql]` replay grammar, what each slot isolates. |
| `LADDER.md` | The five rungs, the exact diff of each, what each bought, and the note that the *numbers* come from interleaved in-session cells while the branches exist for the diff link. |
| `RESULTS-SCHEMA.md` | `schema_version: 2` field by field; how to read a `.lat.zst`; the `dblt-samples` converter; the audit subset. |
| `CHARTS.md` | chartkit v1: the palette table and the validator command that proved it, axis and legend rules, the three themes, when to use `.print.svg`, how to re-render. |
| `REPRODUCE.md` | The long version of the README's reproduce section, both tiers, with expected runtimes, expected costs and expected output shapes. |
| `RUNBOOK.md` | §17 of this plan: the operator sequence, the failure/resume table, `make extend`, `make resume-box`, teardown verification. |
| `LIMITATIONS.md` | One numbered list, no hedging, each item ending in what it would take to remove it: one Postgres version and minor; one schema and one row distribution; a fully cache-resident dataset; read-heavy mix; `UNLOGGED` write scratch; no connection churn from an autoscaling app tier; no pgbouncer and no RDS Proxy; no cross-AZ or cross-region tier; a single client host, so no fan-in effects; UUID keys not tested; p99.9 not reported anywhere because no cell has 100,000 samples; Go 1.26 only; `us-east-1` only; `kept_up=false` cells excluded from percentile claims and listed by name. |
| `RETENTION.md` | What is committed, what is regenerable, the pruning rule (an explicit `chore(results): prune <run-id> — superseded by <run-id>` commit, never a silent rewrite, never `git filter-repo`), and the `db-lt-data` submodule escape hatch if the dataset passes ~500 MB. |
| `design/00-BUILD-PLAN.md` … `design/06-adversarial.md` | The seven planning documents, committed verbatim (§21 Phase 0). |
| `images/` | `flame-*.png`, `trace-*.png`, and the two before/after pairs. |

### 19.3 CI — three workflows

Runners pinned to `ubuntu-24.04`. Every third-party action pinned by commit SHA. `permissions: contents: read` at the top of each file. `concurrency: {group: ${{github.workflow}}-${{github.ref}}, cancel-in-progress: true}`. Go from `go-version-file: go.mod`.

**`ci.yml`** — the five `BENCHMARK-STANDARD` §13 checks plus the two additions:

```yaml
name: ci
on: [push, pull_request]
jobs:
  build:                                   # §13.1, §13.2, + go mod tidy diff, + hygiene
    steps:
      - run: go build ./...
      - run: go vet ./...                  # clean, no exceptions
      - run: go mod tidy && git diff --exit-code -- go.mod go.sum
      - run: gofmt -l . > /tmp/f; test ! -s /tmp/f || { cat /tmp/f; exit 1; }
      - run: ./scripts/check-no-binaries.sh
      - run: ./scripts/ci-no-thresholds.sh
      - run: ./scripts/check-tfvars-secret-free.sh
      - run: gitleaks detect --no-banner --redact

  race:                                    # §13.3
    steps: [{run: go test -race -count=1 ./...}]

  verify:                                  # §13.4 — the one that must never go red
    services:
      postgres:
        image: postgres@sha256:<the same digest Tier L uses>
        env: {POSTGRES_USER: dblt, POSTGRES_PASSWORD: dblt, POSTGRES_DB: dblt}
        options: >-
          --health-cmd "pg_isready -U dblt -d dblt" --health-interval 2s
          --health-timeout 2s --health-retries 30
        ports: ['5432:5432']
    steps:
      - run: make up WHERE=ci
      - run: make seed SCALE=0.02
      - run: make verify SCALE=0.02        # golden fixture, all nine slots byte-identical
      - run: ./bin/dblt-verify -poolcheck -all

  pipeline:                                # §13.5 — prove bench -> report end to end
    services: [ same postgres digest ]
    env: {RESULTS_DIR: ${{ runner.temp }}/results-ci}
    steps:
      - run: make seed SCALE=0.02
      - run: make bench SCALE=0.02 REPS=2 SUITE="R1 R6" SKIP_AA=1
      - run: make report RUNS=ci REPORTS_DIR=${{ runner.temp }}/reports
      - run: git status --porcelain > /tmp/s; test ! -s /tmp/s || { cat /tmp/s; exit 1; }

  docs:                                    # §14.19 — every documented command works
    steps: [{run: ./scripts/run-doc-commands.sh README.md docs/REPRODUCE.md docs/RUNBOOK.md}]
```

`scripts/run-doc-commands.sh` extracts every fenced ```` ```console ```` block from the named files and executes it inside the Tier L container. A block is skipped only with an explicit annotation, and the script **fails on any unannotated block it cannot run**:

| Annotation | Meaning | What CI does instead |
|---|---|---|
| *(none)* | must run | runs it |
| `ci:skip=needs-aws` | Terraform / RDS | `terraform fmt -check`, `terraform init -backend=false`, `terraform validate`, and `make -n <target>` |
| `ci:skip=needs-run-artifacts` | operates on a published run | asserts the referenced paths exist under `results/` |
| `ci:skip=<other>` | anything else | **fails** — only the two reasons above are accepted, and the count of skipped blocks is asserted against a committed number so exemptions cannot grow silently |

**Never gate on numbers.** Stated as a comment block at the top of `ci.yml` and enforced by `scripts/ci-no-thresholds.sh`, which fails if any workflow file mentions `p50|p99|latency|ns_per_op|throughput` in a comparison. A tripwire, not a policy document. Hosted runners are far too noisy for regression detection, and a red build from runner noise trains you to ignore CI. The gate is build, vet, race, correctness, and pipeline health.

**`determinism.yml`** — the regenerate-report-no-diff check, one job that does five things:

```yaml
name: determinism
on: [push, pull_request]
jobs:
  regenerate:
    steps:
      - uses: actions/checkout@<sha>       # full tree, results/ included
      - run: unshare -rn make report       # no network namespace at all
      - run: git diff --exit-code -- reports charts README.md
      - run: go run ./cmd/report-generator -check
      - run: sha256sum -c reports/index.sha256
      - run: git check-ignore -v results profiles && exit 1 || true
```

**This job has no Postgres service and no AWS credentials, which is the point.** A green run simultaneously proves: (1) `report-generator` is deterministic; (2) `results/` is committed and complete; (3) the committed reports, charts and README headline match the committed data; (4) a stranger can reproduce every published table and chart offline; (5) `results/` and `profiles/` are not gitignored. `unshare -rn` makes "no network" a kernel-enforced property rather than a claim.

**`links.yml`** (scheduled, weekly) — fetches every speedscope URL and every `raw.githubusercontent.com` sample link in `README.md`, `reports/report.md` and `docs/`, and asserts HTTP 200 with a permissive `access-control-allow-origin`. On failure it opens an issue; it never gates a push, because an external host's outage must not turn the build red.

---

## 20. Risk register (ranked, with controls)

Ranked by (probability it happens) × (damage if it ships), not by severity alone. The full R1–R58 register lives in `docs/RISKS.md`; this is the ranking and the top five expanded.

### The five most likely to sink the repo

**#1 — R52. The pre-announced N+1 claim is probably false, and the repo is being built by someone motivated to confirm it.**

*Manifestation.* `notes-on-performance.mdx:102` promises readers *"GORM's Preload generates N+1 queries — not as a rumor but as something you can see in the data."* GORM's `Preload` does **not** issue one query per row. It issues **one additional query per association level**, batching parent keys into `WHERE id = ANY($1)` / `IN (…)`. For `R6` with `Preload("Customer")`, `Preload("Items")` and `Preload("Items.Product")` the count is a **constant 4 statements per operation, invariant in the number of items returned**, against 1 for the lateral `json_agg` query. The N+1 pattern arises from `Preload` inside a loop, or from lazy access — neither of which this suite does. Building the benchmark to "show" N+1 therefore means either fabricating a loop and not saying so, or reporting 4 as though it were N. Every design decision quietly bends toward making the promised sentence true, and each such decision is individually defensible, which is exactly why the bias is invisible from the inside.

*Severity.* Invalidating as a claim; simultaneously **the highest-value negative result in the repo**. Shipping "look, N+1!" when the count is a constant 4 earns one comment from someone who has read GORM's `preload.go`, and the post dies with it — for the second time on the same blog.

*Control — pre-registration, and it is the cheapest control in the document.*

1. `docs/PREREGISTRATION.md` is committed and **annotated-tagged `db-lt/prereg-<date>` before the first cloud run**, with YAML front matter carrying the claim, a numeric prediction, and a falsifier:

```yaml
claims:
  - id: C4-nplus1
    quote: "GORM's Preload generates N+1 queries — not as a rumor but as something you can see in the data."
    source: "notes-on-performance.mdx:102"
    prediction: "gorm-builder R6 statements_per_op grows with items_per_order"
    falsifier:  "statements_per_op is constant in items_per_order"   # EXPECTED TO FIRE
    probe:      "R6 at ITEMS_PER_ORDER in {1, 3, 8}; slope of stmts/op vs items must be 0"
    suite: R6
    tier: L
```

2. `testdata/golden/stmtcounts.json` records the **exact expected statement count per (label, suite)** — `gorm-builder`/`R6` = 4 — and `verify:stmtcount` asserts equality in the correctness gate, before any prose exists. If GORM's count is not 4, the gate fails and the number in the post changes with it. About 40 lines.
3. A dedicated probe makes the invariance measurable rather than argued: `R6` is additionally run at `ITEMS_PER_ORDER ∈ {1, 3, 8}` and the report publishes the **slope of statements-per-op against items-per-order**, with its CI. A slope indistinguishable from zero is the refutation, stated as a number.
4. A second labelled suite, `R6b_PreloadInLoop`, demonstrates the configuration where N+1 *is* real, so the correction is instructive rather than merely a mea culpa.
5. `report-generator` reads the prereg file and emits `reports/prereg-scorecard.md` marking each claim SUPPORTED / REFUTED / INCONCLUSIVE **mechanically**, from the committed samples and the A/A floor. **No human writes a verdict.** The scorecard, including at least one REFUTED row, is reproduced in the README.
6. The post leads with the retraction: *"I promised you N+1. It isn't N+1. Here is what it actually is, and it is a more useful fact."* That is the same move the JSON post already made, and it is what makes this author's corrections credible rather than embarrassing.

*How the control is verified.* `verify:prereg` fails if the prereg tag's commit is not an ancestor of the run commit; if any claim lacks a `falsifier` and a named suite; or if `reports/prereg-scorecard.md` differs from a fresh regeneration. `determinism.yml` regenerates it on every push. The prereg tag being an *ancestor* is the mechanical proof that the prediction preceded the data.

**#2 — R24. Generic-vs-custom plan switching contaminating the prepared-statement rung.**

*Manifestation.* `plan_cache_mode=auto` builds a custom plan for the first five executions of a prepared statement, then switches to a generic plan — **per connection, per statement**. With a short warm-up, some of the 16 pooled connections cross the threshold inside the measured window and others do not: bimodal latency, attributed to the driver, on the one rung where Postgres changes the *plan* rather than the parse cost. It happens by default, and nothing else in the design catches it.

*Severity.* Invalidating for `ladder/v2` and for the `stmt_mode` axis.

*Control.* Warm-up phase 3 executes **every** statement, read and write, **eight times per connection** (8 > 5), with write executions inside a rolled-back transaction against the scratch tables — a rolled-back execution still increments `custom_plans`/`generic_plans`, so the decision settles. `plan_cache_mode` is also an explicit published axis (`auto` and `force_custom_plan`) with the difference reported as its own line item.

*Verified.* `guard.Plan` asserts, per window, that the `custom_plans` delta is **0** and the `generic_plans` delta equals `completed`; any window where a statement shows both `generic_plans > 0` and `custom_plans > 0` *within the window* is tainted `plan_mixed` and excluded from headlines with the count published. `internal/guard/plan_test.go` asserts the guard fires on a deliberately 3-execution warm-up — the guard is tested against the condition it exists for.

**#3 — R2 + R38 together. The pool/cache thesis is both the claim and the methodology hole.**

*Manifestation.* The post's argument is *"your ORM benchmark is measuring `MaxIdleConns=2`."* If db-lt itself leaves anything asymmetric on the pool or statement-cache axis, the argument is self-refuting. The specific asymmetry an expert looks for: **GORM runs on `pgx/v5/stdlib` and therefore already has pgx's per-connection statement cache**, so a naive "sqlc prepares, GORM doesn't" framing is factually wrong, not merely unfair. Where GORM actually loses is variable-arity SQL — `Preload` renders `IN ($1,…,$n)` with `n` varying per call, producing a new cache key every time, churn, and eventual eviction at pgx's 512-statement capacity, each eviction costing a `DEALLOCATE` round trip. That is a real, mechanistic finding; attributing it to "ORMs are slow" is the strawman.

*Severity.* Invalidating as framing; the strongest available finding if handled correctly.

*Control.* Caching is a **matrix axis, not a variant property**: `stmt_mode ∈ {exec, cache_statement, cache_describe}` on the shared pgx layer, every label at every value, plus GORM at `PrepareStmt ∈ {false, true}`. `stmt_mode` is a **required field** in every sample file and `report-generator` refuses to render any chart that mixes values of it. `docs/FAIRNESS.md` states in its first paragraph that GORM runs on pgx and inherits pgx's cache. Pool pinning is one literal, `pool.Pinned()`, taken by every variant's `Open`, with six knobs pinned rather than two.

*Verified.* `verify:poolcfg` opens all nine slots, reads back `pool.Config()` / `db.Stats()`, and asserts equality against `Pinned()`, hard-failing `os.Exit(2)` before any timing. In-run, the prefill barrier proves N *simultaneous* backends via `pg_backend_pid()` (the server's identity for the socket, which the client cannot fake); `DialCounter` runs in **both** passes and any `dials != MaxConns || closes != 0` sets `pool_churn: true`, excluding the label from every subtraction. `verify:stmtmode` asserts the full cross product exists and every sample carries the field.

**#4 — R58/R16. Budget overrun forcing a truncated run that gets published anyway.**

*Manifestation.* This is the failure the six reviewers found and it is arithmetic, not judgement: the "2–3 hour cloud window" was over by 2×–6×. At hour three, with a partial dataset and a `shutdown -h +90` timer already fired once, the pressure to publish `count=1000` in a 42 ms window with a quoted p99 is enormous — and that is precisely the defect already published once on this blog.

*Severity.* Invalidating, and it produces every other reproducibility defect downstream.

*Control.* Four mechanisms, all mechanical. (a) The deadline is **computed from the planned cell count** (§15.8), not a constant, with in-flight extension and a journal line for every extension. (b) `cmd/dblt-budget` projects wall clock from the axis file and the committed `workload.json` and **refuses to start** when the projection exceeds the deadline — discovering at minute 800 that the matrix needs 20 hours is the failure mode that actually happens. (c) The programme is split into nine separately-tagged runs of 4–14 h each (§12.4), so no single session carries more than one publishable artifact, and the cost of the split is $8.90 of idle RDS, not a scope reduction. (d) `make bench` **refuses to write to `results/<run-id>/`** unless `count_completed ≥ 10,000` aggregated per (label, suite), `reps ≥ 10`, and every window ≥ 10 s; short runs write to `results/short-<run-id>/`, which `report-generator` refuses to read with a hard error naming the directory.

*Verified.* CI runs `make bench SCALE=0.02 && make report` and asserts the generator errors with `refusing to publish from short run`. `verify:samplesize` runs over the committed dataset. On `SIGTERM` or budget exhaustion the orchestrator completes the **current repetition** and stops at a rep boundary, so the dataset is always a whole number of complete reps, and the equal-*n* gate (§12.6) drops a coordinate for *all* labels rather than leaving one short.

**#5 — R46. The two tiers not holding identical data.**

*Manifestation.* "Where the tiers disagree, the disagreement is the finding" is load-bearing for the entire repo, and it silently requires byte-identical rows on a Docker Postgres and an RDS instance. Wall-clock-dependent timestamps, a unique-value retry loop that draws a variable number of RNG values, `SERIAL` ordering, or `math/rand/v2`'s unfrozen derived methods each break it *invisibly*: Tier C just has slightly different data, slightly different statistics, slightly different plans, and part of the "finding" is that.

*Severity.* Invalidating for the central claim.

*Control.* The dataset is generated **once** and physically transferred (`pg_dump -Fc` → `pg_restore`), so the two tiers cannot diverge by construction; plus six determinism mechanisms in the generator — embedded corpus, `SeedEpoch` with `time.Now` banned by an AST test, constructed rather than retried unique values, **`rand.PCG.Uint64()` primitives only** with the bounded reduction, Zipf sampler and weighted pickers implemented in-repo, one stream per `(table, shard)` with shard boundaries fixed by row-id range, and arithmetic referential integrity.

*Verified.* The two-level `md5` fold per table into `seed-fingerprint.json`, asserted against `testdata/golden/seed-fingerprint.json` **at seed time on both tiers**, with the session GUCs (`TimeZone`, `DateStyle`, `IntervalStyle`, `extra_float_digits`, `bytea_output`) pinned because `t.*::text` renders through them. `report-generator` **refuses to emit any cross-tier chart** if the two tiers' fingerprints differ. `dataset_id = sha256(seed ‖ scale ‖ migrations ‖ internal/seed/** ‖ corpus ‖ go_toolchain)[:12]` is stamped into `env.json` and into a one-row `_dataset_meta` table inside the database, so a restored template self-identifies. `TestRNGSequence` pins the first 1,024 outputs of every generator; `TestCorpusChecksum` pins the SHA-256 of every corpus file; `seed_head.jsonl` catches a corpus edit in CI with no database at all.

### The rest of the ranking

| # | Risk | Manifestation | Severity | Control | Verified by |
|---|---|---|---|---|---|
| 6 | **R1** Allocs/bytes transposed | Every allocation claim inverts — the exact defect behind the correction the post owes | invalidating | `runtime/metrics` only; a named-field struct, no positional pair; JSON keys written by field name | `TestAllocMagnitudes` over **every committed sample file** in CI: objects ∈ [5,5000], bytes ∈ [200,500000], `bytes > objects × 8` |
| 7 | **R32** Checkpoint inside a write window | Several-fold p99 excursion attributed to a random label; worse on RDS gp3 where checkpoint writes contend with the same IOPS budget | invalidating for tails | `checkpoint_timeout=30min`, `max_wal_size=16GB`, plus an explicit `CHECKPOINT;` and 2 s settle before **every** window so first-touch full-page-write cost is uniform | `pg_stat_checkpointer` and `pg_stat_wal` diffs per window; any `num_timed+num_requested` delta > 0 sets `checkpoint_in_window`; `wal_fpi`/op spread > 20% across labels sets `fpw_skew` |
| 8 | **R31/#9-unmatchable** Client/server CPU and LLC contention on Tier L | A driver that burns more client CPU steals from the co-resident server, inflating the ORM penalty superlinearly — in the hypothesis's direction | distorting, possibly by a lot | cpuset hard partition (§15.2), `mem_limit` not CFS quota, `getrusage` deltas per window | `charts/cpu-split.svg`: client CPU/op vs server CPU/op stacked per label; any label exceeding 90% client-core utilisation taints `client_saturated`; the LLC coupling is declared with its direction of bias in `docs/TIERS.md` and in the post |
| 9 | **R42/R43** RTT drift and ENA allowance throttling on Tier C | Drift over 14 h *is* the result if labels ran in blocks; a pps/conntrack allowance breach is a tail cliff attributed to whoever was running | invalidating for Tier C | Interleave, never block: the unit of scheduling is one cell, permuted per rep. Measure the floor continuously at 10 Hz and **never subtract it**. `ethtool -S ens5` snapshot before and after every cell | `guard.Network` sets `network_drift` on >10% deviation from the session median; any nonzero ENA allowance delta sets `ena_throttled` and invalidates the cell; `charts/rtt-timeline.svg` — a flat line is the evidence Tier C is interpretable |
| 10 | **R39** Stale prepared statements after a template restore | A burst of SQLSTATE 26000 attributed to one label; the restore control creates this | invalidating | Process lifetime strictly nested inside DB lifetime: the orchestrator restores, then forks **one fresh process per (rep, label, cell)**. No pool survives a restore | `errs.Class` maps 26000/0A000 to `stale_stmt`; `guard.Pool` fails the **run**, not the window, on any nonzero count; `restore_test.go` asserts reusing a pool across a restore *produces* `stale_stmt` |
| 11 | **R28/R29** "This is just a memory benchmark" | The residency control makes it exactly that, and it is the first ten comments | framing | Say it first and make it the point; `docs/ADVERSARIAL.md` states the database is deliberately resident because the question is driver CPU. Counterweights: `s1_hot` vs `s1_spread` key distributions; Tier C's networked storage; a proposed `run6` at non-resident scale (§22.1) | `key_distribution` required in every sample; residency gate — `pg_stat_io` `reads_delta/completed > 0.01` taints `cache_miss` |
| 12 | **R23/R40** A caveat that changes the conclusion, demoted to a footnote | A 3 µs driver difference behind 413 µs of RTT, or a Tier L delta under the A/A floor, printed as a bare number | framing; the author's known repeat offence | Every delta cell renders through `noise.Annotate`; below-floor renders as `— (below noise: floor = X, delta CI = [a,b])` and **never as a bare number or a bare "×"** | `render_test.go` feeds a synthetic sub-floor delta and asserts the markdown contains the two-quantity form and does **not** contain a bare `×` token for that row |
| 13 | **R22** Not saying when labels share an implementation | Five of six "complex" suites running byte-identical SQL, unlabelled — *the* strawman accusation | framing | Mechanical, not editorial: group labels by observed shape multiset per suite and auto-emit the disclosure sentence | `verify:sqlcapture` diffs the observed shape multiset against `testdata/golden/queryshapes.json`; drift fails the gate |
| 14 | **R41** The tracer perturbing the clean pass | Client-side counters tax GORM 4× on the suite that carries the post | distorting, in the hypothesis's direction | Counters live in the accounting rep and the instrumented pass only (§13.2); `DialCounter` is the sole exception and costs two atomics per connection lifetime | `instrumented == false` asserted in every clean sample; `perturbation.json` publishes `counter_overhead_pct`; `reports/instrument-cost.txt` publishes the `pg_stat_statements` per-statement cost separately |
| 15 | **R55** `CopyFrom` compared against `INSERT` | A 5–10× "batching win" that is a protocol substitution — the single most attackable number in the repo | invalidating | `ladder/v3` compares `pgx.Batch` of multi-row INSERTs against `CreateInBatches` against bun bulk, all size 100, all returning generated ids. `CopyFrom` is published separately as `bulk_load_ceiling` and never appears in the ORM chart | `verify:batchsemantics` asserts the three INSERT implementations return the same generated id set — which `CopyFrom` structurally cannot, making the exclusion mechanical rather than editorial |
| 16 | **R34** RDS parameter group applied but pending reboot | The entire Tier C run executes against RDS defaults while `env.json` records the *intended* values | invalidating, and completely silent | `env.json.database.settings` is populated **only** from a live `pg_settings` query, never from Terraform variables; the group is attached at instance creation | `dblt-preflight` fails on `SELECT count(*) FROM pg_settings WHERE pending_restart > 0` and on any diff against the params file outside `unmatchable.txt`, blocking `make bench` |
| 17 | **R7** `continue` on error without writing a result | An entire label vanishes and reads as "the author couldn't get bun to work" | invalidating (the dataset's *shape* lies) | `runner.Run` has exactly one exit path and it always writes the file; errors are counted into `errors_by_class` | `verify:coverage` asserts the sample count equals the planned cell count and fails `make report` on any gap; `TestAllOpsFailStillWrites` injects an always-erroring op |
| 18 | **R57/R56** Suite-selection and confirmation bias through the budget | Cutting the suites where the ORM does fine produces an honest-looking, biased result set | invalidating as framing | The suite set is frozen in `internal/suites/registry.go` and enumerated in `PREREGISTRATION.md` before the first run. **Budget is absorbed by reducing rate points and rep counts, never by dropping a suite** | `verify:suites` diffs the registry, the prereg document and the generated `docs/METHODOLOGY.md` table three ways; a dropped suite is a build failure |
| 19 | **R13/R14/R17** Floating tags, `most_recent` AMIs, committed binaries | Silent minor-version mismatch across the two tiers whose disagreement is the headline | invalidating for the cross-tier claim | Platform digests, literal `ami-0…`, `bin/` only | `verify:digests` fails any `image:` line without `@sha256:`; CI greps `infra/**/*.tf` for `most_recent` and `data "aws_ami"`; `check-no-binaries.sh` fails on any tracked file with ELF/Mach-O/PE magic |
| 20 | **Deviation ledger** A binding rule relaxed without a written reason | `BENCHMARK-STANDARD`'s closing rule: "if you relax one, write down which" | process | `env.json.deviations[]` is a required non-empty array with `{id, rule, what, why}`; currently three entries (SMT enabled, PG 17.10 over 17.5, `UNLOGGED` scratch tables) | `report-generator` renders the ledger as its own subsection of §16 Provenance, and `verify:deviations` fails if any deviation id appears in the code (as a build tag or config constant) without a matching ledger entry |

---

## 21. Build order — phased, each phase independently shippable and verifiable

Nine phases. Each ends in something that can be pushed, and each has a verification step that is a command, not a judgement.

**Phase 0 — identity, repo skeleton, and the design record. (½ day)**

This phase exists because a single `git commit` authored from `srkyaganti@gmail.com` in a public repo is unrecoverable, and because the seven planning documents are currently in `/tmp`.

1. Second GitHub account for public research work, with the personal email; the employer account stays untouched.
2. A dedicated SSH key and a host alias, so the wrong key can never be offered:

```
# ~/.ssh/config
Host github-personal
  HostName github.com
  User git
  IdentityFile ~/.ssh/id_ed25519_personal
  IdentitiesOnly yes
```

The remote is `git@github-personal:<personal-user>/db-lt.git` — a host alias rather than a global identity switch, so no other repo's behaviour changes.

3. Repo-local identity, never global: `git config user.email "<personal>@gmail.com"`, `git config user.name "Srikar Yaganti"`.
4. A pre-commit hook that makes the failure mode impossible rather than unlikely:

```sh
#!/bin/sh
# .githooks/pre-commit  (git config core.hooksPath .githooks)
set -eu
email=$(git config user.email)
case "$email" in
  *@other-employer.example) echo "REFUSING: commit author is $email in a public repo"; exit 1 ;;
esac
if git diff --cached -U0 | grep -qE '/(Users|home)/[a-zA-Z0-9._-]+/'; then
  echo "REFUSING: staged diff mentions employer identifiers"; exit 1
fi
gitleaks protect --staged --no-banner --redact
```

Backed by a CI check asserting every commit author matches the expected address so a bypassed hook is still caught, and a `.mailmap` is *not* used — rewriting an address after the fact is not a fix.

5. `docs/design/` created and the seven planning documents committed verbatim, so the reasoning travels with the repo and a reader can see what was decided before any code existed:

```
docs/design/00-BUILD-PLAN.md          the merged plan (§0–§22)
docs/design/01-schema.md              schema and datatypes subsystem
docs/design/02-variants-workload.md   variants and workload subsystem
docs/design/03-harness.md             harness / measurement subsystem
docs/design/04-infra.md               infra / lifecycle subsystem
docs/design/05-reader.md              report / charts / docs / CI subsystem
docs/design/06-adversarial.md         threat model and risk register
docs/design/README.md                 "These are design documents, not documentation.
                                       Where they and the repo disagree, trust the repo.
                                       Superseded decisions are marked, never deleted."
```

Each file gets a header noting which of its decisions were later overridden and by what (the dataset-size override, PG 17.10, `r7i`/`m7i`, `track=top`, the 500-sample RTT probe, the axis-file matrix). `make design-check` fails if a `[SUPERSEDED]` marker in a design doc has no corresponding section reference in `00-BUILD-PLAN.md`.

6. `LICENSE` (Apache-2.0), `LICENSE-DATA` (CC-BY-4.0), `CITATION.cff`, `.gitignore`, `.gitattributes`, `go.mod` at Go 1.26.

*Verification:* `git log --format='%ae %ce' | sort -u` returns only the personal address; `.githooks/pre-commit` rejects a test commit authored as `@example.invalid`; `ls docs/design/ | wc -l` is 8; CI's `build` job is green on an empty module.

**Phase 1 — schema, seed, golden fixture. (3 days)**

`cmd/schemagen` → `enums.yaml` → DDL, Go enums, nullability, `sqlc.yaml`. Six migrations. `internal/seed` with PCG-only RNG, embedded corpus, `SeedEpoch`. `cmd/dblt-seed` with binary `COPY`. `cmd/suitegen` → suite SQL, projections, `LIMIT` literals, `keys.json`. `cmd/goldgen` with Postgres as the oracle.

*Verification:* `make up && make seed SCALE=0.02 && go test ./internal/seed/... ./internal/domain/...` green, including `TestRNGSequence`, `TestCorpusChecksum`, `TestCorpusIsASCII`, `TestSeedCoherence`, `TestNullabilityMatchesPolicy`, `TestRowWidthMatchesPlan`, `TestEnums*`. Seed twice at `-seed 42` and diff `seed-fingerprint.json` — byte-identical. `dblt verify --golden-stability` byte-identical across three planner configurations.

**Phase 2 — the `Store` interface and two variants. (2 days)**

`internal/domain`, `internal/pgtypex`, `internal/pgwire`, `internal/pool`, `internal/errs`, `internal/assemble`, and exactly two implementations: `pgx-raw` and `sqlc-pgxpool`. Two is the minimum that makes the interface honest and the maximum that is worth building before the harness exists.

*Verification:* `dblt verify --variant=pgx-raw && dblt verify --variant=sqlc-pgxpool && cmp golden/all.jsonl out/pgx-raw.jsonl out/sqlc-pgxpool.jsonl`. `TestWireFormatAssumptions` asserts the *format code* per column per variant. `verify:poolcfg` and `verify:projection` green for both.

**Phase 3 — the harness, and the instrument measuring itself. (4 days)**

`internal/runner` (open-loop core, `Sink`, prefill barrier, `kept_up`), `internal/argen`, `internal/stats`, `internal/aa`, `internal/capture`, `internal/results`, `internal/guard`, `cmd/dblt-bench`, `cmd/dblt-orchestrator`, `cmd/dblt-observer`, `cmd/dblt-rttprobe`, `cmd/dblt-preflight`, the `nop` control.

*Verification:* `make bench SCALE=0.02 REPS=3 VARIANT="pgx-raw nop" SUITE=R1` produces valid sample files that pass `results.Validate()`. `internal/instrument` writes `probe/instrument.json` and the pacer error p99 is below 10% of the measured p50. `openloop_test.go` asserts that an op sleeping 2× the interval drives p99 up without bound and `kept_up` false. `TestBCaCoverage` reports ≥0.92 empirical coverage. `TestAllocMagnitudes` green. `capture_test.go` asserts zero allocation over 1,000 ticks.

**Phase 4 — the remaining seven slots. (4 days)**

`sqlc-stdlib`, `sqlx-stdlib`, `gorm-raw`, `gorm-builder`, `bun`, `pgx-reflect`, `gorm-raw[builder-sql]` with its replay grammar, plus the A/A alias slots and the configuration labels.

*Verification:* all nine slots byte-identical on the golden fixture; `TestMaterialisationShape`, `TestGormBuilderHasNoRaw`, `TestSqlcTypeParity`, `TestNoStringErrorMatching`, `TestBuilderSQLReplayMatchesTracer`, `TestPlanShapeEquivalence` green. `verify:driver` confirms `sql.Drivers()` contains only `pgx`. A full `make bench SCALE=0.02 REPS=2` writes a complete cell grid with no gaps.

**Phase 5 — the report generator, offline. (3 days)**

`internal/report`, `internal/chartkit`, `internal/benchfmt`, `cmd/report-generator`. Built and tested entirely against `internal/report/testdata/run-fixture/` — a committed synthetic run — so the generator is finished before any real data exists and cannot be tuned to flatter it.

*Verification:* `unshare -rn go run ./cmd/report-generator -results-dir internal/report/testdata -runs run-fixture -out …` succeeds. `TestNoAmbientNondeterminism` green. `go list -deps ./cmd/report-generator | grep pgx` returns nothing. Two consecutive runs produce byte-identical output. The synthetic fixture includes a sub-floor delta, a `kept_up=false` cell, an unequal-*n* coordinate and a nonzero T8c interaction, and the golden test asserts each produces its required annotation.

**Phase 6 — Terraform, Tier L container, the lifecycle scripts. (3 days)**

`infra/` in full, `infra/tierl/`, `scripts/`, `cmd/dblt-verify`, `cmd/dblt-budget`, `cmd/dblt-journal`, `cmd/dblt-env`, `cmd/dblt-cost`, `Makefile`.

*Verification:* `make preflight` green against the live account. `terraform plan` produces the expected resource count with no `most_recent` lookups. `make up WHERE=aws TIER=L` followed immediately by `make verify` writes an all-true `attest.json`, then `make down && make verify-teardown` exits zero with an empty `terraform state list`. **This phase is exercised on a throwaway 20-minute apply before any measurement**, because the first real thing to discover on a paid clock must not be a Terraform error.

**Phase 7 — pre-registration, then run 1. (1 day + 14 h)**

`docs/PREREGISTRATION.md` committed and annotated-tagged `db-lt/prereg-<date>` **before** `make up`. Then `make calibrate`, `make plantime`, `make bench AXIS=base`, `make profile`, `make sync`, `make ingest`, `make report`, `make tag`, `make down`, `make verify-teardown`.

*Verification:* the prereg tag's commit is an ancestor of the run commit (`verify:prereg`). `attest.json` all true. `reports/noise-floor.md` present and every finding annotated against a floor measured at its own coordinate. `reports/prereg-scorecard.md` contains at least one REFUTED row. `determinism.yml` green on the pushed tree. `make cost-actual` 48 h later shows the expected figure and $0.00 the following day.

**Phase 8 — run 2, then the post. (7 h + 3 days)**

`run2` (Tier L-only suites) under the same procedure, then the post: correction first, adversarial choices in the first third, SVGs vendored not hotlinked, every chart captioned with a permalink to the raw sample file at the tag plus the exact command, speedscope links verified live, and the `BENCHMARK-STANDARD` §15 checklist walked line by line with every box actually true.

*Verification:* every line of §15 checked; `scripts/run-doc-commands.sh` green over the post's fenced blocks as well as the README's; every headline number in the post resolves to a row in `reports/index.json` with a matching sha256.

**Phase 9 — runs 3a/3b/3c, 4a/4b/4c, 5, each its own tag and its own short follow-up. (ongoing, one run per cadence slot)**

Each run is independently publishable: `run3a` is "the pool axis, swept", `run4a–c` are the GC matrix and its two hero charts, `run5` is the controls and the instrumented pass. The repo's README table grows one row per tag; the post links forward.

*Verification, per run:* the same gate as Phase 7, plus `report-generator` successfully merging the new run's cells with the existing ones (it refuses across `run_id`s except through the explicit cross-session bracket, so the merge is a deliberate act with its own floor).

---

## 22. Open questions that genuinely need the owner's decision

Seven. Everything else in this plan is decided.

**22.1 — The dataset is sized at 2.13 GB, but the hardware was chosen for a ~29 GB one. Which is the published experiment?**

`BUILD-PLAN` §2.9 carries an explicit `[PATCH OVERRIDDEN]` rejecting the schema subsystem's 33.4 GB dataset and sizing for full residency at ~2.13 GB with `shared_buffers = 4GB`. The hardware verified today — `r7i.4xlarge`, 128 GiB — was justified by *"Tier L needs the ~29 GB dataset cache-resident."* Both cannot be true, and the contradiction is material: it changes seed time (3.5 min vs ~40 min), whether per-rep template restore is possible at all, whether the cross-tier control holds (a 29 GB dataset is *not* resident in a container capped at 32 GiB with `shared_buffers` matched to RDS), and what the repo is measuring.

- *Option A — keep 2.13 GB.* Everything in this plan holds. The repo measures driver and mapping CPU with storage removed, states that first, and pays for it in framing (risk #11).
- *Option B — go to ~29 GB.* The 128 GiB host makes it *possible*, but the container's 32 GiB ceiling means the data is not resident, so the measurement becomes storage-dominated and the driver signal is swamped by an order of magnitude. Per-rep restore becomes a multi-minute `pg_restore` and the budget roughly triples.
- *Option C — both, as separate tagged runs.* `run1`/`run2` at 2.13 GB (resident, the driver question); a new `run6` at `SCALE=14` (~29 GB, not resident, the storage question), on the same hardware, published as "what happens when it does not fit."

**Recommendation: C.** A is the experiment the repo argues for and must ship first; C adds the honest counterweight to *"this is just a memory benchmark"* as a measurement rather than a paragraph, which is worth more than either alone — and at $1.20/h for a Tier-L-only session, adding it costs about $10. This is a scope *increase*, which is the correct direction.

**22.2 — SMT stays enabled to match RDS, which contradicts `BENCHMARK-STANDARD` §5 rule 2.**

`db.m7i.2xlarge` is 8 vCPU on 4 physical cores *with* SMT. Matching it exactly requires SMT on the host. §5 rule 2 says disable hyperthreading and calls it "the single largest reduction in run-to-run variance available." §15.2 resolves it by keeping SMT on, giving the server both threads of 4 cores (an exact RDS match) and giving the client one thread of each of 4 cores with the siblings reserved for housekeeping — so the client is effectively SMT-free.

- *Option A — as designed.* Exact server match; a documented deviation from §5.2; residual risk that housekeeping on the client's sibling threads adds variance (constant across tiers and labels, so it cancels in every delta).
- *Option B — `threads_per_core = 1`.* Obeys §5.2 literally; the Tier L server then has 4 vCPU against RDS's 8, so the server capacity differs by a factor of two and the cross-tier control is materially weaker.

**Recommendation: A**, with the deviation recorded in `env.json.deviations[]` and a one-off `smt-off` control session on `R1` in `run5` so the cost of the choice is a measured number. But this relaxes a rule the owner wrote, so it needs the owner's signature rather than mine.

**22.3 — The programme is 82 hours and ~$134, not 3 hours and $5. Is that budget approved, and against which pot?**

`BENCHMARK-STANDARD` §16 says compute spend is "separate from and much smaller than the venue experiment budget," and the design docs quoted ~$5. The honest arithmetic (§12.4) is ~$134 across nine tagged runs; the post's own requirement (`run1` + `run2`) is $36. The `India jurisdiction` note in the program doc puts the $1,000 budget against venue access.

- *Option A — approve $150 as a separate compute line*, drawn from outside the venue budget.
- *Option B — approve $40 now* (`run1` + `run2`, which is everything the post needs) and treat runs 3–5 as separately-approved follow-ups tied to cadence slots.
- *Option C — cap at $40 and drop the GC matrix*, which is a scope reduction and violates the standing instruction.

**Recommendation: B.** It matches the cadence constraint (ship every 10–14 days, size the work to fit), keeps every axis alive, and defers the decision on the remaining $95 until run 1's data exists. C is not on the table.

**22.4 — Does any part of this derive from the employer codebase, and is the IP sign-off in place?**

The unresolved `PRED IP sign-off` blocker applies to *anything derived from the employer codebase*. The schema here is an invented e-commerce model and the seven variants are public libraries, so the *artifact* looks clean — but the harness patterns (the open-loop pacer, the taint model, the timing boundary, the A/A protocol) are the same patterns used at work, and §14 of the standard is explicitly "derived from verified defects in the existing private harnesses."

- *Option A — declare it clean* on the basis that patterns are not code and nothing is copied.
- *Option B — get written sign-off* before Phase 0 pushes anything public.
- *Option C — write the harness from the standard alone*, with a clean-room note in `docs/design/README.md` stating no private source was consulted.

**Recommendation: B, and it gates Phase 0.** The repo's entire value is credibility with employers; an IP dispute destroys more than a wrong benchmark does. C is a reasonable belt-and-braces addition to B but is not a substitute for it. `docs/METHODOLOGY.md` already strips the private-harness provenance sentence, which is necessary but not sufficient.

**22.5 — Which GitHub account and handle, and does `github.com/srkyaganti/db-lt` already exist?**

Every design document hardcodes the module path `github.com/srkyaganti/db-lt`, and it appears in `go.mod`, `CITATION.cff`, every speedscope URL, every raw-content link and every chart caption. Changing it later rewrites the module path and breaks every published permalink.

- *Option A — `srkyaganti`*, if that account is the personal one and the handle is available.
- *Option B — a new research-specific account*, e.g. `srikar-labs`, cleanly separated from anything employer-adjacent.

**Recommendation: A if the account exists and is personal** — a personal-name handle is what a hiring reader trusts, and an org-looking handle with one repo reads as staged. Either way the decision must be made **before Phase 0's first commit**, because the module path is load-bearing.

**22.6 — Do the `ladder/v0…v4` branches survive, given the numbers now come from interleaved in-session cells?**

§7.2 moved the pool comparison from branch-to-branch to a pool axis run interleaved inside one session, precisely because two panels from two sessions differ by session, clone state, neighbour noise and wall clock. That leaves the five branches producing **no published numbers** — their only remaining job is that `git diff ladder/v0..ladder/v1` is one file and is the best thing the post can link.

- *Option A — keep all five branches*, maintained by merging `main` forward, purely for the diff links.
- *Option B — keep `v0` and `v1` only* (the pool rung, which is the thesis) and express v2–v4 as configuration labels on `main` with a `docs/LADDER.md` diff shown as a fenced patch rather than a branch.
- *Option C — drop the branches* and show every rung as a patch in `docs/LADDER.md`.

**Recommendation: B.** The `v0..v1` compare link is genuinely the most persuasive artifact in the repo and is worth two maintained branches; v2–v4 are configuration changes, not code mutations, so a branch for each is ceremony. This one is close, and the owner may value the complete ladder as a narrative device more than I do.

**22.7 — Where does the dataset live once it is ~600 MB?**

`run1` alone is ≈18 MB of `.lat.zst` plus ~12 MB of timeseries, dbstats and profiles. The full nine-run programme is ≈1,000 cells × 11 reps and lands near **550–650 MB** committed. `BENCHMARK-STANDARD` §2 says `results/` and `profiles/` are committed, never gitignored, and pruning is a deliberate commit — but a 600 MB clone is a real deterrent for the exact reader this repo is aimed at, and Git LFS is rejected outright (it breaks the raw links speedscope and the audit path depend on, and it meters bandwidth).

- *Option A — commit everything.* Honours §2 literally; `git clone` is ~600 MB.
- *Option B — commit `run1`, `run2` and the audit subsets in `db-lt`; put runs 3–5 in a `db-lt-data` sibling repo pinned as a submodule at a tag.* The dataset stays in git, stays citable, stays diffable, and raw links keep working.
- *Option C — commit everything but prune superseded runs aggressively*, one explicit `chore(results): prune` commit at a time, with the tag keeping each retrievable forever.

**Recommendation: B, with the threshold written into `docs/RETENTION.md` now rather than discovered later** — the trigger is 500 MB in `results/` plus `profiles/`, checked by CI, so the migration is a planned commit rather than a panic. But the submodule adds a step to `git clone` for a repo whose selling point is that everything is in one tree, so if the owner would rather pay the 600 MB, A is defensible and I would not argue hard against it.