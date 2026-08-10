# Next steps

Tracked work that the first cloud pass deliberately did **not** answer. Ordered by
how much it changes the *claim* a reader can take to production, not by ease.

**Status of the instrument (2026-08-10):** latency percentiles, throughput, in-flight,
errors, and kept_up are in `results/`. Memory, GC, and CPU cost are **not** in those
sample files. Profiles directory is empty for the cloud session. This document is the
backlog so that gap is intentional and closable, not forgotten.

---

## Why these metrics matter (use cases they change)

The first pass’s lead finding is: **on same-AZ RDS, single-statement library choice is
mostly noise; multi-statement association strategy is not.** That is a *latency and
RTT* story. It under-serves several real deployments:

| Use case | Latency-only answer | What memory / GC / CPU would add |
|---|---|---|
| **Co-located / loopback / embedded PG** (edge box, sidecar, low RTT) | Library CPU becomes visible (Tier L) | Who burns cores and allocates wins the bill |
| **Very high QPS API** (connection- or CPU-bound app tier) | Open-loop in-flight &lt; 3 never stressed this | Allocs → GC pauses → p99; CPU/op → instance size |
| **Memory-tight pods** (small requests/limits, many replicas) | Invisible | Heap live set and allocs/op decide density |
| **Latency SLOs with GC-sensitive tails** | p99 of open-loop open windows is mostly harness | GC pause contribution needs a clean instrumented pass |
| **Batch / ETL / fan-out workers** | Often one fat query; library decode cost rises | Scan-layer allocs dominate; reflection tax shows up |
| **Cost attribution (“sqlc will cut our AWS bill”)** | Chart 1 says no for simple RDS reads | Only true if client CPU or GC was the bottleneck — **prove it** |
| **Multi-tenant noisy-neighbour hosts** | Network still wins many cells | CPU steal + GC amplify library differences |

Rule of thumb for the series: **if RTT ≫ library CPU, pick SQL shape and pool health.
If RTT → 0 or you are packing max RPS per core, measure memory/GC/CPU.**

---

## 1. Memory pressure

### What to capture

| Signal | How | Caveat |
|---|---|---|
| **Allocs / op, bytes / op** | `testing.B`-style counters or harness `MemStats` **outside** the timed concurrent window | The private harness that db-lt replaced wrapped `ReadMemStats` *around* the timed section (STW). Do not reintroduce that. |
| **Heap live after steady window** | `runtime.ReadMemStats` after a cool-down barrier | Report `HeapAlloc`, `HeapInuse`, `HeapObjects` per (variant, suite) |
| **Peak RSS** | `/proc/self/status` VmRSS or cgroup memory.current on Linux | Cross-check with container limit tests |
| **Pool / driver buffer retention** | Variant-level; note pgx vs `database/sql` buffer reuse | Label, don’t hide |

### Acceptance

- Every published cell can recompute **allocs/op and bytes/op** from committed samples
  or a sibling profile file.
- A/A twin (`aa-twin`) has alloc noise floor the same way latency does.
- `nop` shows harness-only allocation so library rows are not charged for the runner.

### Hypotheses to pre-register before the run

1. **`sqlx` / GORM scan paths allocate more per row than hand `Scan` / sqlc** on wide
   rows (`R3`) and nullable-heavy (`R4`) — the suites that exist for this.
2. **`gorm-builder` vs `gorm-raw`** differs more in *latency* (RTT) than in *bytes/op*
   on R6; if bytes/op is also much higher, Preload is paying decode × N statements.
3. On Tier C open-loop at low in-flight, **alloc deltas may not move p50** but will
   move **sustained closed-loop throughput** and **pod density**.

---

## 2. GC

### What to capture

| Signal | How | Caveat |
|---|---|---|
| **GC count / pause total per window** | `MemStats.NumGC`, `PauseTotalNs` deltas bracketing a window **without** STW mid-window | Same bracketing rules as memory |
| **gctrace log** | `GODEBUG=gctrace=1` on an **instrumented pass** only | Never mix into the clean timing pass (methodology §1 rule 5) |
| **p99 under GC pressure** | Closed-loop mixed suite + forced heap (large working set or lowered `GOMEMLIMIT`) | One matrix cell with `GOMEMLIMIT` set is more honest than folklore |

### Acceptance

- Clean timing pass and instrumented pass are **separate** `results/` / `profiles/`
  trees; report labels which numbers came from which.
- At least one cell intentionally exercises GC (e.g. `GOMEMLIMIT` below steady heap)
  so “library X has friendlier GC behaviour” is falsifiable.

### Hypotheses

1. Reflective scanners increase alloc rate → more frequent GC → **tail** damage before
   median damage.
