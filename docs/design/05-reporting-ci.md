# db-lt — Reader-Facing Subsystem Design (report generator, charts, README, docs, CI, hygiene, post)

Scope: everything a reader sees plus CI. Assumes the harness/variants/infra subsystems provide the results contract in §0. Module `github.com/srkyaganti/db-lt`, Go 1.26, Apache-2.0 code / CC-BY-4.0 data.

---

## 0. Input contract I consume (binding on the harness subsystem)

`results/<run-id>/` is `schema_version: 2` — BENCHMARK-STANDARD §10 plus db-lt fields. The report generator reads nothing else. If a field below is missing, the generator **fails loudly** (exit 3, naming the file and field); it never silently omits a table.

```
results/<run-id>/
  env.L.json              §5 fingerprint, tier="L"   (Docker-on-EC2, loopback)
  env.C.json              §5 fingerprint, tier="C"   (RDS, same AZ)
  manifest.json           run-level: tier list, rung, suites, variants, reps, seed, aa_pairs
  samples/<tier>/<variant>-<suite>-r<NN>.meta.json
  samples/<tier>/<variant>-<suite>-r<NN>.lat.zst      uint32 ns, byte-plane shuffled (§F)
  samples/<tier>/<variant>-<suite>-r<NN>.json.gz      JSON view — audit subset only (§F)
  timeseries/<tier>/<variant>-<suite>.csv             §8 runtime/metrics, 250 ms
  summary.json                                        convenience only; NEVER read by the generator
```

`summary.json` being unread is deliberate: one definition of every statistic, computed in one place (§14.18). It exists for `jq` users.

Required fields in `*.meta.json` beyond §10:

| Field | Type | Why the reports need it |
|---|---|---|
| `tier` | `"L"` \| `"C"` | Tier table, paired chart |
| `rung` | `"main"` \| `"v0".."v4"` | Ladder table; `main` = the 7-variant matrix |
| `variant` | string | must match a `variants/<name>/` directory exactly |
| `suite` | `"S0_Ping"`…`"C6_LowStockReport"` | 12 suites; **`S0_Ping` (`SELECT 1`) is mandatory** — it is the measured network floor and the subtraction anchor |
| `aa_label` | `""` \| `"a"` \| `"a_prime"` | A/A noise floor pairing |
| `rep` | int 0-based | reps are separate processes; never merged |
| `offered_rate_per_sec`, `kept_up` | int, bool | rate sweep, honesty annotations |
| `statements_total` | int64 | statements/op table — from pgx `QueryTracer` / GORM `Callback` |
| `statement_shapes` | `map[string]int64` | normalised SQL text → count; proves N+1 and proves shared SQL |
| `round_trips_total` | int64 | distinguishes "one statement, pipelined" from "one round trip" |
| `rows_returned_total` | int64 | proves variants did the same work |
| `allocs_per_op`, `bytes_per_op` | int64 | §14.1 — magnitudes asserted in a test on the harness side, re-asserted in `report.Load` |
| `errors`, `error_classes` | int, `map[string]int` | keyed by SQLSTATE / Go sentinel, **never by error string** (§14.8) |
| `gc_cpu_fraction`, `gc_cycles`, `pause_max_ns` | — | GC table and chart |
| `duration_sec`, `count`, `workers`, `seed` | — | throughput definition |
| `pool` | `{max_conns, min_conns, max_idle, max_lifetime_sec, max_idle_time_sec, statement_cache_mode, statement_cache_capacity}` | rendered verbatim in the report so "pools pinned identically" is checkable, not claimed |

`report.Load` asserts `allocs_per_op < bytes_per_op` and `allocs_per_op < 10_000` for every cell and refuses the run otherwise. That is the one-line defence against the defect that inverted every allocation claim in the private repo.

---

## A. `cmd/report-generator`

### A.1 Package layout

```
cmd/report-generator/main.go          flags, exit codes, wiring. ~120 lines, no logic.
internal/report/load.go               fs.FS → RunSet. Validation, magnitude assertions, decompression.
internal/report/model.go              RunSet → Model. The intermediate model (A.3).
internal/report/stat.go               Summarize, MedianOfReps, BootstrapCI, DeltaCI. One definition each.
internal/report/noise.go              A/A → NoiseFloor; Annotate.
internal/report/decompose.go          layer chain, residual test.
internal/report/table.go              Table type + one func per table (T1..T11).
internal/report/markdown.go           Table → GFM; Stamp headers; report.md assembly.
internal/report/csv.go                Table → reports/tables/<slug>.csv, chart data → charts/data/<name>.csv.
internal/report/chart.go              Model → []chartkit.Spec (the 8 charts).
internal/report/readme.go             the generated headline block in README.md.
internal/report/manifest.go           reports/index.json (path + sha256 of every generated file).
internal/report/report_test.go        golden test against internal/report/testdata/run-fixture/.
internal/chartkit/                    the copyable style package (§B.1).
```

`internal/report` imports: stdlib, `github.com/klauspost/compress/zstd`, `internal/chartkit`. **Nothing else.** No DB driver, no HTTP client, no `time.Now`. Enforced by `report_test.go/TestNoAmbientNondeterminism`, which parses the package AST and fails on `time.Now`, `rand` without an explicit seed, `os.Getenv`, and any import outside the allowlist.

### A.2 CLI

```
go run ./cmd/report-generator \
  -results-dir results -run <run-id>[,<run-id>...]   # default: the run named in results/PUBLISHED
  -out-reports reports -out-charts charts
  -baseline pgx-raw -bootstrap 10000 -seed 42
  -readme README.md            # rewrite the delimited headline block
  -check                       # render to a temp dir, diff against the tree, exit 1 on difference
```

Exit codes: `0` ok · `1` `-check` found a diff · `2` bad flags · `3` malformed/incomplete results · `4` sanity assertion failed (allocs/bytes magnitudes, rows mismatch, missing `S0_Ping`).

