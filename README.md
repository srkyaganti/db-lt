# db-lt

**What does a Go ORM actually cost against PostgreSQL — and how much of the published
sqlc+pgx-versus-GORM gap is really just an unpinned connection pool?**

Seven access-layer implementations, one schema, one workload, one golden correctness
fixture. The gap between them is reported by **subtraction between adjacent
implementations**, not as a leaderboard, so each number has a name: this much is
`database/sql`, this much is reflective row mapping, this much is GORM's statement
building, this much is `Preload`'s extra round trips.

Everything is measured twice — against PostgreSQL on loopback, where driver CPU is
visible, and against Amazon RDS in the same availability zone, where it may not be.
Where those two disagree is a finding, not a footnote.

> **Status: in construction.** The schema, the integer-enum layer and the correctness
> gates are done and verified against PostgreSQL 17.10. The harness, the variants and
> the infrastructure are not. `make bench` deliberately **refuses to run** until the
> golden-fixture gate exists — a number with nothing asserting the variants agree is
> not a measurement. This README will lead with a hero chart and a headline finding
> when there is one; it will not lead with a promise.

---

## Why this exists

Most published comparisons of Go database libraries share a defect: they open one side
with `pgxpool.New` and the other with a bare `gorm.Open`, which inherits
`database/sql`'s defaults — `MaxIdleConns=2`. Under concurrency the ORM side then
reopens connections continuously while the other runs warm. The result is real, and it
is a measurement of two pool configurations rather than of two libraries.

This repo pins both pools to identical values across **all six knobs** and then
decomposes what is left. The prediction, stated before the first cloud run in
[`docs/PREREGISTRATION.md`](docs/PREREGISTRATION.md), is that pinning removes most of
the headline gap, and that what survives is small enough to vanish entirely behind a
real network.

It also replaces a private harness of mine that could not support its own conclusions —
that one swapped bytes-per-op and allocs-per-op, shared a `*rand.Rand` across every
worker, warmed up by mutating the database, and never wrote a GORM result file at all.
Its twelve defects are the acceptance criteria here rather than a to-do list; see
[`docs/design/06-adversarial.md`](docs/design/06-adversarial.md).

## The seven variants

All seven speak PostgreSQL through **`pgx/v5`** — the five non-`pgxpool` variants share
one `*sql.DB` over `pgx/v5/stdlib`. `lib/pq`, `bun/driver/pgdriver` and `go-pg` are
banned, so no comparison here ever conflates a wire-protocol implementation with a
library.

| Variant | Pool | Query text | Row → struct | Associations |
|---|---|---|---|---|
| `pgx-raw` | pgxpool | hand-written | hand-written `Scan` | — |
| `sqlc-pgxpool` | pgxpool | sqlc | sqlc | — |
| `sqlc-stdlib` | database/sql | sqlc | sqlc | — |
| `sqlx-stdlib` | database/sql | hand-written | `reflectx` | — |
| `gorm-raw` | database/sql | hand-written | GORM `ScanRows` | — |
| `gorm-builder` | database/sql | GORM builder | GORM | `Preload` |
| `bun` | database/sql | bun builder | bun | `Relation` |

Plus two controls. **`nop`** runs the entire harness path with no database at all —
on a development laptop its p50 on the point-read suite is 56 µs against pgx-raw's
147 µs, so more than a third of that measurement is timer wake-up and scheduling, and
publishing the 147 without the 56 would attribute the harness to PostgreSQL.
**`aa-twin`** runs `pgx-raw` a second time under a different label; the gap between
them is the smallest difference this rig can resolve, and the report marks anything
below it "below noise" automatically rather than leaving it to judgement.

### The ladder

Three branches, each one change from the last, because `git diff` is a better argument
than a paragraph. See [`docs/LADDER.md`](docs/LADDER.md).

| Branch | Change |
|---|---|
| [`ladder/v0`](../../tree/ladder/v0) | library defaults on both sides — what most published comparisons measure |
| [`ladder/v1`](../../tree/ladder/v1) | both pools pinned, plus the `database/sql` prefill barrier. **Two files** |
| [`ladder/v2`](../../tree/ladder/v2) | GORM's own statement cache on top of pgx's |

