# Decomposition

## The claim

Most published comparisons of Go database libraries report a single number: GORM is
*N*× slower than sqlc+pgx. That number is real and it is close to useless, because it
is a sum of at least four different costs that a reader cannot act on separately.

This repository reports the costs individually, by subtracting variants that differ in
exactly one thing.

## The lattice

Each variant is a point on three axes. Nothing else about them varies: same schema,
same data, same pool numbers, same session parameters, same wire protocol.

| Variant | Pool | Query text | Row → struct |
|---|---|---|---|
| `pgx-raw` | pgxpool | hand-written | hand-written `Scan` |
| `pgx-stdlib` | database/sql | hand-written | hand-written `Scan` |
| `sqlx-stdlib` | database/sql | hand-written | `reflectx` |
| `gorm-raw` | database/sql | hand-written | GORM `ScanRows` |
| `gorm-builder` | database/sql | GORM builder | GORM `ScanRows` |

**All five speak PostgreSQL through `pgx/v5`.** The four `database/sql` variants share
one `*sql.DB` opened over `pgx/v5/stdlib`. `lib/pq`, `bun/driver/pgdriver` and `go-pg`
are banned from the repository, so no subtraction can ever conflate a wire-protocol
implementation with a library.

## The subtractions

| Difference | Isolates |
|---|---|
| `pgx-stdlib − pgx-raw` | **the `database/sql` layer** — `driver.Value` boxing, the `sql.Rows` indirection, the `connRequest` channel, and the pool's different semantics |
| `sqlx-stdlib − pgx-stdlib` | **reflective row mapping** versus naming destinations at compile time |
| `gorm-raw − sqlx-stdlib` | **GORM's per-call machinery** — `*gorm.Statement` construction and the callback chain — over identical SQL |
| `gorm-builder − gorm-raw` | **query building and association strategy**, with GORM's Go code held constant |

Read down the column and you have the whole ORM tax, itemised. Read the first row
alone and you have the answer to "how much of the published gap is not the ORM at
all."

## What is deliberately absent

**`gorm-raw − pgx-raw` is never published as a quantity.** It crosses the pool axis
and the scan axis at once, so the difference is not attributable to either. The report
generator builds its table from the lattice coordinates rather than from a
hand-maintained list, so a pair differing in two axes cannot appear by accident.

This matters because it is the most tempting comparison in the repository — the
fastest variant against the ORM — and it is the one that means least.

## Three rules the generator enforces mechanically

Discipline that depends on remembering is discipline that fails at 2 a.m. before a
deadline, so each of these is code rather than a convention.

1. **A delta smaller than the A/A noise floor renders as "below noise", never as a
   number.** The floor is measured in the same run, by executing `pgx-raw` a second
   time under the label `aa-twin`. Two runs of identical code differ by some amount;
   that amount is what the instrument cannot resolve.

2. **A delta between two variants that ran identical SQL is never attributed to query
   building.** Each suite records whether the statements differed, and the verdict
   column says *not attributable* regardless of what the lattice suggests. This is the
   framing failure that sank the harness this repo replaces: five of six of its
   "complex" suites ran byte-identical SQL on both sides, measuring row scanning while
   being labelled ORM overhead.

3. **`stmt_mode` must be single-valued across a report.** Mixing a prepared variant
   with an unprepared one and calling the difference "the ORM" is a specific,
   plausible strawman — and it is factually wrong here, because GORM runs on pgx and
   already has pgx's statement cache. If the field ever varies within a run, every
   delta table is suppressed.

## Means, not percentiles

The deltas are computed on **per-repetition means**, paired by repetition index.

Percentiles are not additive. `p50(A) − p50(B)` is not "the cost of the layer that
differs between A and B", and a chain of such differences does not sum to the
end-to-end gap — it sums to nothing in particular. Means are additive, so the chain
telescopes correctly and a residual is meaningful.

Pairing is only valid if the variants were **interleaved**. If all ten repetitions of
A ran before all ten of B, index *i* of each shares nothing but its number, and any
drift over the session — thermal, cache, background load — lands entirely in the
delta. The runner therefore shuffles variant order with a seeded permutation per
repetition and records every permutation in `env.json`, so a reader can check.

## What would make me abandon this framing

Stated in advance, because a framing you cannot imagine giving up is not a
methodology:

- If the residual — the end-to-end gap minus the sum of the individual layers —
  is consistently larger than the layers themselves, there is an unmodelled cost and
  the lattice is wrong.
- If `pgx-stdlib − pgx-raw` turns out to depend strongly on the suite, then
  "the `database/sql` layer" is not one thing and naming it as one is misleading.
- If every subtraction on the cloud tier lands below the noise floor, the
  decomposition is still correct but it is not the story; the story is that none of it
  is resolvable over a network, and the post should lead with that instead.