Multiple `-run` values are how Tier L and Tier C land in one report when they were captured as separate runs; the ladder rungs are merged the same way (`-run` per rung, since each rung is a different branch's run).

### A.3 Intermediate model

```go
type Tier string   // "L", "C"
type Rung string   // "main", "v0".."v4"

type CellKey struct {
    Tier    Tier
    Rung    Rung
    Variant string
    Suite   string
    Rate    int    // offered ops/s; 0 = the fixed-concurrency suite
    AALabel string // "", "a", "a_prime"
}

type Rep struct {
    Index        int
    LatencyNS    []uint32 // full array, decompressed; the artifact
    Dist         Dist
    ThroughputPS float64  // count / duration_sec  — the one definition
    AllocsPerOp  int64
    BytesPerOp   int64
    GCCPUFrac    float64
    StmtsPerOp   float64  // statements_total / count   — derived, never hardcoded (§14.20)
    RoundTripsPerOp float64
    RowsPerOp    float64
    KeptUp       bool
    Errors       int
    ErrorClasses map[string]int
    Pool         PoolConfig
}

type Cell struct {
    Key   CellKey
    Reps  []Rep          // len == REPS
    Agg   Agg            // median-of-reps for every scalar, with CI
}

type Dist struct{ N int; Min, P50, P90, P99, P999, Max float64 } // nanoseconds, float
type CI  struct{ Point, Lo, Hi float64 }
type Agg struct {
    P50, P90, P99, P999, Throughput, AllocsPerOp, BytesPerOp, GCCPUFrac, StmtsPerOp CI
    AnyKeptUpFalse bool
    TotalErrors    int
}

type Model struct {
    Stamp      Stamp
    Envs       map[Tier]Env
    Cells      map[CellKey]*Cell
    Noise      NoiseFloor            // Noise[Tier][Suite][Stat] = float64 ns
    Layers     []Layer               // the decomposition chain
    Series     map[Tier]map[CellKey][]MetricSample
    Baseline   string
    Suites     []string              // ordered S0..S5, C1..C6
    Variants   []string              // ordered pgx-raw … bun
}
```

### A.4 The statistics — one definition each, stated once

| Quantity | Definition | Why |
|---|---|---|
| Percentile | Linear interpolation on the sorted array **within one repetition** | Named method, §7 |
| Reported percentile | **Median across the 10 repetitions** of that repetition's percentile | Merging arrays across reps hides between-process variance, which is most of the real variance |
| Confidence interval | Nonparametric bootstrap over the 10 per-rep values, 10 000 resamples, `rand/v2.NewPCG(0x64622d6c74, 42)`, 2.5/97.5 percentile | Deterministic, distribution-free, 10 reps is too few for a t-interval to be honest |
| Delta between variants | Bootstrap over paired per-rep values (same rep index paired), reported as both absolute ns and ratio | Pairs cancel per-rep machine drift |
| Throughput | `count ÷ duration_sec` per rep, median of reps | Wall-clock completions ÷ elapsed, per §7. The private repo's second definition (`n ÷ Σlatency`) does not exist in this codebase |
| Noise floor | For each `(tier, suite, stat)`: `max(|Δ.Lo|, |Δ.Hi|)` from the A/A pair | Upper bound of the interval, not the point estimate — conservative on purpose |

```go
func Summarize(lat []uint32) Dist
func MedianOfReps(reps []Rep, sel func(Rep) float64) float64
func BootstrapCI(vals []float64, level float64, iters int, seed uint64) CI
func PairedDelta(a, b []float64, iters int, seed uint64) Delta // abs + ratio, both with CI
type Delta struct{ Abs CI; Ratio CI }
```

### A.5 Provenance stamp — and why it stays deterministic

```go
type Stamp struct{ Command, RunID, Commit string }
func (s Stamp) HTMLComment() string // "<!-- generated by `go run ./cmd/report-generator -run 2026-08-14T09-12-33Z-c7i2xl-run3` from results/2026-08-14T09-12-33Z-c7i2xl-run3 at 4f1c9ab -->"
func (s Stamp) HashComment() string // "# generated by ... at 4f1c9ab"
```

**`Commit` is `env.json.git_commit` — the commit of the run, never `HEAD` at generation time.** If it were `HEAD`, every commit would dirty every generated file and the CI no-diff check (§E.3) would be unrunnable. Emitted as an HTML comment in `.md`, a `#` comment in `.csv`, the first child `<!-- -->` in each `.svg`, and a `"stamp"` object in `index.json` and every `.vl.json`.

### A.6 Output tree

```
reports/report.md                 the canonical document. Everything below is derived from it.
reports/benchstat.txt             §11 requirement, produced by make report from the per-rep values
reports/index.json                {path, sha256, stamp} for every generated file — the determinism ledger
reports/tables/<slug>.csv         one CSV per table, same numbers, machine-readable
charts/<name>.vl.json             8 specs, no hex colours (§B.1)
charts/<name>.light.svg
charts/<name>.dark.svg
charts/data/<name>.csv            long-format data each spec reads via "url"
```

One report, not one per topic: the Tier L / Tier C disagreement is the headline, and splitting it across files lets a reader take half the finding.

### A.7 `reports/report.md` — section order

1. **Stamp + headline** — three sentences, the hero chart, and the tag permalink.
2. **What was measured** — T1 variants, T2 suites, T3 tiers.
3. **The noise floor** (T4) — before any finding, per rule 2.
4. **Correctness gate** (T5) — golden fixture hashes per variant.
5. **Latency by variant, Tier L** (T6) — one block per suite.
6. **Decomposition** (T7) — the subtraction table plus the residual test.
7. **Statements per operation** (T8) — the N+1 evidence.
8. **Allocations and GC** (T9).
9. **Offered rate and `kept_up`** (T10).
10. **Tier L vs Tier C** (T11) — the punchline.
11. **The ladder v0→v4** (T12).
12. **Errors** (T13).
13. **Provenance** — both `env.json` rendered, image digests, AMI, pool configs verbatim, `estimated_cost_usd`.

### A.8 The exact tables

**T1 Variants**

| Variant | Directory | Driver | Query construction | Pool pinned | Stmt cache | Scan target |
|---|---|---|---|---|---|---|
| `pgx-raw` | `variants/pgx-raw/` | `pgx/v5` native | hand-written SQL | yes | `prepare` | typed `Scan` |

…one row per the 7 variants; `bun` carries a footnote that it is not part of the layer chain.

**T2 Suites**

| Suite | SQL shape | Rows/op | Ops per rep | Workers | Mutating | Notes |
|---|---|---|---|---|---|---|
| `S0_Ping` | `SELECT 1` | 1 | 20 000 | 16 | no | **network floor** |

**T4 A/A noise floor** — automatic, published, and the source of every annotation:

| Tier | Suite | A p50 | A′ p50 | Δp50 | Δp50 95% CI | Δp99 | Δp99 95% CI | Floor p50 | Floor p99 |
|---|---|---|---|---|---|---|---|---|---|
| L | S1 | 41.2 µs | 41.8 µs | +0.6 µs | [−1.1, +2.4] | +3.9 µs | [−6.2, +14.0] | **2.4 µs** | **14.0 µs** |

Annotation rule, implemented in `noise.go` and applied to **every** delta cell in the document:

```go
func (nf NoiseFloor) Annotate(t Tier, suite, stat string, d Delta) Annotated
// |d.Abs.Point| <= floor  →  suffix " †"  and Annotated.Below = true
// CI straddling zero      →  suffix " ‡"  and Annotated.Straddles = true
```

Rendered footnote, emitted once per table that has any marked cell:

> † below the A/A noise floor for this suite on this tier (2.4 µs at p50). Not a finding.
> ‡ 95% CI includes zero. Not a finding.

CSV carries `below_noise_floor` and `ci_straddles_zero` as boolean columns so nobody has to parse a dagger.

**T6 Latency by variant** (per suite, per tier):

| Variant | p50 | p99 | p99.9 | ops/s | p99 ÷ baseline | ratio 95% CI | allocs/op | B/op | stmts/op | rows/op | errors | kept_up |
|---|---|---|---|---|---|---|---|---|---|---|---|---|

Baseline row is `pgx-raw` with ratio `1.00 —`. `rows/op` sits next to `stmts/op` on purpose: it is the column that pre-empts "you compared different work".

**T7 Decomposition / subtraction** — the intellectual core:

| Layer | Isolated by | Δp50 | 95% CI | % of `gorm-builder` total | Below floor? |
|---|---|---|---|---|---|
| wire + server | `pgx-raw` − 0 | 38.1 µs | [37.4, 38.9] | 61% | — |
| generated scan + typed mapping | `sqlc-pgxpool` − `pgx-raw` | 2.2 µs | [1.6, 2.9] | 4% | no |
| `database/sql` layer | `sqlc-stdlib` − `sqlc-pgxpool` | 5.4 µs | [4.1, 6.8] | 9% | no |
| reflective row mapping | `sqlx-stdlib` − `sqlc-stdlib` | 3.0 µs | [1.9, 4.2] | 5% | no |
| ORM scan + callbacks (identical SQL) | `gorm-raw` − `sqlx-stdlib` | 6.7 µs | [5.0, 8.5] | 11% | no |
| ORM statement building | `gorm-builder` − `gorm-raw` | 4.9 µs | [3.2, 6.7] | 8% | no |
| **Σ layers** | | **60.3 µs** | | 100% | |
| **measured `gorm-builder` p50** | | **62.0 µs** | [60.1, 63.9] | | |
| **residual** | measured − Σ | **+1.7 µs** | [−0.9, +4.3] | 3% | **yes ‡** |

The residual row is the falsification test for additivity and is generated, not written. If the residual exceeds the noise floor, `decompose.go` emits an automatic warning paragraph: *"the layers do not sum to the measured total (residual X µs, floor Y µs); the decomposition below is descriptive, not additive"* — and the waterfall chart colours the residual bar as an alert. `bun` is excluded from the chain and reported as a standalone comparator, with that stated in the table caption.

**T8 Statements per operation** — the N+1 table:

| Suite | Variant | stmts/op | round trips/op | distinct shapes | rows/op | ×  vs `pgx-raw` | protocol | prepared |
|---|---|---|---|---|---|---|---|---|
| C1 | `pgx-raw` | 1.00 | 1.00 | 1 | 4.21 | 1.00× | extended | yes |
| C1 | `gorm-builder` | 3.00 | 3.00 | 3 | 4.21 | **3.00×** | extended | no (v0) |

Every value derived from `statements_total ÷ count`. A `distinct shapes` column plus a collapsible `<details>` block listing the normalised SQL text of each shape — that block is what converts "N+1 as a rumor" into "N+1 you can see", and it is what the 2026 post promised. The same block proves the other direction: for C2–C6, `gorm-raw` and `sqlx-stdlib` emit byte-identical normalised SQL, which the report says out loud (§14 framing).

**T11 Tier L vs Tier C**:

| Suite | Tier | Network floor (`S0_Ping` p50) | Best variant p50 | Worst variant p50 | Spread (max−min) | Spread ÷ floor | Noise floor | Verdict |
|---|---|---|---|---|---|---|---|---|
| S1 | L | 0.021 ms | 0.041 ms | 0.128 ms | 0.087 ms | 4.1× | 0.002 ms | **visible** |
| S1 | C | 0.412 ms | 0.448 ms | 0.501 ms | 0.053 ms | 0.13× | 0.061 ms | **invisible — below noise floor** |

`Verdict` is computed: `invisible` when the cross-variant spread ≤ that tier's noise floor for that suite; `visible` otherwise; `partly visible` when the spread exceeds the floor but is under 20% of the network floor. No hand-written verdicts anywhere in `reports/`.

**T12 Ladder**:

| Rung | The one change | Diff | p50 (gorm-builder) | Δ vs prev | CI | p50 (sqlc-pgxpool) | Δ vs prev | Cumulative vs v0 |
|---|---|---|---|---|---|---|---|---|
| v1 | pools pinned identically | [`v0..v1`](…/compare/ladder/v0...ladder/v1) | 62.0 µs | −71.4 µs | [−78.1, −64.9] | 43.6 µs | −1.1 µs † | 2.15× |

Diff links are generated from the branch names, so the "exactly one change" claim is one click away.

T3 tiers, T5 correctness, T9 alloc/GC, T10 rate sweep, T13 errors follow the same pattern: every number derived, every delta annotated, every table also a CSV.

---

## B. Charts

### B.1 `internal/chartkit` — the copyable style

```
internal/chartkit/
  VERSION                 "chartkit v1"
  README.md               "Copy this directory verbatim into every program repo. Do not fork per-repo."
  theme.light.json        Vega config: colours, fonts, axes, legend, background
  theme.dark.json         same keys, dark values
  spec.go                 type Spec struct{Name, Title, Alt string; VL map[string]any}
  build.go                helpers: LogLatencyAxis(), CountAxis(), FractionAxis(), FacetRow(), CIErrorBar()
  palette_test.go         greyscale validator: adjacent ordinal stops must differ by ΔL* ≥ 12
```

`make chartkit-check` diffs `internal/chartkit/` against the canonical copy in `bench-infra@<tag>` and fails on drift. That is how "one style across all repos" stays true after the third repo.

**Specs contain zero hex colours.** All colour lives in the two theme configs; the generator emits one `.vl.json`, and `vl2svg -c theme.light.json` / `-c theme.dark.json` produce the pair. Anything colour cannot carry in greyscale — `kept_up=false`, Tier L vs Tier C — is additionally encoded by **shape and stroke-dash**, so the charts read when printed and when an aggregator strips CSS.

**Palette** (ordinal, `range.ordinal`, luminance-ramped — this is the greyscale guarantee):

| Stop | Light (on `#FFFFFF`) | approx L* | Dark (on `#0D1117`) | approx L* |
|---|---|---|---|---|
| 1 | `#0B2B45` | 17 | `#D6ECF2` | 91 |
| 2 | `#12557E` | 34 | `#9CCBDB` | 78 |
| 3 | `#2E86A8` | 52 | `#5FA5BF` | 63 |
| 4 | `#7CB8C9` | 71 | `#2F7796` | 46 |
| 5 | `#C7E2E8` | 88 | `#1B4E68` | 31 |

`range.category` (exactly two, Tier L / Tier C): light `#12557E` / `#B26B00`; dark `#9CCBDB` / `#E8A33D`. ΔL* ≈ 16 in both themes, and the Tier C mark is additionally a square with a 45° hatch while Tier L is a filled circle.

Alert (residual, `kept_up=false`, above-floor callouts, used nowhere else): light `#B3261E`, dark `#FF8A80`.

Neutrals: grid light `#E3E6EA` / dark `#252B33`; text light `#22262B` / dark `#E6E9ED`; background light `#FFFFFF` / dark `#0D1117`.

**Axis treatment** (one, verbatim in both themes):

```json
"axis": {
  "labelFont": "DejaVu Sans", "titleFont": "DejaVu Sans",
  "labelFontSize": 11, "titleFontSize": 12, "titlePadding": 8,
  "grid": false, "domain": true, "domainColor": "<neutral>",
  "tickSize": 4, "tickColor": "<neutral>", "labelColor": "<text>", "titleColor": "<text>"
},
"axisY": { "grid": true, "gridColor": "<grid>", "gridWidth": 1, "domain": false,
           "titleAngle": 0, "titleAlign": "left", "titleX": 0, "titleY": -10, "titleBaseline": "bottom" },
"axisX": { "grid": false }
```

Horizontal gridlines only, y-title unrotated at the top-left. Latency axes are `"scale": {"type": "log", "base": 10}` with explicit `values` and the title suffixed `(log scale)`; fractions, counts and statements-per-op are linear from zero.

**Legend** (one position, verbatim): `{"orient": "top", "direction": "horizontal", "legendX": 0, "title": null, "offset": 6, "labelFontSize": 11, "symbolSize": 90, "symbolStrokeWidth": 1.5}`.

**Determinism**: `"config": {"font": "DejaVu Sans"}`; rendering happens inside a digest-pinned container (`node:22.11.0-bookworm-slim@sha256:…` with `fonts-dejavu-core`) so text-metric layout is byte-identical everywhere; `scripts/svg-normalize.mjs` strips the vega version comment and rewrites any `clip-N`/gradient ids to a stable hash of their content; SVG `font-family` is emitted as `"DejaVu Sans", "Bitstream Vera Sans", sans-serif` so readers without the font still get sane fallback.

### B.2 The eight charts

**1. `hero` — HERO. "The ORM tax is 3× on loopback and invisible over the network."**
Mark `bar` with `errorbar` overlay. Row-facet = tier (L on top, C below, shared x). y = variant (sorted by Tier L p50, sort order fixed across facets). x = p50 latency, log10. A `rule` per facet at that tier's `S0_Ping` p50, labelled "network floor". Error bars = 95% CI. Suite fixed to C1.
Alt: *"Median latency for seven Go database variants on one four-table join. On loopback, the bars span 41 to 128 microseconds — GORM's default configuration is about three times raw pgx. Against RDS in the same availability zone, every bar sits between 0.45 and 0.50 milliseconds, on top of a 0.41 millisecond network floor, and the variants are indistinguishable."*
*Defence of the choice:* BENCHMARK-STANDARD §9 nominates p99-vs-rate as the default hero, and `latency-shape` is the more beautiful chart — but the repo's thesis is a comparison of comparisons, and only this chart states both halves of it without a paragraph of setup. A hero has three seconds. `latency-shape` needs thirty, so it anchors §4 of the post instead.

**2. `p99-vs-rate` — where each variant's knee is.**
`line` + `point`, column-facet by driver family (pgx / `database/sql` / ORM), colour = variant from the ordinal ramp within each facet (≤3 lines per facet, so the ramp never has to separate 7 series). x = offered rate, log10; y = p99, log10. Points where `kept_up=false` render as open circles in the alert colour and the segment beyond them is `strokeDash: [4,3]`.
Alt: *"p99 latency against offered request rate for each variant, split by driver family. All variants are flat to about 12 000 requests per second; the GORM variants bend upward first, at 18 000, and stop keeping up at 26 000, where raw pgx is still flat."*
Finding: the knee position, and that pinning the pool moves it right far more than changing library does.

**3. `gc-cpu-fraction` — allocations become a mechanism.**
`line`, x = offered rate (log10), y = `/cpu/classes/gc/total` ÷ `/cpu/classes/total` as a percentage, linear from zero. Column-facet by driver family, colour by variant.
Alt: *"Fraction of CPU spent in garbage collection against offered rate. Raw pgx stays under 2 per cent across the range. The reflective variants climb from 3 to 11 per cent as the rate rises, so the extra allocations show up as CPU the query cannot use."*
Finding: this is where "allocations per op matter" is either earned or retracted — and it is the chart the post's correction hangs on.

**4. `latency-shape` — the raw sample shape, not three numbers.**
Row-facet per variant, height 34 each, shared x. Layer 1: `area` over log-spaced latency bins (density, `interpolate: "monotone"`), giving a ridgeline. Layer 2: `tick` marks of a seeded 1-in-500 subsample of the raw array at `opacity: 0.12`, so the reader sees actual points. Layer 3: `rule` at p50 and p99 with small labels. Tier L, suite S1, rungs v0 and v1 as a two-column facet.
Alt: *"Latency distributions for each variant, drawn from the raw sample arrays. At library defaults, GORM's distribution has two humps — one near 40 microseconds and a second near 900 microseconds. After the connection pool is pinned, the second hump disappears and the distribution is single-peaked, like every other variant."*
Finding: **the bimodality is the unpinned pool made visible.** The second mode is connection establishment under `MaxIdleConns=2`. This is the single most persuasive image in the repo.

**5. `tier-paired` — the network floor swallows the difference.**
Dumbbell: row per variant, column-facet per suite. `rule` from Tier L p50 to Tier C p50; `point` filled circle at Tier L, hatched square at Tier C. A translucent band spanning `S0_Ping` p50→p99 for Tier C sits behind every row. x log10.
Alt: *"Each variant's median latency on loopback joined by a line to the same variant's median against RDS. Every line is roughly the same length, about 0.4 milliseconds, and all the Tier C endpoints fall inside the shaded band that marks the measured network round trip."*
Finding: the L→C displacement is constant across variants; the shading shows the spread is inside the floor.

**6. `statements-per-op` — the N+1 bar.**
Horizontal `bar`, y = suite, colour = variant family, `yOffset` grouping, `text` layer with the exact value, x linear from 0, `rule` at 1.0 labelled "one statement per operation".
Alt: *"Statements issued per operation, by suite. Every variant issues exactly one statement everywhere except the order-details suite, where GORM's Preload issues three and Bun's relation loading issues two, against one for the hand-written json_agg query."*
Finding: N+1 is real, it is confined to one suite, and it is counted rather than asserted.

**7. `decomposition-waterfall` — where the microseconds go.**
Waterfall: `bar` with `y`/`y2` from running cumulative sums, x = ordered layer, colour = ordinal ramp, the residual bar in the alert colour, `errorbar` on each step, `text` labels of each Δ.
Alt: *"A waterfall from raw pgx's 38 microseconds up to GORM's 62 microseconds for one four-table join. The database/sql layer adds 5.4 microseconds, reflective mapping 3.0, GORM's scan and callbacks 6.7, GORM's statement building 4.9, and 1.7 microseconds are unaccounted for."*

**8. `ladder` — the one change that bought the speedup.**
`line` + `point`, x = rung v0..v4 (ordinal), y = p99 log10, one line for the pgx side and one for the GORM side, `text` annotations naming each rung's single change, `errorband` for the CI.
Alt: *"p99 latency across five tuning rungs. The GORM line drops sharply from rung zero to rung one — the only change is pinning both connection pools identically — and then moves little. The pgx line is nearly flat throughout."*
Finding: the ladder's first step is most of the published gap.

---

## C. `README.md` on `main`

### C.1 First three lines — literal text

```markdown
# db-lt — what a Go ORM actually costs

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/hero.dark.svg">
  <img alt="Median latency for seven Go database variants on one four-table join. On loopback the bars span 41 to 128 microseconds; against RDS in the same availability zone every bar sits between 0.45 and 0.50 milliseconds on top of a 0.41 millisecond network floor, and the variants are indistinguishable." src="charts/hero.light.svg">
</picture>

<!-- db-lt:headline:begin -->
**On loopback, GORM at library defaults is 3.1× the p50 of raw `pgx` on a four-table join — and
2.15× of that gap disappears the moment both connection pools are pinned to the same numbers.**
**What survives pool pinning is 24 µs, split across four layers that this repo measures separately.**
**Over a real network to RDS in the same AZ, the entire seven-variant spread is 53 µs against a
412 µs network floor — below this run's noise floor. Your ORM overhead is invisible behind 0.4 ms of network.**
<!-- db-lt:headline:end -->

```bash
make up && make verify && make bench && make report   # Tier L, Docker, ~25 min, $0
```
```

The block between the markers is written by `report-generator -readme`; CI fails if it is stale. That is how the README's headline numbers cannot drift from `results/`.

### C.2 Outline

1. Title, hero, generated headline block, `make bench` (above).
2. **What this answers** — four questions in four lines; link to the post.
3. **Read the honest version first** (§C.3) — deliberately in the first third.
4. **The variant / branch / tag table** (§C.4).
5. **The findings** — six one-line findings, each with its chart and a link to the report section, including the refuted one.
6. **Reproduce this** — Tier L block (free), Tier C block (cost line), expected runtimes, `make down`.
7. **The dataset** — what's in `results/`, how to read a `.lat.zst`, the `.json.gz` audit subset, speedscope links pinned to the tag.
8. **Methodology in one paragraph** + link to `docs/METHODOLOGY.md`; the "12 implementations, one golden fixture, byte-identical output" sentence.
9. **Layout**, **Licences** (Apache-2.0 code, CC-BY-4.0 data), **Cite this**, **Prior art and who I disagree with**.

### C.3 The honesty section — literal content, first third of the page

> ### Configuration choices that cut against a fair fight
> Every one of these is deliberate. Naming them here is the price of making them.
> 1. **Rungs v0–v2 run GORM without batching**, one INSERT per order line. That is a worst case and it is the library default. `ladder/v3` fixes it and the report shows what it bought.
> 2. **`gorm-builder` sets `SkipDefaultTransaction: true` from the start.** GORM wraps every write in a transaction by default; charging that to "ORM overhead" would be a strawman. It is measured once, separately, in `reports/report.md` §9.
> 3. **`gorm-raw` runs byte-identical SQL to `sqlx-stdlib` for C2–C6.** Those five suites measure row scanning, not query strategy. Only C1 and S1–S5 differ in what is sent to the server.
> 4. **The suite mix is read-heavy and single-row-heavy**, which flatters the raw drivers. A write-heavy application will see a different balance.
> 5. **Tier L runs Postgres in Docker on the same box**, over loopback. That is not your production topology; it is a CPU isolation rig. Tier C exists because of that, and where the two disagree, Tier C is the one that describes your service.
> 6. **`bun` is not part of the layer decomposition.** Its design does not differ from a neighbour by exactly one layer, so including it in the subtraction chain would be arithmetic theatre.
> 7. **The RDS parameter group is not identical to the Docker `postgres.conf`.** The deltas are listed in `docs/TIERS.md`; three of them cannot be set on RDS at all.

### C.4 The §4 table

```markdown
| Variant | Directory | Stack | Report |
|---|---|---|---|
| pgx-raw | [`variants/pgx-raw/`](variants/pgx-raw/) | pgx/v5 native, hand SQL | [§5](reports/report.md#5-latency-by-variant-tier-l) |
| sqlc-pgxpool | [`variants/sqlc-pgxpool/`](variants/sqlc-pgxpool/) | sqlc → pgxpool | … |
| sqlc-stdlib | … | sqlc → database/sql via stdlib shim | … |
| sqlx-stdlib | … | sqlx reflective mapping | … |
| gorm-builder | … | GORM query builder + Preload | … |
| gorm-raw | … | GORM `.Raw().Scan()` | … |
| bun | … | uptrace/bun | … |

| Rung | Branch | The one change | Diff from previous |
|---|---|---|---|
| v0 | [`ladder/v0`](../../tree/ladder/v0) | library defaults on both sides | — |
| v1 | [`ladder/v1`](../../tree/ladder/v1) | pools pinned identically | [`v0…v1`](../../compare/ladder/v0...ladder/v1) |
| v2 | [`ladder/v2`](../../tree/ladder/v2) | prepared-statement cache | [`v1…v2`](../../compare/ladder/v1...ladder/v2) |
| v3 | [`ladder/v3`](../../tree/ladder/v3) | pgx `Batch`, GORM `CreateInBatches` | [`v2…v3`](../../compare/ladder/v2...ladder/v3) |
| v4 | [`ladder/v4`](../../tree/ladder/v4) | binary params, typed scan targets | [`v3…v4`](../../compare/ladder/v3...ladder/v4) |

**Published run:** [`db-lt/2026-08-14-run3`](../../releases/tag/db-lt%2F2026-08-14-run3) —
`c7i.2xlarge` + `db.m7g.2xlarge`, REPS=10, `results/2026-08-14T09-12-33Z-c7i2xl-run3/`.
```

### C.5 The cost line

> **Tier L costs nothing** — Docker on your laptop, about 25 minutes.
> **Tier C cost $4.60 for the published run**: `c7i.2xlarge` at $0.357/h × 2.6 h = $0.93; `db.m7g.2xlarge` single-AZ at $0.928/h × 2.6 h = $2.41; 200 GB gp3 with 6 000 provisioned IOPS and 250 MB/s, prorated = $1.26; same-AZ transfer $0. `make down` destroys all of it and `shutdown -h +90` is armed in user-data regardless.

The figure is not hand-typed: `make cost` reads `infra/pricing.<region>.json` (captured from the AWS Pricing API at provision time and committed under `infra/runs/<run-id>.pricing.json`), writes `estimated_cost_usd` into `env.json`, and the README quotes the recorded value of the published run through the generated block. Never quote a price you did not record.

---

## D. `docs/`

```
docs/METHODOLOGY.md      trimmed BENCHMARK-STANDARD (D.1)
docs/DATATYPES.md        every column type, and why (D.2)
docs/DECOMPOSITION.md    the subtraction argument and its falsification test (D.3)
docs/LIMITATIONS.md      what this does not measure (D.4)
docs/VARIANTS.md         per-variant construction notes, pool matrix, what each isolates
docs/LADDER.md           the five rungs, the exact diff of each, what each bought
docs/TIERS.md            Tier L vs Tier C rigs; the RDS parameter-group delta table
docs/POOLING.md          the thesis in long form: pool defaults across pgx/database/sql/GORM/bun
docs/RESULTS-SCHEMA.md   schema_version 2, field-by-field, plus how to read a .lat.zst
docs/CHARTS.md           chartkit v1: palette, axes, legend, render pipeline, how to re-render
docs/REPRODUCE.md        the long version of the README's reproduce section, both tiers
docs/images/             flame-*.png, trace-*.png, before/after pairs
```

### D.1 `METHODOLOGY.md` — exactly what is cut and added

**Cut** (with the reason, stated in a `<!-- -->` at the top of the file so the next repo's copy is easy):
- The header block naming `srikar@pred.app` and referencing `BLOG-RESEARCH-PROGRAM.md` → replaced by `srkyaganti@gmail.com` and a link to the post.
- Every mention of the other program repos (`pm-venue-lab`, `orderbook-lt`, `nats-kafka-lt`) and the "consistency is the branding" framing.
- §2's program-wide layout rationale → a 12-line repo map of this repo.
- §6's `bench-infra` module internals and broker topology (3 brokers + 1 client, `c7gn`) — not applicable; the pinning non-negotiables stay.
- §9's JSON-encoder axis examples and Protobuf interpretation guidance → replaced by db-lt's own matrix (D.1 additions).
- §14's provenance sentence "derived from verified defects in the existing private harnesses" → "each of these has bitten a real harness." No pointer to private code.
- §17 open decisions — all three are resolved here (Vega-Lite; both tiers; `bench-infra` as a module) and stated as decisions.
- §11's cross-repo consistency argument; the file keeps the concrete style rules only.

**Added** (db-lt-specific, ~40% of the resulting file):
- The 12-suite catalogue with per-suite op counts, worker counts, parameter ranges, and mutation status.
- **The pool matrix**: `max_conns`, `min_conns`, `max_idle`, lifetimes and statement-cache mode for all 7 variants at every rung, and the assertion in `make verify` that all seven report identical values at v1+.
- The statement-counting mechanism (pgx `QueryTracer`, GORM `Callback`, `database/sql` via a wrapping `driver.Connector`), and the measured overhead of counting (a clean-vs-counted A/A pair; counting must sit below the noise floor or the counts move to the instrumented pass).
- The statistics definitions from §A.4, stated once, normatively.
- The A/A protocol: which variant, which label, that it runs in every tier and every rung, and how the floor propagates into annotations.
- `S0_Ping` as the definition of the network floor, and the exact subtraction it anchors.
- Golden-fixture normalisation: `NUMERIC` rendered as canonical decimal strings, `TIMESTAMPTZ` as RFC3339 UTC, enums as their integer value **and** their Go constant name, rows ordered by primary key, JSON keys sorted, SHA-256 of the normalised stream compared across all 7 variants.
- Tier C specifics: RDS instance class, pinned minor, parameter-group deltas, Performance Insights, why not Aurora and not Serverless.
- The decomposition additivity test (D.3) as part of the protocol, not as commentary.

### D.2 `DATATYPES.md`

One section per column, each ending in a one-line justification and a "what changes if you pick the other thing" line. The decisions the reader will argue with, stated up front:

| Choice | Decision | One-line reason |
|---|---|---|
| Enums | **`SMALLINT` NOT NULL + a Go typed int enum + a `CHECK` on the range + a reference table for names** | Text enums make every driver's string handling part of the measurement; an integer column makes the enum free on the wire and identical across all seven variants |
| Money | `NUMERIC(12,2)` | Exact, and it is what the argument is about — `NUMERIC` decoding is precisely where pgx's `Numeric` and GORM's `float64` diverge, so it must not be hidden behind `DOUBLE PRECISION` |
| Money in Go | `decimal` as a `[16]byte`-free struct at the domain boundary, converted **outside** the measured window | §14.4 — the private harness ran `big.Rat` conversions inside the timed op on one side only, and inverted its own result |
| Keys | `BIGINT GENERATED ALWAYS AS IDENTITY` | `SERIAL` is legacy and its sequence ownership differs from identity in ways that show up in `INSERT … RETURNING` plans |
| Timestamps | `TIMESTAMPTZ`, all writes in UTC | The only type where GORM, pgx and `database/sql` agree without a driver-specific option |
| Tags | `TEXT[]` | Array decoding is a genuine driver difference and belongs in the measurement, once, in one column |
| Text | `TEXT` everywhere, length enforced by `CHECK` | `VARCHAR(n)` buys nothing in Postgres and invites a "you tested varchar" objection |
| Search | `pg_trgm` GIN on `products.name` | C5 is a real index scan, not a sequential scan pretending to be one |

### D.3 `DECOMPOSITION.md`

Sections: (1) the claim — total = Σ layers; (2) the chain and why each adjacent pair differs by exactly one layer, with the diff between the two variant directories as evidence; (3) the four threats — different SQL text between neighbours, extended vs simple protocol, per-variant inlining differences, and pool state carrying across the pair — and how each is controlled; (4) the residual test as the falsification criterion, with the rule that a residual above the noise floor demotes the table from "additive" to "descriptive" **in the generated output, automatically**; (5) why `bun` is outside the chain; (6) what would make me abandon the decomposition entirely.

### D.4 `LIMITATIONS.md`

One numbered list, no hedging, each item ending in what it would take to remove it: single Postgres version and minor; one schema and one row distribution; read-heavy mix; no connection churn from an autoscaling app tier; no pgbouncer; no TLS on Tier L and TLS on Tier C (that asymmetry is itself in the L↔C delta and is quantified); no cross-AZ or cross-region tier; single client host, so no fan-in effects; percentiles beyond p99.9 not reported because 20 000 samples per rep cannot support them; Go 1.26 only; results are from `us-east-1` and RDS tail behaviour varies by region; `kept_up=false` cells excluded from percentile claims and listed explicitly.

---

## E. CI — `.github/workflows/`

Three files. Runners pinned to `ubuntu-24.04`. Every third-party action pinned by commit SHA. `permissions: contents: read` at the top of each file. `concurrency: {group: ${{github.workflow}}-${{github.ref}}, cancel-in-progress: true}`. Go from `go-version-file: go.mod`.

### E.1 `ci.yml`

```yaml
name: ci
on: [push, pull_request]
jobs:
  build:            # §13.1 + §13.2 + go mod tidy diff + no-committed-binaries
    steps:
      - go build ./...
      - go vet ./...
      - go mod tidy && git diff --exit-code -- go.mod go.sum
      - ./scripts/check-no-binaries.sh          # §14.17, see F.1
      - gofmt -l . | tee /dev/stderr | wc -l | grep -qx 0

  race:             # §13.3
    steps: [ go test -race -count=1 ./... ]

  verify:           # §13.4 — the one that must never go red
    services:
      postgres:
        image: postgres@sha256:<the same digest Tier L uses>
        env: {POSTGRES_USER: dblt, POSTGRES_PASSWORD: dblt, POSTGRES_DB: dblt}
        options: >-
          --health-cmd "pg_isready -U dblt -d dblt" --health-interval 2s
          --health-timeout 2s --health-retries 30
        ports: ['5432:5432']
    steps:
      - make migrate
      - make seed SCALE=tiny            # ~5k rows, deterministic, seed 42
      - make verify                     # golden fixture, all 7 variants byte-identical
      - make verify-pools               # asserts all variants report identical pool config

  pipeline:         # §13.5 — prove bench → report end to end
    services: [ same postgres digest ]
    env: { RESULTS_DIR: ${{ runner.temp }}/results-ci }
    steps:
      - make migrate && make seed SCALE=tiny
      - make bench SHORT=1              # COUNT=2000 REPS=2 RATE=off, writes to $RESULTS_DIR
      - make report RUN_ID=ci REPORTS_DIR=${{ runner.temp }}/reports CHARTS_DIR=${{ runner.temp }}/charts
      - git status --porcelain | tee /dev/stderr | wc -l | grep -qx 0   # the pipeline never dirties the tree

  readme:           # §14.19
    steps: [ ./scripts/run-doc-commands.sh README.md docs/REPRODUCE.md ]
```

**Postgres in CI** is the *same image digest* the Tier L run used — pinned in `Makefile` as `PG_IMAGE ?= postgres@sha256:…`, referenced by `docker-compose.yml`, the workflow, and `env.json`. One digest, four places, no drift.

**Short mode** never writes into the repo. `RESULTS_DIR` defaults to `results/` and CI overrides it to `$RUNNER_TEMP`; the `git status` assertion at the end of the `pipeline` job is what proves it, and it doubles as a check that `make bench` does not leave stray binaries at the root.

**`scripts/run-doc-commands.sh`** extracts every fenced ```bash / ```console block from the named files and executes it. A block is skipped only if it carries an explicit info-string annotation, and the script **fails on any unannotated block it cannot run**:

| Annotation | Meaning | What CI does instead |
|---|---|---|
| (none) | must run | runs it |
| `ci:skip=needs-aws` | Terraform / RDS | `terraform fmt -check`, `terraform init -backend=false`, `terraform validate`, and `make -n <target>` |
| `ci:skip=needs-run-artifacts` | operates on a full published run | asserts the referenced paths exist in `results/` |
| `ci:skip=<other>` | anything else | fails — only the two reasons above are accepted |

**Never gate on numbers.** Stated as a comment block at the top of `ci.yml`, and enforced by `scripts/ci-no-thresholds.sh`, which fails if any workflow file mentions `p50|p99|latency|ns_per_op` in a comparison. A tripwire, not a policy document.

### E.2 `links.yml` (scheduled, weekly)

Checks that every speedscope URL and every `raw.githubusercontent.com` sample link in `README.md`, `reports/report.md` and `docs/` returns 200 with permissive CORS. On failure it opens an issue; it does not gate pushes, because an external host's outage must not turn the build red.

### E.3 `determinism.yml` — the one check that does four jobs

```yaml
name: determinism
on: [push, pull_request]
jobs:
  regenerate:
    steps:
      - uses: actions/checkout   # full, results/ included
      - run: make report          # committed results only; no DB service in this job at all
      - run: git diff --exit-code -- reports charts README.md
      - run: go run ./cmd/report-generator -check
      - run: sha256sum -c reports/index.sha256
```

This job has **no Postgres service and no AWS credentials**, which is the point: if `make report` succeeds here, it provably touched no network and no database. A green run simultaneously enforces (1) the report generator is deterministic, (2) `results/` is committed and complete, (3) the committed reports/charts/README headline match the committed data, and (4) a stranger can reproduce every published table and chart offline. One check, four rules.

Chart rendering inside this job uses the digest-pinned Node container so font metrics match the maintainer's machine byte for byte:

```makefile
RENDER_IMAGE ?= node:22.11.0-bookworm-slim@sha256:<digest>
charts: ; docker run --rm -v $(PWD):/w -w /w $(RENDER_IMAGE) sh -c \
	'npm ci --ignore-scripts && node scripts/render-charts.mjs && node scripts/svg-normalize.mjs'
```

`package.json` + `package-lock.json` are committed with `vega`, `vega-lite`, `vega-cli` pinned exactly.

---

## F. Repo hygiene

### F.1 `.gitignore` + the real fix for §14.17

```gitignore
/bin/
# bare root binaries — one line per cmd/, because a glob here would swallow real files
/dblt-bench
/dblt-verify
/dblt-seed
/dblt-probe
/report-generator
*.test
*.out
!*.vl.json
/node_modules/
/.terraform/
*.tfstate
*.tfstate.backup
.DS_Store
```

Listing names is necessary but not sufficient — a new `cmd/` gets forgotten. `scripts/check-no-binaries.sh` runs in CI and pre-commit: for every tracked file, fail if it is >1 MB and has ELF/Mach-O/PE magic, or if it has the executable bit and is not under `scripts/` with a shebang. `make build` always uses `-o bin/`; there is no target that produces a root binary.

`.gitattributes`:

```
*.zst      binary
*.json.gz  binary
*.pprof    binary
charts/*.svg   linguist-generated=true -diff
reports/*.md   linguist-generated=true
reports/tables/*.csv linguist-generated=true
```

Generated files stay committed and reviewable-by-regeneration, but PR diffs stay readable.

### F.2 `CITATION.cff`

```yaml
cff-version: 1.2.0
message: "If you use this dataset or these findings, please cite it."
title: "db-lt: what a Go ORM actually costs, measured"
abstract: >-
  Seven Go PostgreSQL access variants measured on one schema and one golden fixture,
  on loopback and against RDS in the same availability zone, with raw latency sample
  arrays, statement counts, and a five-rung cumulative tuning ladder.
type: dataset
authors:
  - family-names: Yaganti
    given-names: Srikar
    email: srkyaganti@gmail.com
    orcid: ""
repository-code: "https://github.com/srkyaganti/db-lt"
url: "https://github.com/srkyaganti/db-lt"
license: Apache-2.0
license-url: "https://github.com/srkyaganti/db-lt/blob/main/LICENSE"
version: "2026-08-14-run3"
date-released: 2026-08-14
keywords: [go, postgresql, benchmark, orm, gorm, sqlc, pgx, connection-pool, latency]
```

### F.3 Licence

**Apache-2.0 for code** (`LICENSE`) — the express patent grant and the `NOTICE` convention are what corporate readers check, and this repo is a work sample aimed at exactly those readers; MIT offers nothing extra in return. **CC-BY-4.0 for the dataset** (`LICENSE-DATA`, covering `results/`, `profiles/`, `reports/`, `charts/`) — attribution becomes a licence term rather than a request, which is the correct posture for a repo whose entire asset is the measurement. Both named in the README and in `CITATION.cff`.

### F.4 `results/` and `profiles/` commit policy, and the size problem

**Policy**
- `results/<run-id>/` is committed, append-only, never rewritten. `results/PUBLISHED` is a one-line file naming the run the committed reports were generated from.
- `profiles/<run-id>/` is committed for **published** runs only. Exploratory instrumented passes are not committed; the standard's "profiles are tens of kilobytes" holds for pprof but not for `runtime/trace`, so `trace-*.out` is committed for two variants only (`pgx-raw`, `gorm-builder`) and the rest are regenerable from `make profile`.
- Pruning a superseded run is an explicit `chore(results): prune <run-id> — superseded by <run-id>` commit stating why; the tag keeps it retrievable forever. Never a silent rewrite, never `git filter-repo`.

**Size, computed**

Full matrix: 2 tiers × 7 variants × 12 suites × 10 reps = 1 680 cells. 20 000 samples/rep for S0–S5 and C1, 5 000 for C2–C6 → ≈ 12 500 average → 21 M samples per published run.

| Encoding | Bytes/sample | Per run | Verdict |
|---|---|---|---|
| JSON array, plain | ~8 | **168 MB** | no |
| JSON array, gzip -9 | ~3.0 | **63 MB** | technically fine, unpleasant to clone; ~190 MB across the three runs I expect to publish |
| `uint32` ns, byte-plane shuffled, zstd-19 | ~0.85 | **18 MB** | yes |

**Decision — and it is not downsampling.** Raw arrays are stored as `uint32` nanoseconds (clamped at 4.29 s, with an `overflow_count` field that must be zero for a publishable run), transposed into four byte planes so the high-order plane is nearly constant, then zstd-19. ≈18 MB per published run, ≈30 MB with `timeseries/` and `profiles/`. Three published runs ≈ 90 MB. Comfortable.

To keep the §10 contract intact and to let a reader with nothing but `gzip` and `jq` verify the headline, the **audit subset** — every cell that backs a number printed in `reports/report.md`, about 40 cells — is *additionally* committed as plain `samples/**/*.json.gz` in the §10 schema, ≈2.5 MB. Both encodings ship; `dblt-samples --json <file.lat.zst>` converts any cell on demand, and a CI round-trip test asserts `zst → json` is byte-identical to the committed `.json.gz` for every audit cell.

If a future matrix ever pushes past ~500 MB, the answer is a **`db-lt-data` sibling repo pinned as a submodule at a tag** — the dataset stays in git, stays citable, stays diffable, and `raw.githubusercontent.com` links keep working. Explicitly rejected: Git LFS (breaks the raw links speedscope depends on, and meters bandwidth), and any form of storing fewer samples.

---

## G. The blog post skeleton

**Working title:** *Part 2: Database Access in Go — what an ORM actually costs, and the correction I owe you.*
Canonical on the blog, tagged `db-lt/2026-08-14-run3`, SVGs vendored (not hotlinked), every chart captioned with a permalink to the raw sample file at the tag plus the exact command.

| # | Section | Anchor chart | Job |
|---|---|---|---|
| 1 | **What I promised, and what I got wrong** | none | The correction, up front, before any new claim |
| 2 | **The four questions** | none | Frame; state the adversarial choices (README §C.3, condensed to seven bullets) |
| 3 | **The instrument, and what it cannot see** | A/A table + `latency-shape` A/A panel | Noise floor published before findings |
| 4 | **The thing that was never about the ORM** | `latency-shape` | The bimodal GORM distribution at default pool settings. The thesis |
| 5 | **One change, measured** | `ladder` | `git diff ladder/v0..ladder/v1` is one file; it removes 2.15× |
| 6 | **What's actually left** | `decomposition-waterfall` | The subtraction table, with the residual stated |
| 7 | **N+1, counted rather than rumoured** | `statements-per-op` | Closes the `:102` promise; also says it's one suite out of twelve |
| 8 | **Allocations: where the correction lands** | `gc-cpu-fraction` | Allocations buy GC CPU headroom under rate, not p50 latency |
| 9 | **Then I put it on a real network** | `tier-paired` (and `hero`) | The refutation of my own premise. The punchline, not a footnote |
| 10 | **So when does the ORM cost you anything** | none | Three concrete conditions, one counter-condition |
| 11 | **Limitations, and what would change my mind** | none | Link `docs/LIMITATIONS.md`; name the result that would falsify §4 |
| 12 | **Reproduce this** | none | See below |
| 13 | **Appendix** | all | Link `reports/report.md`, `reports/benchstat.txt`, the tag, the dataset licence |

### G.1 The correction the post owes

Four items, in section 1, before anything new is claimed. Three of the four are corrections to `notes-on-performance` and one is a correction to how the promise was made.

1. **"Memory allocations per operation matter more than raw query time."** The harness that produced the number behind that sentence had `allocs_per_op` and `bytes_per_op` transposed — a byte count was labelled as an allocation count and vice versa. Every allocation claim from that harness is inverted. Re-measured cleanly, the claim as phrased is **wrong for the workload I described**: at the rates a single service actually offers, allocation differences move p50 by less than the noise floor. They move the *knee* — where the system stops keeping up — and they move GC CPU fraction, which is a different and more useful claim than the one I made.
2. **"`pgxpool` is a meaningfully different engine from `database/sql`."** True, and this post shows the mechanism — but the gap I was about to attribute to that difference was mostly **configuration**: `database/sql`'s `MaxIdleConns=2` against `pgxpool`'s `max(4, NumCPU)`. Pinning both erases 2.15× of it. I was about to publish an engine comparison that was a defaults comparison, which is what most published sqlc-vs-GORM benchmarks are.
3. **"GORM's `Preload` generates N+1 queries — not as a rumor but as something you can see in the data."** Nothing in the old harness counted statements, so at the time nobody could have seen it in the data, including me. It now counts them, the claim is **confirmed**, and it is confined to one suite out of twelve — which makes it a smaller claim than the sentence implied.
4. **"Raw results are published — every benchmark writes JSON with the full sample array."** It didn't. That was aspirational and I wrote it as fact. It does now: 21 million samples per run, committed, with a converter and an ungzip-able audit subset for the headline cells.

And the meta-correction, one line: *announcing four findings before running the experiment is how three of them came out wrong. This post's findings were written after the data, and the one that refutes my own premise is the headline.*

### G.2 "Reproduce this" — exact contents

1. **Tier L, free, ~25 minutes** — the four commands from the README, verbatim, plus expected output shape and the row counts `make seed` produces.
2. **Tier C, $4.60, ~2.6 hours** — `make up TIER=cloud`, `make bench TIER=cloud REPS=10`, `make profile TIER=cloud`, `make report`, `make down`. The `terraform.tfvars` used is committed at `infra/runs/2026-08-14T09-12-33Z-c7i2xl-run3.tfvars`. Cost breakdown from README §C.5. `shutdown -h +90` is armed regardless of whether you remember `make down`.
3. **Regenerate every table and chart offline, no database, no AWS:** `make report` — and the statement that CI does exactly this on every push and fails on any diff.
4. **Per-headline permalinks**: a table of every number quoted in the post → the raw sample file at the tag → the report section → the chart.
5. **Recompute my percentiles and disagree**: a six-line Go snippet reading `dblt-samples --json` output, plus the exact definition (median-of-reps, linear interpolation, bootstrap CI, seed 42) so a disagreement can be about the method rather than about arithmetic.
6. **Interactive flamegraphs**, speedscope links pinned to the tag, verified live before publish.
7. **What will differ on your machine** — three named things (CPU generation, Postgres minor, kernel), and the note that Tier L numbers are only comparable within one `env.json`.

---

## Files this subsystem owns

`/Users/srikaryaganti/workspaces/personal/blog/BENCHMARK-STANDARD.md` is the governing document; the design above satisfies §§2, 3, 10, 11, 12, 13, 15 and every entry in §14 that touches a reader-facing artifact — specifically §14.1 (assertion in `report.Load`), §14.8 (`error_classes` keyed by SQLSTATE), §14.11/12 (raw arrays committed), §14.17 (`check-no-binaries.sh`), §14.18 (`summary.json` unread), §14.19 (`run-doc-commands.sh`), §14.20 (`stmts/op` derived), and the three framing bullets (README §C.3, T8's shared-SQL disclosure, the automatic noise-floor annotation that puts the caveat in the same cell as the number).