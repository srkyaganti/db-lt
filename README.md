# db-lt

**What does a Go ORM actually cost against PostgreSQL — and how much of the published
sqlc+pgx-versus-GORM gap is really just an unpinned connection pool?**

Five access-layer implementations, one schema, one workload, one golden correctness
fixture. The gap between them is reported by **subtraction between adjacent
implementations**, not as a leaderboard, so each number has a name: this much is
`database/sql`, this much is reflective row mapping, this much is GORM's per-call
machinery, this much is the SQL GORM chose.

> **Status.** The local tier runs end to end and produces real numbers for every
> variant: `make up && make migrate && make seed && make verify && make bench && make report`.
> The cloud tier is written and validates but has **never been applied** — nothing in
> `results/` came from it. No run has been published yet, and this README will lead
> with a headline finding when there is one rather than with a promise.

---

## Why this exists

Most published comparisons of Go database libraries share a defect: they open one side
with `pgxpool.New` and the other with a bare `gorm.Open`, which inherits
`database/sql`'s defaults — `MaxIdleConns=2`. Under concurrency the ORM side then
reopens connections continuously while the other runs warm. The result is real, and it
is a measurement of two pool configurations rather than of two libraries.

This repo pins both pools across **all six knobs** and then decomposes what is left.
The prediction, to be committed before the first cloud run in
[`docs/PREREGISTRATION.md`](docs/PREREGISTRATION.md), is that pinning removes most of
the headline gap and that what survives is small enough to vanish behind a real
network.

It also replaces a private harness of mine that could not support its own conclusions:
that one swapped bytes-per-op and allocs-per-op, shared a `*rand.Rand` across every
worker, warmed up by mutating the database, matched driver error strings literally so
one library's happy path was the other's failure, and never wrote a single GORM result
file. Its defects are the acceptance criteria here rather than a to-do list — see
[`docs/design/06-adversarial.md`](docs/design/06-adversarial.md).

## The variants

All of them speak PostgreSQL through **`pgx/v5`**; the four `database/sql` variants
share one `*sql.DB` over `pgx/v5/stdlib`. `lib/pq`, `bun/driver/pgdriver` and `go-pg`
are banned, so no comparison ever conflates a wire-protocol implementation with a
library.

| Variant | Pool | Query text | Row → struct | Associations |
|---|---|---|---|---|
| `pgx-raw` | pgxpool | hand-written | hand-written `Scan` | — |
| `pgx-stdlib` | database/sql | hand-written | hand-written `Scan` | — |
| `sqlx-stdlib` | database/sql | hand-written | `reflectx` | — |
| `gorm-raw` | database/sql | hand-written | GORM `ScanRows` | — |
| `gorm-builder` | database/sql | GORM builder | GORM `ScanRows` | `Preload` |

`pgx-stdlib` is the load-bearing one. It runs **byte-identical SQL and identical
hand-written scans** to `pgx-raw`, moved behind `database/sql`, so the difference
between them is the standard library's tax with no ORM involved at all.

**Not yet implemented, and named so nobody assumes otherwise:** `sqlc-pgxpool`,
`sqlc-stdlib` and `bun`. The lattice and the report generator already accommodate
them; the code does not exist.

### Two controls, because the instrument is not free

**`nop`** runs the entire harness path with no database: timer wake-up, goroutine
scheduling, channel handoff, two timestamps. On a development laptop its p50 on the
point-read suite is **56 µs against `pgx-raw`'s 147 µs** — more than a third of that
measurement is the harness. Publishing the 147 without the 56 would attribute the
instrument to PostgreSQL.

**`aa-twin`** runs `pgx-raw` a second time under a different label. Two runs of
identical code differ by some amount, and that amount is the smallest difference this
rig can resolve. The report marks anything below it *below noise* automatically rather
than leaving it to the author's judgement.

### The mixed API suite

The suites above isolate one database operation each. No server does that, so there
is also a suite that times a **whole request** — JSON decode, database work, JSON
encode — with reads and writes interleaved and a configurable number in flight.

```console
$ make bench-mixed MIX_WORKERS=100,500 MIX_READ_PCT=90 MIX_RATE=0
```

The JSON envelope is identical for every variant, so it does not bias the
comparison — it dilutes it, and the dilution factor is what someone choosing a
library actually needs to know.

One thing worth reading before trusting the numbers: **worker count is not
concurrency.** In an open loop the workers are only a ceiling, and at a modest
offered rate 100 and 500 produce identical results because neither binds.
`MIX_RATE=0` selects a closed loop where every worker is always busy and in-flight
equals the worker count. Every sample records the measured `in_flight_mean`, and
the report prints it beside the configured value. See
[`docs/CONCURRENCY.md`](docs/CONCURRENCY.md).

### The ladder

Three branches, each one change from the last, because `git diff` is a better argument
than a paragraph. See [`docs/LADDER.md`](docs/LADDER.md).

| Branch | Change |
|---|---|
| `ladder/v0` | library defaults on both sides — what most published comparisons measure |
| `ladder/v1` | both pools pinned, plus the `database/sql` prefill barrier. **Two files** |
| `ladder/v2` | GORM's own statement cache on top of pgx's |