2. Under generous `GOMEMLIMIT`, GC differences **vanish** from p50 on Tier C (network
   still owns the floor) but remain visible on Tier L and in closed-loop capacity.

---

## 3. CPU usage

### What to capture

| Signal | How | Caveat |
|---|---|---|
| **CPU time / op** | `rusage` / `Getrusage` user+system around a window, or `/proc/self/stat` | Attribute only after warm-up and pool prefill |
| **Core seconds per 1M ops** | Derived metric for “instance size” narrative | Primary cost story for co-located PG |
| **pprof CPU** | `make profile` → committed `.pprof` under `profiles/<run-id>/` | Flamegraphs for R6 builder vs raw, not every cell |
| **Server-side CPU** | RDS Enhanced Monitoring / `pg_stat_statements` total_time | Separates “client library” from “SQL plan” |

### Acceptance

- Publish **client CPU/op** (or core·s / 1M ops) for R1, R6, and mixed closed-loop on
  both tiers.
- At least one flamegraph pair: `pgx-raw` R6 vs `gorm-builder` R6 on Tier L (where
  client CPU is visible).

### Hypotheses

1. On Tier C open-loop R1, **CPU/op deltas exist but do not move wall latency** —
   supports the “don’t rewrite for µs on RDS” claim with cost numbers.
2. On Tier L and closed-loop, **CPU/op ranks** `pgx-raw` ≈ sqlc &lt; sqlx &lt; gorm-raw
   &lt; gorm-builder for nested shapes.
3. Server CPU for R6 is **higher for Preload** (more statements) even when client
   libraries match on single-statement suites.

---

## 4. Related gaps that block a complete “cost” story

These are not memory/GC/CPU but couple to the same narrative. Track here so the series
roadmap stays one file.

| Item | Why | Depends on |
|---|---|---|
| **Publishable campaign** | scale 1, REPS≥10, clean tree, full windows | Infra + time (~hours, not $1 walk) |
| **`ladder/v0` unpinned pools** | Quantify “defaults looked like ORM was 3× slower” | Branch chain in `docs/LADDER.md` |
| **Saturation / max QPS curve** | Open-loop AWS never exceeded in-flight ~3 | Closed-loop or rate sweep on RDS |
| **Write suites on cloud** | Cleanup seq-scan fixed post-walk | Watermark / `text_pattern_ops` index |
| **env.json hardware fields** | Instance type, AMI, AZ, postgres version string | Capture gap from first cloud pass |
| **Statement counts in report charts** | Preload story is RTT count — show it | `pg_stat_statements` / tracer already gated |

---

## 5. Implementation order (suggested)

1. **Harness design note** — bracketing rules for MemStats (no STW mid-window); schema
   fields on `results` samples for allocs/bytes/CPU.
2. **Unit tests** — deliberately alloc-heavy `nop` twin proves counters move; A/A alloc
   floor.
3. **Local closed-loop matrix** — R1, R6, mixed × all variants with memory+CPU at
   `SCALE=0.002` (cheap iteration).
4. **Instrumented profile pass** — pprof + gctrace for R6 extremes only.
5. **Cloud dual-tier publishable run** — latency (clean) then memory/CPU (instrumented),
   same commit tag.
6. **Blog follow-up** — “When library choice *does* show up on the bill” using those
   charts; link from the latency post.

Do **not** ship memory numbers from a dirty tree or a single rep. Same publication bar
as latency (`docs/METHODOLOGY.md`).

---

## 6. Series mapping (blog)

| Piece | Status | Repo / post |
|---|---|---|
| Latency + RTT + pool pin (this work) | Draft / directional data | blog: *Pin the Pool…*; `results/aws-tier*` |
| Memory, GC, CPU cost | **Next** (this doc) | harness + `profiles/` + new results fields |
| Unpinned ladder (defaults vs pinned) | Designed, unrun | `docs/LADDER.md` |
| Saturation / capacity on RDS | Partial (laptop mixed only) | extend mixed suite to Tier C |
| Writes + aggregates at scale | Partial (local only; cloud cleanup bug) | fix + re-run |

When a metric lands in the harness, add a checkbox here and a one-line pointer in
`docs/LIMITATIONS.md` (strike the “not measured” item).

---

## 7. Non-goals (still)

- Replacing the latency campaign with only microbenchmarks in-process (no Postgres).
- Claiming “sqlc saves 30% CPU” before the CPU pass exists.
- Running memory STW inside the timed concurrent section.
- Mixing clean and instrumented numbers in one table without labels.

---

*Last updated: 2026-08-10. Owner: repo maintainers. Prefer PRs that add measurement
over PRs that add prose alone.*