## Try it

Needs Docker and Go 1.26. Nothing here costs money.

```console
$ make up        # PostgreSQL 17.10, pinned by digest
$ make migrate   # 15 tables, 12 enum reference tables, 24 indexes, 6 views
$ make verify    # build, vet, race, codegen freshness, and the drift gates
$ make down
```

`make verify` is the interesting one. It asserts, against a live server, that the
compiled Go enum constants match the reference-table rows exactly, that every enum
column is `smallint` with exactly one foreign key, and that no native enum type or
text-typed status column has crept in. All three gates were checked by breaking the
invariant and confirming they go red — a test that cannot fail is not a gate.

## Datatypes are measurement decisions

Full argument in [`docs/DATATYPES.md`](docs/DATATYPES.md). The two that matter most:

**Money is `BIGINT` minor units. Never `NUMERIC`.** `NUMERIC` forces pgx into a
heap-allocating `pgtype.Numeric` and forces the `database/sql` variants into either
`[]byte` string-parsing or `shopspring/decimal`. There is no representation of
`NUMERIC` that costs the same on both sides, so any harness that reconciles them
charges a tax to one side only — which is precisely what inverted the private harness's
headline. `BIGINT` arrives as eight big-endian bytes in binary on every variant and
lands in a plain Go `int64` on every variant. The conversion cost is not equalised; it
is zero everywhere, by construction. The scale that turns minor units back into a
displayable figure lives on the currency row, not the fact row, so no `pow10()` ever
runs inside a timed operation.

**Enums are `SMALLINT` in the database and typed `int16` in Go.** Native
`CREATE TYPE … AS ENUM` is rejected: its OID is dynamic per database, so pgx must
resolve it per connection, sqlc emits a Go `string` for it, and GORM and bun treat it as
a string — every variant would then ship and decode **text** in the hottest columns in
the schema, which is the opposite of what this repo measures. Integrity is a foreign key
to a reference table rather than a `CHECK`, and the views in `0006` join those tables
back so the data stays legible in `psql` without text in the fact tables.

Members are defined once, in [`internal/domain/enums.yaml`](internal/domain/enums.yaml).
`cmd/schemagen` emits the Go types, the DDL, the sqlc overrides and the golden
catalogue from it, so the Go constants and the database rows are the same fact rather
than two copies of it.

## Methodology

[`docs/METHODOLOGY.md`](docs/METHODOLOGY.md) is the binding version. In short: ten
repetitions minimum with a fresh process each, open-loop load timed from *intended*
send, a published A/A noise floor with any finding below it rendered as "below noise"
rather than as a number, raw per-operation latency arrays committed rather than
percentiles alone, and a clean timing pass kept strictly separate from the instrumented
one.

Statement counting and `pg_stat_statements` run **only** in the instrumented pass. A pgx
`QueryTracer` and a GORM callback are not the same instrument, and their overhead scales
with statements-per-operation — leaving them on during the clean pass would tax a
4-statement path four times as hard as a 1-statement path, which is the same class of
defect this repo exists to avoid.

## Repository layout

```
cmd/            benchmark binaries, probes, generators, the report generator
internal/       the harness — runner, stats, capture, pools, counters, guards
variants/       one directory per implementation; ladder/* branches for the tuning chain
migrations/     0001 extensions … 0006 views
testdata/       the golden fixture every variant must reproduce
infra/          Terraform, both tiers
results/        raw per-run JSON, committed — the dataset is the asset
profiles/       committed .pprof and gctrace logs
charts/ reports/  generated and committed, regenerable offline from results/
docs/design/    the eight planning documents, including the adversarial review
```

## Licence

Apache-2.0 for the code ([`LICENSE`](LICENSE)); CC BY 4.0 for the dataset
([`LICENSE-DATA`](LICENSE-DATA)). [`CITATION.cff`](CITATION.cff) if you cite it.