No ladder run has been executed yet.

## Run it

Needs Docker and Go 1.26. The local tier costs nothing.

```console
$ make up                    # PostgreSQL 17.10, pinned by digest
$ make migrate               # 15 tables, 12 enum reference tables, 24 indexes, 6 views
$ make seed SCALE=0.002      # deterministic; writes the fingerprint and the frozen key set
$ make verify                # see below
$ make bench SCALE=0.002 REPS=10
$ make report                # results/ -> reports/, offline
$ make down
$ make teardown-verify       # cloud tier only: proves nothing is still billing
```

`make bench` depends on `make verify`, so a timing number cannot be produced while the
variants are known to disagree. `verify` runs build, vet, race, generated-file
freshness, the live-database enum drift gates, the seed fingerprint, and the golden
fixture — every variant must produce **byte-identical canonical output** on one
fixture. Each of those gates was checked by deliberately breaking its invariant and
confirming it goes red; a test that cannot fail is not a gate.

Reduce `SCALE`, `RATE_SCALE` and `WINDOW_SCALE` to make a development run fast. Any
run at `SCALE != 1`, under 10 repetitions, or from a dirty tree records
`publishable: false` in `env.json`, and the generated report leads with why.

## Datatypes are measurement decisions

Full argument in [`docs/DATATYPES.md`](docs/DATATYPES.md). The two that matter most:

**Money is `BIGINT` minor units. Never `NUMERIC`.** `NUMERIC` forces pgx into a
heap-allocating `pgtype.Numeric` and the `database/sql` variants into either `[]byte`
parsing or a decimal package. There is no representation of `NUMERIC` that costs the
same on both sides, so any harness reconciling them taxes exactly one side — which is
what inverted the private harness's headline. `BIGINT` arrives as eight binary bytes
into a plain `int64` on every variant: the conversion cost is not equalised, it is
zero everywhere. The scale that turns minor units back into a displayable figure lives
on the currency row, so no `pow10()` ever runs inside a timed operation.

**Enums are `SMALLINT` in the database and typed `int16` in Go.** Native
`CREATE TYPE … AS ENUM` is rejected: its OID is dynamic per database, so pgx resolves
it per connection, sqlc emits a Go `string`, and GORM treats it as a string — every
variant would then ship and decode **text** in the hottest columns in the schema.
Integrity is a foreign key to a reference table rather than a `CHECK`, and the views in
migration `0006` join those back so the data stays legible in `psql` without text in
the fact tables.

Members are defined once, in [`internal/domain/enums.yaml`](internal/domain/enums.yaml).
`cmd/schemagen` emits the Go types, the DDL, the sqlc overrides and the golden
catalogue from it, so the Go constants and the database rows are the same fact rather
than two copies of it.

## Methodology

[`docs/METHODOLOGY.md`](docs/METHODOLOGY.md) is binding. In short: ten repetitions
minimum, open-loop load timed from **intended** send so a system that falls behind
reports the delay rather than hiding it, a published A/A noise floor, raw
per-operation latency arrays committed rather than percentiles alone, and a clean
timing pass kept strictly separate from the instrumented one.

Deltas are computed on **per-repetition means, never percentiles** — percentiles are
not additive, so a chain of percentile differences sums to nothing. Variants are
interleaved by a seeded permutation within each repetition, recorded in `env.json`,
because paired subtraction is only valid if they were.

Statement counting and `pg_stat_statements` run **only** in the instrumented pass. A
pgx `QueryTracer` and a GORM callback are not the same instrument and their overhead
scales with statements-per-operation, so leaving them on during the clean pass would
tax a four-statement path four times as hard as a one-statement path.

| | |
|---|---|
| What each subtraction isolates, and which are not publishable | [`docs/DECOMPOSITION.md`](docs/DECOMPOSITION.md) |
| Pool pinning across `pgxpool` and `database/sql` | [`docs/POOLING.md`](docs/POOLING.md) |
| The two rigs, and what could not be matched between them | [`docs/TIERS.md`](docs/TIERS.md) |
| What this benchmark does not answer | [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md) |
| The mixed API suite, and why worker count is not concurrency | [`docs/CONCURRENCY.md`](docs/CONCURRENCY.md) |
| The planning record, including the adversarial review | [`docs/design/`](docs/design/) |

## Repository layout

```
cmd/            dblt-seed, dblt-bench, dblt-verify, report-generator, schemagen
internal/       domain, seed, keys, pool, store, runner, stats, results, report
variants/       one package per implementation
migrations/     0001 extensions … 0006 views
testdata/       the golden fixture, the seed fingerprint, the frozen key set
infra/          Terraform for the cloud tier
results/        raw per-run JSON, committed — the dataset is the asset
reports/        generated from results/, offline, and committed
```

## Licence

Apache-2.0 for the code ([`LICENSE`](LICENSE)); CC BY 4.0 for the dataset
([`LICENSE-DATA`](LICENSE-DATA)). [`CITATION.cff`](CITATION.cff) if you cite it.
