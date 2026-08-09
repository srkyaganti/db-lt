# db-lt — build plan

**Module:** `github.com/srkyaganti/db-lt` · **Go 1.26** · **Postgres 17.5** · Apache-2.0 code, CC-BY-4.0 data
**Governing document:** `BENCHMARK-STANDARD.md` (binding). Every deviation is recorded in §20 and in `env.json.deviations[]`.

This plan merges six critiqued subsystem designs. Every critique patch is applied. Six patch items were overridden as clearly wrong; each is flagged inline with `[PATCH OVERRIDDEN]` and one line of reason. Every cross-subsystem contradiction is resolved once, in §2 (types), §7 (pools), §10 (timing boundary), §11 (capture), §15 (tiers), and stated nowhere else.

---

## 0. What this repo argues, in three sentences

At library defaults on loopback, GORM's p50 on a four-table join is ~3× raw `pgx` — and pinning both connection pools to the same numbers, a one-file diff, removes most of that gap before a single line of ORM code changes. What survives pool pinning is a small, decomposable stack of costs — `database/sql`'s per-call machinery, reflective row mapping, GORM's statement building, and `Preload`'s extra round trips — which this repo separates and measures individually, with a falsifiable interaction test rather than a telescoping identity. Against RDS in the same availability zone, the entire seven-variant spread sits inside the measured network floor, so the ORM overhead that is 3× on loopback is not resolvable at all over a real network — and that disagreement between the two tiers is the finding, not a footnote.

---

## 1. Repo layout (full tree, annotated)

```
db-lt/
├── Makefile                          §16. SHELL=bash, .ONESHELL, .SHELLFLAGS=-euo pipefail -c
├── go.mod  go.sum                    Go 1.26; no direct dep marked // indirect (CI-enforced)
├── CITATION.cff  LICENSE  LICENSE-DATA
├── .gitignore  .gitattributes        §19; /*.out only, !profiles/**/*.out
│
├── cmd/
│   ├── dblt-orchestrator/            owns the session: restore → prewarm → settle → permuted cells
│   ├── dblt-bench/                   ONE process per (rep, variant, axis-point). Clean pass.
│   ├── dblt-observer/                DB-side capture. SEPARATE PROCESS (§11). Never in-process.
│   ├── dblt-rttprobe/                Z0 floor + 10 Hz continuous RTT, own conn, dblt_meta
│   ├── dblt-preflight/               hard environmental gate; writes preflight.json, exits non-zero
│   ├── dblt-verify/                  correctness gate + plan-lock + fingerprints (§9)
│   ├── dblt-seed/                    deterministic COPY loader + template build + fingerprint
│   ├── dblt-calibrate/               per-suite capacity → infra/params/workload.json
│   ├── dblt-samples/                 .lat.zst ⇄ .json.gz converter for readers
│   ├── dblt-budget/                  projects wall clock + $; refuses over-budget sessions
│   ├── dblt-cloudpull/               Tier C only, AFTER the session. CloudWatch/PI/RDS OS metrics
│   ├── schemagen/                    enums.yaml → DDL, Go enums, nullability, sqlc.yaml
│   ├── suitegen/                     suites.yaml → SQL files, projections, LIMIT literals, keys.json
│   ├── goldgen/                      golden fixture generator; Postgres is the oracle (§9)
│   └── report-generator/             results/ → reports/ + charts/. No DB, no network, no time.Now
│
├── internal/
│   ├── domain/                       shared types. NO struct tags. enums_gen.go, nullability_gen.go,
│   │                                 canonical.go (sorted-key emitter), textarray.go, money.go
│   ├── model/                        gorm+db tagged models (gorm-builder, gorm-raw, sqlx-stdlib)
│   ├── pgtypex/                      RegisterAll: binary jsonb codec + shared text[] codec (§2)
│   ├── pgwire/                       DecodeTextArrayBinary — one decoder, all seven variants
│   ├── pool/                         spec.go (the one PoolConfig), stdlib.go, prefill.go, assert.go
│   ├── suites/                       registry.go, projection_gen.go, params.go
│   ├── seed/                         rng.go (PCG only), plan.go, time.go, corpus/ (go:embed), copy.go
│   ├── argen/                        pointer-free pre-generated argument streams
│   ├── runner/                       open-loop core, Sink, warmup barrier, kept_up
│   ├── errs/                         classify.go — errors.Is / errors.As only
│   ├── stats/                        THE definitions: Throughput, Percentile, BCaCI, PairedDelta
│   ├── aa/                           noise floors: within-window, within-session, cross-session
│   ├── alloc/                        single-goroutine allocation meter (§13)
│   ├── counter/                      tracer + dial counter + byte counter. ACCOUNTING REP ONLY
│   ├── capture/                      client-side runtime/metrics ring @250ms
│   ├── dbcapture/                    pg_stat_* diffs + wait sampling (runs in dblt-observer)
│   ├── isolate/                      template clone, prewarm, settle, scratch truncate, fingerprint
│   ├── guard/                        pool, pgstate, plan, clock, network, ena → taint flags
│   ├── replay/                       gorm-raw[builder-sql] statement+binding replay grammar
│   ├── assemble/                     ONE OrderWithItems assembler, shared by sqlx and the replayer
│   ├── sqlnorm/                      Postgres-aware tokeniser; Normalize/Equal/Fingerprint
│   ├── results/                      schema_version 2 types + Validate() invariants
│   ├── benchfmt/                     results → reports/benchstat-input.txt
│   ├── report/                       load, model, table, markdown, chart, readme, manifest
│   ├── chartkit/                     the copyable style package (themes, palette, validators)
│   ├── env/                          env.json assembly
│   └── instrument/                   nop calibration: pacer error, harness alloc floor
│
├── variants/                         §4. Seven measured implementations + control slots.
│   ├── pgx-raw/  sqlc-pgxpool/  sqlc-stdlib/  sqlx-stdlib/
│   ├── gorm-builder/  gorm-raw/  bun/
│   ├── pgx-reflect/                  CONTROL: completes the 2×2 for the interaction test (§5)
│   └── nop/                          CONTROL: measures the harness (§10)
│
├── migrations/  0001_extensions … 0006_views (.up/.down). golang-migrate naming is load-bearing.
├── sql/                              <suite>.sql (canon) + <suite>.golden.sql (oracle projection)
├── testdata/
│   ├── golden/                       rows/<suite>.jsonl, schema.sql, keys.json, seed-fingerprint.json,
│   │                                 queryshapes.json, stmtcounts.json, plans/<suite>.planhash,
│   │                                 seed_head.jsonl, enum_catalog.json
│   └── fixture.sql                   1/100-scale DB for make verify on a laptop
├── infra/                            §15. bootstrap/, modules/, envs/, params/, runs/<run-id>.tfvars
├── tools/render/Dockerfile           digest-pinned SVG renderer with fonts baked in
├── scripts/                          preflight, reset, gates, doc-exec, artifact checks
├── results/<run-id>/                 COMMITTED. §14
├── profiles/<run-id>/                COMMITTED. §13
├── charts/  reports/                 generated and committed
└── docs/                             METHODOLOGY, PREREGISTRATION, RISKS, FAIRNESS, ADVERSARIAL,
                                      DATATYPES, DECOMPOSITION, TIERS, POOLING, LADDER,
                                      LIMITATIONS, RESULTS-SCHEMA, CHARTS, REPRODUCE, RETENTION
```

---

## 2. Schema and datatypes

### 2.1 The governing principle, stated once

There are two kinds of cost. **Library decode cost** — pgx binary codec vs `driver.Value` boxing vs GORM reflection — *is the measurement*; never equalise it. **Harness conversion cost** — anything this repo's own code does to a scanned value inside the timed window — must be exactly zero or exactly identical on all seven variants. Every type decision below exists to force the second to zero.

### 2.2 Migrations — six files, order is load-bearing

```
migrations/0001_extensions.up.sql   .down.sql
migrations/0002_enums.up.sql        .down.sql   # GENERATED by cmd/schemagen
migrations/0003_tables.up.sql       .down.sql
migrations/0004_indexes.up.sql      .down.sql
migrations/0005_constraints.up.sql  .down.sql   # GENERATED (FK + CHECK split, §2.6)
migrations/0006_views.up.sql        .down.sql   # required by make verify
```

`cmd/dblt-seed` applies 0001–0003, runs binary `COPY`, then 0004, 0005, 0006, then `VACUUM (FREEZE, ANALYZE)`, then builds the template. `.up.sql`/`.down.sql` is the golang-migrate convention and is what makes sqlc skip the down files; CI asserts the naming. `_dataset_meta` and `inventory_seed_snapshot` are created by `cmd/dblt-seed`, not by a migration, and are `--exclude-table`'d from the golden `schema.sql`.

```sql
-- 0001_extensions.up.sql
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS pg_prewarm;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;   -- needs shared_preload_libraries; see §15
```

### 2.3 Collation is pinned, on both tiers

Tier L is Debian glibc in a container; Tier C is RDS. Their `en_US.UTF-8` are not the same collation, and `table_checksums` is order-independent by design so it would not catch the difference. Both tiers:

```sql
CREATE DATABASE dblt_template TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C';
```

Every text column that is indexed, ordered by, or uniquely constrained carries `COLLATE "C"` explicitly, so the guarantee survives a restore into a differently-configured cluster. `env.json.database.locale` records `datcollate`, `datctype`, `datlocprovider`, `daticulocale`, ICU version and every `pg_collation.collversion`; `report-generator` refuses the cross-tier chart on any mismatch, naming the field.

### 2.4 DDL

15 core tables, 12 enum reference tables, 6 views, plus two empty write-scratch tables. Cut from earlier drafts: `carts`/`cart_items` (they duplicate the `orders`/`order_items` write path exactly and add no decode behaviour). Added: `warehouses` (a real table, not a repeated `VARCHAR`), `customer_profiles` (the nullable-heavy probe), `product_details` (the 40-column wide-row probe), `ledger_numeric` (the NUMERIC quarantine).

```sql
------------------------------------------------------------------ dimensions
CREATE TABLE categories (
    id         BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    parent_id  BIGINT           NULL REFERENCES categories(id),
    slug       TEXT COLLATE "C" NOT NULL,
    name       TEXT             NOT NULL,
    depth      SMALLINT         NOT NULL,
    path       TEXT             NOT NULL,
    created_at TIMESTAMPTZ      NOT NULL);

CREATE TABLE vendors (
    id            BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    slug          TEXT COLLATE "C" NOT NULL,
    name          TEXT             NOT NULL,
    contact_email TEXT             NOT NULL,
    contact_phone TEXT             NULL,          -- nullable probe, 30% null
    rating_centi  SMALLINT         NOT NULL,      -- 0..500 == 0.00..5.00
    currency_id   SMALLINT         NOT NULL REFERENCES enum_currency(id),
    onboarded_at  TIMESTAMPTZ      NOT NULL);

CREATE TABLE warehouses (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    code TEXT COLLATE "C" NOT NULL, name TEXT NOT NULL,
    country TEXT NOT NULL, region TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL);

CREATE TABLE customers (
    id                   BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    email                TEXT COLLATE "C" NOT NULL,
    first_name           TEXT        NOT NULL,
    last_name            TEXT        NOT NULL,
    phone                TEXT        NULL,        -- 22% null
    tier                 SMALLINT    NOT NULL REFERENCES enum_customer_tier(id),
    lifetime_value_minor BIGINT      NOT NULL DEFAULT 0,
    currency_id          SMALLINT    NOT NULL REFERENCES enum_currency(id),
    marketing_opt_in     BOOLEAN     NOT NULL,
    created_at           TIMESTAMPTZ NOT NULL,
    updated_at           TIMESTAMPTZ NOT NULL,
    last_login_at        TIMESTAMPTZ NULL,        -- 31% null
    deleted_at           TIMESTAMPTZ NULL);       -- soft delete, 2% non-null

-- customer_profiles: the R4 probe. 16 columns, 12 nullable, exactly 50% NULL by seed construction.
CREATE TABLE customer_profiles (
    customer_id   BIGINT      PRIMARY KEY REFERENCES customers(id),
    locale        TEXT        NOT NULL,
    timezone      TEXT        NOT NULL,
    marketing_opt_in BOOLEAN  NOT NULL,
    nickname TEXT NULL, company TEXT NULL, job_title TEXT NULL, street2 TEXT NULL,
    region TEXT NULL, postcode TEXT NULL, referral_code TEXT NULL, notes TEXT NULL,
    external_ref TEXT NULL, tax_id TEXT NULL,
    last_seen_at TIMESTAMPTZ NULL, verified_at TIMESTAMPTZ NULL);

CREATE TABLE addresses (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    customer_id BIGINT NOT NULL, address_type SMALLINT NOT NULL REFERENCES enum_address_type(id),
    line1 TEXT NOT NULL, line2 TEXT NULL, city TEXT NOT NULL, region TEXT NOT NULL,
    postal_code TEXT NOT NULL, country TEXT NOT NULL, is_default BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL);

------------------------------------------------------------------ catalogue
CREATE TABLE products (
    id               BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    vendor_id        BIGINT           NOT NULL,
    category_id      BIGINT           NOT NULL,
    sku              TEXT COLLATE "C" NOT NULL,
    name             TEXT COLLATE "C" NOT NULL,
    description      TEXT             NOT NULL,   -- ~200 B, deliberately sub-TOAST
    status           SMALLINT         NOT NULL REFERENCES enum_product_status(id),
    currency_id      SMALLINT         NOT NULL REFERENCES enum_currency(id),
    list_price_minor BIGINT           NOT NULL,
    cost_minor       BIGINT           NOT NULL,
    weight_grams     INTEGER          NOT NULL,
    length_mm INTEGER NOT NULL, width_mm INTEGER NOT NULL, height_mm INTEGER NOT NULL,
    tags             TEXT[]           NOT NULL DEFAULT '{}',  -- 3..6 elems, the array probe (R5)
    attributes       JSONB            NOT NULL,               -- ~230 B, the small-JSONB probe (R5)
    created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
    deleted_at TIMESTAMPTZ NULL,
    CONSTRAINT ck_products_sku_len CHECK (char_length(sku) <= 32));

-- product_details: the R3 probe. Exactly 40 scanned columns, mixed families.
CREATE TABLE product_details (
    product_id BIGINT PRIMARY KEY REFERENCES products(id),
    spec01 TEXT NOT NULL, ... spec08 TEXT NOT NULL,
    spec09 TEXT NULL,     ... spec12 TEXT NULL,
    n01 BIGINT NOT NULL,  ... n10 BIGINT NOT NULL,
    i01 INTEGER NOT NULL, ... i06 INTEGER NOT NULL,
    b01 BOOLEAN NOT NULL, b02 BOOLEAN NOT NULL,
    t01 TIMESTAMPTZ NOT NULL, t02 TIMESTAMPTZ NOT NULL, t03 TIMESTAMPTZ NULL,
    e01 SMALLINT NOT NULL REFERENCES enum_product_status(id),
    created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL);

CREATE TABLE product_variants (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    product_id BIGINT NOT NULL, sku TEXT COLLATE "C" NOT NULL, option_label TEXT NOT NULL,
    price_delta_minor BIGINT NOT NULL DEFAULT 0, weight_grams INTEGER NOT NULL,
    barcode TEXT NULL, position SMALLINT NOT NULL, created_at TIMESTAMPTZ NOT NULL);

------------------------------------------------------------------ inventory / commerce
CREATE TABLE inventory (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    variant_id BIGINT NOT NULL, warehouse_id BIGINT NOT NULL,
    on_hand INTEGER NOT NULL, reserved INTEGER NOT NULL, reorder_point INTEGER NOT NULL,
    quantity_seed INTEGER NOT NULL,                 -- immutable shadow; T1 restore reads this
    updated_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT ck_inventory_nonneg CHECK (on_hand >= 0 AND reserved >= 0));

CREATE TABLE inventory_movements (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    variant_id BIGINT NOT NULL, warehouse_id BIGINT NOT NULL,
    movement_type SMALLINT NOT NULL REFERENCES enum_inventory_movement_type(id),
    delta INTEGER NOT NULL, order_id BIGINT NULL, occurred_at TIMESTAMPTZ NOT NULL);

CREATE TABLE coupons (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    code TEXT COLLATE "C" NOT NULL,
    discount_type SMALLINT NOT NULL REFERENCES enum_discount_type(id),
    amount_minor BIGINT NULL, percent_bp INTEGER NULL,
    currency_id SMALLINT NOT NULL REFERENCES enum_currency(id),
    max_redemptions INTEGER NOT NULL, redemptions INTEGER NOT NULL,
    valid_from TIMESTAMPTZ NOT NULL, valid_until TIMESTAMPTZ NULL,
    CONSTRAINT ck_coupons_discount_shape CHECK (
      CASE discount_type
        WHEN 1 THEN percent_bp  IS NOT NULL AND amount_minor IS NULL      -- percentage
        WHEN 2 THEN amount_minor IS NOT NULL AND percent_bp  IS NULL      -- fixed_amount
        WHEN 3 THEN amount_minor IS NULL     AND percent_bp  IS NULL      -- free_shipping
        ELSE FALSE END),                                                   -- 0 = unspecified illegal
    CONSTRAINT ck_coupons_percent_range CHECK (percent_bp IS NULL OR percent_bp BETWEEN 1 AND 10000));

-- orders / order_items / payments / shipments / reviews: same pattern.
-- Money is BIGINT *_minor. Enums are SMALLINT. Timestamps are TIMESTAMPTZ.
-- Column order groups SMALLINTs adjacently followed by a 4-byte-aligned column (§2.9).

-- ledger_numeric: the NUMERIC quarantine (N1/N2). No other NUMERIC exists in the schema.
CREATE TABLE ledger_numeric (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    order_id BIGINT NOT NULL, amount NUMERIC(18,4) NOT NULL,
    fx_rate NUMERIC(12,8) NOT NULL, posted_at TIMESTAMPTZ NOT NULL);

------------------------------------------------------------------ write scratch (empty in template)
CREATE UNLOGGED TABLE bench_orders (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    customer_id BIGINT NOT NULL REFERENCES customers(id),
    status SMALLINT NOT NULL, currency_id SMALLINT NOT NULL,
    total_minor BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL);                -- no DB default; supplied by the arg stream
CREATE UNLOGGED TABLE bench_order_items (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    order_id BIGINT NOT NULL REFERENCES bench_orders(id),
    product_id BIGINT NOT NULL REFERENCES products(id),
    quantity INTEGER NOT NULL, unit_price_minor BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL);
ALTER TABLE bench_orders      SET (autovacuum_enabled = false, fillfactor = 100);
ALTER TABLE bench_order_items SET (autovacuum_enabled = false, fillfactor = 100);
```

**Routing all writes into empty scratch tables is the single decision that dissolves four separate problems at once**: read suites never observe a mutated table, `pg_statistic` is trivially stable so plans cannot drift from row growth, the bloat tax that would otherwise penalise late-ordered variants does not exist, and restoration is `TRUNCATE ... RESTART IDENTITY` rather than a scoped delete against a 3 M-row table. The scratch tables carry real FKs to `customers` and `products` so the write path keeps its referential-integrity cost. They are `UNLOGGED`, which is an adversarial choice and is stated in §20 and in the post's first third: with logged tables and `synchronous_commit=on`, every write op is dominated by one WAL fsync — identical for all seven — and every write-suite subtraction is forced below the A/A floor by construction.

### 2.5 Datatype rationale

| # | Decision | Chosen | Rejected | Why |
|---|---|---|---|---|
| 1 | Surrogate keys | `BIGINT GENERATED BY DEFAULT AS IDENTITY`, uniformly | `SERIAL`; mixed `INT`/`BIGINT` | `BY DEFAULT` because `COPY` cannot supply explicit ids to an `ALWAYS` identity and has no `OVERRIDING SYSTEM VALUE`; deterministic arithmetic ids are worth more than write-protection. Uniform width because mixed widths give pgx a different scan plan per OID and box differently in `database/sql` — a confound sprayed across the schema for no benefit. |
| 2 | **Money** | `BIGINT` minor units, `_minor` suffix, `currency_id` on every money-bearing row | `NUMERIC(12,2)`; `int64` + per-row scale | The single most important decision. `NUMERIC` forces pgx to `pgtype.Numeric` (a heap-allocating `big.Int`+exponent) and `database/sql` to `[]byte` parsing or `shopspring/decimal`. There is **no** representation that costs the same on both sides, so any harness reconciling them taxes one side only — which is exactly the defect that inverted the reference result. `BIGINT` is 8 big-endian bytes on every variant into a plain `int64` on every variant. Conversion cost is zero everywhere by construction. Per-row scale is rejected because it puts `pow10(scale)` back inside the timed op; scale lives in `enum_currency.exponent`. |
| 3 | Money, Go type | scan target is plain `int64`; `domain.Minor` is a defined type entered via a free cast, used only in domain structs | `Minor` as scan target | A named `int64` is not `*int64` to pgx's type switch, so it falls to the `Int64Scanner`/reflect path — a plan lookup pgx variants would pay and stdlib variants would not. |
| 4 | **Currency inheritance** | `order_items` inherit `orders.currency_id`; `product_variants` inherit `products.currency_id` | inferring at encode time | The canonical encoder emits `{"minor":N,"currency":"USD"}` and cannot produce that from a row with no currency. Every suite returning `order_items` selects `o.currency_id` in the same projection; the encoder takes it explicitly: `func (e *Encoder) MoneyIn(minor int64, cur Currency)`. No join is added — Q8/Q9 already join `orders`. |
| 5 | Enums | `SMALLINT` + reference table + generated Go `int16` type | native `CREATE TYPE … AS ENUM`; `TEXT` | A native enum has a per-database dynamic OID that pgx must resolve per connection, sqlc emits `string`, GORM treats it as a string — every variant would ship variable-length text in the hottest columns in the schema. `int2` also packs two-per-slot. |
| 6 | `TEXT` vs `VARCHAR(n)` | `TEXT` everywhere; bounds as named `CHECK` | `VARCHAR(n)` | Same storage in Postgres; the only real difference is the OID (25 vs 1043), which is a free variable to remove. |
| 7 | Timestamps | `TIMESTAMPTZ` on all 26 timestamp columns | `TIMESTAMP` | `TimestamptzCodec.PreferredFormat()` is binary — 8 bytes of µs-since-2000 on every variant; and `timestamp` has no defined instant, which makes the `t.*::text` checksum meaningless while making the data ambiguous. *(The earlier rationale — that `database/sql` paths apply the session TimeZone — is wrong under this architecture: all seven sit on pgx at the wire level, so both would decode identically.)* The real hazard is that pgx builds the value with `time.Unix(...)`, i.e. in `Local`; the runner sets `TZ=UTC` and records it, and `digest.Timestamptz` folds `t.UnixMicro()`, never a formatted string. |
| 8 | Quantities / dimensions / rates | `INTEGER` in base units (`weight_grams`, `length_mm`), `SMALLINT` for ratings, basis points for percentages | `SMALLINT` for sums; `NUMERIC(10,3)`; `REAL` | `SMALLINT` overflows at 32,767 in `SUM()`. Floats are not exactly reproducible across text/binary format switches, which breaks a byte-identical fixture. |
| 9 | `TEXT[]` | one column, `products.tags`, 3–6 short elements | arrays on more tables | One column isolates array decode; more just multiplies it into unrelated suites. |
| 10 | `JSONB` | two columns at two sizes: `products.attributes` (~230 B object) and `shipments.tracking_events` (~240 B array-of-objects) | `JSON`; a single size | Two sizes so the report can distinguish a fixed per-value cost (a plan-lookup story) from a scaling cost (a copy story). |
| 11 | JSONB scan target | `[]byte` on all seven; digest hashes the raw bytes | unmarshalling inside the timed op | `encoding/json` is identical on all seven and 5–20× larger than the driver difference, drowning the signal. |
| 12 | TOAST | every varlena kept **under 2 KB** | realistic multi-KB text | A TOASTed value costs a second heap access plus decompression on the *server* — real, large, and completely orthogonal to the Go driver. Stated as adversarial-in-our-favour. |
| 13 | `BOOLEAN` | two columns | `SMALLINT` flags | Exercises the one-byte codec path nothing else touches. |
| 14 | UUID PKs | not used | UUIDv7 | A different and genuinely interesting benchmark (16 B vs 8 B keys inflate every index ~1.8×, and pgx gives `[16]byte` while most `database/sql` users pull in `google/uuid` with a hex-parsing `sql.Scanner`). Declared out of scope in `docs/LIMITATIONS.md` so nobody thinks it was overlooked. |

### 2.6 Nullability policy — generated, not hand-counted

**22 nullable columns in the core schema, plus the 12 deliberate nulls in `customer_profiles`.** The count is not maintained by hand: `cmd/schemagen` emits `internal/domain/nullability_gen.go` from the same source that produces the DDL, and `TestNullabilityMatchesPolicy` diffs `information_schema.columns` against it in both directions — an undeclared nullable column fails, and a declared column that is `NOT NULL` in the database fails.

**The Go representation, fixed across all seven variants:**

| Path | text | int8 | timestamptz |
|---|---|---|---|
| `pgx-raw`, `sqlc-pgxpool`, `pgx-reflect` | `pgtype.Text` | `pgtype.Int8` | `pgtype.Timestamptz` |
| `sqlc-stdlib`, `sqlx-stdlib`, `gorm-builder`, `gorm-raw`, `bun` | `sql.NullString` | `sql.NullInt64` | `sql.NullTime` |

Three rules make this fair, and **this resolves the schema-vs-variants contradiction authoritatively**: (a) `*T` is banned everywhere — GORM idiomatically uses `*string`, and every non-NULL row would then cost a heap allocation, making GORM lose on allocations for a reason the *repo* chose; (b) each variant uses its library's native carrier, because forcing `sql.NullString` onto pgx pushes it to the `sql.Scanner` fallback plan, i.e. hands pgx a harness-imposed handicap, and the difference between the carriers **is** the measurement; (c) conversion to the shared `*T` domain representation is verify-path only. sqlc emits exactly these carriers via `emit_pointers_for_null_types: false` in both gen blocks, so no generated code is hand-edited.

### 2.7 Wire format is a constant — `internal/pgtypex.RegisterAll`

| Setting | Value | Why |
|---|---|---|
| `DefaultQueryExecMode` | `QueryExecModeCacheStatement` (headline; an axis elsewhere) | Any other mode changes the protocol; simple protocol makes every column text. GORM's `PreferSimpleProtocol` explicitly false. |
| `StatementCacheCapacity` | 512, identical | Cache size changes prepare/describe traffic. |
| `TZ` (process env) | `UTC` | pgx builds `timestamptz` in `Local`. |
| DSN runtime params | `timezone=UTC`, `DateStyle=ISO, MDY`, `IntervalStyle=iso_8601`, `extra_float_digits=3`, `standard_conforming_strings=on`, `client_encoding=UTF8`, URL-escaped | Unpinned, you measure the driver's default startup params, not the driver. `DateStyle` contains a comma and a space and must survive URL escaping or libpq drops it silently. |

**JSONB travels binary because we override pgx.** Verified: `pgtype/jsonb.go` returns `TextFormatCode` from `PreferredFormat()`, and result format codes come from `Map.FormatCodeForOID`. Out of the box, jsonb travels as *text* on all seven, the server pays a jsonb→text reserialisation per row, and there is no version byte anywhere — so a chart labelled "JSONB binary decode" on the stock configuration would be mislabelled, and B16's reason for choosing JSONB over JSON would apply to JSONB too. We register a binary-preferring codec on every connection and say so in METHODOLOGY; the override is itself a publishable finding. The residual asymmetry is **reported, not equalised**: native scans `*[]byte` with one copy, `database/sql` gets `DecodeDatabaseSQLValue`'s copy plus `convertAssignRows`'s `cloneBytes` — two copies. That second copy is a real `database/sql` cost and the JSONB suites carry a `copies_per_value` column so nobody reads the delta as decode speed.

**`TEXT[]` uses one decoder on all seven.** Running a repo-owned decoder on five variants and `pgtype.ArrayCodec` on two is repo code inside the timed window that differs by variant — and it would likely *favour* the five, since a purpose-built decoder beats `ArrayCodec`, which re-enters `Map.PlanScan` per array. So: a custom `text[]` codec whose `PlanScan` short-circuits to `pgwire.DecodeTextArrayBinary` for `*domain.TextArray`, registered on every connection, with **every** variant scanning `domain.TextArray`. The custom `PlanScan` never touches the Map's cache, so it is goroutine-safe. What remains as the measurement is the `driver.Value` box plus one `make+copy` in `DecodeDatabaseSQLValue` — a genuine library cost. `BenchmarkDecodeTextArray` publishes the shared decoder's standalone cost so a reader can subtract it.

```go
// internal/pgtypex/register.go — called from pgxpool AfterConnect AND the stdlib connector's
// AfterConnect. Both wire paths configured identically. CI greps that both call sites exist.
func RegisterAll(conn *pgx.Conn) error {
	m := conn.TypeMap()
	m.RegisterType(&pgtype.Type{Name: "jsonb", OID: pgtype.JSONBOID,
		Codec: binaryJSONB{&pgtype.JSONBCodec{Marshal: json.Marshal, Unmarshal: json.Unmarshal}}})
	registerTextArray(m)
	return nil
}
type binaryJSONB struct{ *pgtype.JSONBCodec }
func (binaryJSONB) PreferredFormat() int16 { return pgtype.BinaryFormatCode }
```

`TestWireFormatAssumptions` asserts, per variant, the **format code** — not just the Go type — for `products.tags` (binary), `products.attributes` (binary, post-override), `orders.total_minor` (binary), `orders.status` (binary), `products.name` (text). A pgx upgrade that flips a `PreferredFormat` is a red gate, not a quiet change of subject.

### 2.8 Enums

Twelve enums, all `SMALLINT`, all reserving `0 = unspecified` (Go's zero value must not be a legal fact value). Single source of truth is `internal/domain/enums.yaml`; `cmd/schemagen` emits `enums_gen.go`, `enums_registry_gen.go`, `0002_enums.up/down.sql`, the generated `CHECK` section of `0005`, `sqlc.yaml`, and `testdata/golden/enum_catalog.json` from it. `stringer` is rejected — it emits `String()` only, leaving `Scan`/`Value`/`ScanInt64`/`Int64Value`/`MarshalJSON`/`Valid` × 12 hand-written, which is exactly where drift lives.

Generated per enum: explicit constant literals (never `iota` — inserting a member in the middle would silently renumber every member after it and reinterpret every row already stored), `Valid()`, `String()`, `MarshalJSON`/`UnmarshalJSON` emitting the stable **code** not the integer, `Scan`/`Value` for the `database/sql` path, and `ScanInt64`/`Int64Value` for the pgx path. The receiver split matters: scanners on `*T`, valuers on `T`, so a non-pointer field still satisfies `driver.Valuer` for GORM and bun. `Scan`'s type switch rejects `[]byte`/`string` with an explicit *"text format received; DefaultQueryExecMode is not pinned to a binary mode"* error, turning a latent misconfiguration into a loud one. Compile-time assertions include `sql.Scanner` (with `database/sql` imported) and `pgtype.Int64Scanner`.

**Integrity: FK where it is free, generated CHECK where it is not.** An enum FK executes `RI_FKey_check_ins` → `SELECT 1 FROM enum_x WHERE id=$1 FOR KEY SHARE`. With concurrent workers inserting orders whose status is `delivered` 62% of the time, every transaction takes KEY SHARE on the *same* parent tuple, forcing multixact creation and SLRU traffic — a cost that scales with achieved concurrency, which differs by variant. So: FK on every low-churn table; on `bench_orders`, `bench_order_items` and `payments`, a generated `CHECK (col BETWEEN 1 AND n)` from the same YAML. `v_enum_catalog` and the views are unaffected (a view's join needs no FK). `TestEnumColumnsAreConstrained` accepts an FK **or** a generated CHECK whose bound equals `len(<Enum>Values)-1`, and fails if a column has neither. `pg_stat_slru` `MultiXactMember` deltas are recorded so the decision is evidenced rather than argued.

Four drift tests: `TestEnumsMatchDatabase` (Go constants vs `v_enum_catalog`, both directions), `TestEnumCatalogMatchesGolden` (stale `go generate`), `TestEnumColumnsAreConstrained`, `TestEnumRoundTrip` (pure Go, `Value()→Scan()`, `Int64Value()→ScanInt64()`, `MarshalJSON→UnmarshalJSON` all identity for every member).

### 2.9 Row width, indexes and volumes

Column order groups the `SMALLINT`s adjacently followed by a 4-byte-aligned column. The earlier claim that `reviews.rating` and `moderation_status` "pack into one slot" was false for the DDL as written — they were separated by two varlenas and an `INTEGER`. `TestRowWidthMatchesPlan` compares median `pg_column_size(t.*)` against the per-row estimates below and fails at >10% drift, turning the size table from an assertion into a gate.

**Indexes.** Every index has a named suite that needs it. `ix_inventory_low_stock ... WHERE on_hand < 25` is **dropped**: a partial index with a literal predicate cannot serve a bound parameter under a generic plan, and `QueryExecModeCacheStatement` goes generic after five executions — so it would either inline the literal (violating §14.20) or silently sequential-scan. Replaced by `CREATE INDEX ix_inventory_wh_onhand ON inventory (warehouse_id, on_hand)` with the threshold bound as `$2`, computed by `cmd/goldgen` as the 2.5th percentile of the seeded `on_hand`.

Every ordered suite carries an `id` tiebreaker and the supporting index carries it too, because ties are certain and a tie straddling the `LIMIT` boundary returns a different row set depending on physical order — which differs between a restored template and a rebuilt index, making `rows/<suite>.jsonl` flap for reasons unrelated to any variant:

```sql
CREATE INDEX ix_orders_customer_placed ON orders (customer_id, placed_at DESC, id DESC);
CREATE INDEX ix_reviews_product        ON reviews (product_id, created_at DESC, id DESC);
CREATE INDEX ix_variants_product       ON product_variants (product_id, position, id);
CREATE INDEX ix_moves_variant_time     ON inventory_movements (variant_id, occurred_at DESC, id DESC);
```

`make verify` fails any suite whose `ORDER BY` list is not provably unique.

**Indexes deliberately NOT created** — this list is as important as the one above. GIN on `products.attributes` or `products.tags`: an index there lets Postgres filter server-side, so the value is rarely fetched and never decoded in Go — it would delete the measurement. An `INCLUDE`-covering index on `orders`: an index-only scan removes the heap fetch, all seven get faster equally, and the scan-layer signal shrinks toward the noise floor. BRIN on `inventory_movements(occurred_at)`: the right production choice, and it would make the wide-scan suite cheap and pointless. Any index on an enum column alone: cardinality ≤ 8, the planner would never use it.

**Volumes — sized so the working set is resident, deliberately.**

| Table | Rows | Avg row | Heap |
|---|---:|---:|---:|
| enum_* (12), warehouses, categories | 424 | — | <1 MB |
| vendors | 5,000 | 260 B | 2 MB |
| coupons | 20,000 | 130 B | 3 MB |
| customers | 200,000 | 190 B | 38 MB |
| customer_profiles | 200,000 | 260 B | 52 MB |
| addresses | 300,000 | 200 B | 60 MB |
| products | 300,000 | 620 B | 186 MB |
| product_details | 200,000 | 700 B | 140 MB |
| product_variants | 900,000 | 150 B | 135 MB |
| inventory | 600,000 | 76 B | 46 MB |
| inventory_movements | 1,200,000 | 84 B | 101 MB |
| orders | 800,000 | 168 B | 134 MB |
| order_items | 2,000,000 | 100 B | 200 MB |
| payments | 840,000 | 116 B | 97 MB |
| shipments | 300,000 | 380 B | 114 MB |
| reviews | 300,000 | 470 B | 141 MB |
| ledger_numeric | 200,000 | 80 B | 16 MB |
| **heap** | **≈ 8.2 M rows** | | **≈ 1.47 GB** |
| PK B-trees (17) | 8.2 M entries | 22 B | 0.18 GB |
| declared B-trees (24, per-index width) | ~14 M entries | 22–38 B | 0.42 GB |
| GIN trgm on `products.name` | 300 k docs | | 0.06 GB |
| TOAST | — | | ≈ 0 |
| **Total** | | | **≈ 2.13 GB** |

`shared_buffers = 4 GB` on both tiers, so the entire working set including indexes is resident with headroom for the scratch tables.

**[PATCH OVERRIDDEN — schema §E.]** The schema patch sized the dataset at 33.4 GB and required a ≥48 GiB Tier L host so the data would *not* fit `shared_buffers`. That is realistic and it is wrong for this repo: the question is driver and mapping CPU, storage I/O variance would swamp it by an order of magnitude, and a 33 GB dataset makes per-rep template restore impossible, forces snapshot/hydration machinery, and blows the budget before a sample is taken. We size for residency and pay for it in framing (§20 R-4): the residency gate below makes "this is a memory benchmark" a measured property we state first, and Tier C's networked storage plus its RTT is the realistic counterweight.

**The residency gate.** `guard.PgState` diffs, per window:

```sql
SELECT sum(reads) FROM pg_stat_io
WHERE backend_type='client backend' AND object='relation' AND context='normal';
```

Taint `cache_miss` when `reads_delta / completed > 0.01`. A cold cache reading from storage is a different experiment and must fail loudly rather than average in.

**The correlation contract.** The hot-set claim and the wide-scan suite's purpose are both false unless time is monotone in id, because `COPY` writes in id order:

```go
// internal/seed/time.go — jitter < tick, so ordering by placed_at is ordering by id.
// pg_stats.correlation for orders.placed_at, inventory_movements.occurred_at,
// customers.created_at and reviews.created_at must be > 0.99; make verify asserts it
// against the committed pg_stats.json.
func placedAt(id, maxID int64, s *Stream) time.Time {
	const tick = 2 * time.Millisecond
	return SeedEpoch.Add(-time.Duration(maxID-id)*tick + time.Duration(s.Uint64N(uint64(tick))))
}
```

---

## 3. Seeding and the golden fixture

### 3.1 The determinism contract

**The same `-seed` and `-scale` produce byte-identical table contents on any machine, any Go toolchain, forever.** Six mechanisms:

1. **No `gofakeit`.** `internal/seed/corpus/` is a set of fixed word/name/city lists shipped via `//go:embed`, versioned with the repo, immune to dependency updates. `TestCorpusChecksum` pins the SHA-256 of every corpus file.
2. **No `time.Now()`.** `const SeedEpoch = "2026-01-01T00:00:00Z"`, parsed once; every timestamp derives from it. An AST test bans `time.Now` in the package.
3. **No unique-value retry loops.** `email = fmt.Sprintf("c%08d@example.test", i)`, `sku = fmt.Sprintf("SKU-%08d", i)`. A retry loop draws a variable number of RNG values and desynchronises every subsequent draw.
4. **PCG primitives only.** `math/rand/v2` makes no stability promise about `Rand`'s derived methods — `Int64N`'s reduction is not frozen and `Zipf`'s rejection loop consumes a variable number of `Float64()` draws. A toolchain retune would produce a different dataset from identical inputs, undetectably, because both tiers' checksums would be recomputed together. So `internal/seed/rng.go` draws only from `rand.PCG.Uint64()` and implements the bounded reduction (Lemire), the Zipf sampler and every weighted picker in-repo. `TestRNGSequence` pins the first 1,024 outputs of each. The Go toolchain version is an input to `dataset_id`, so a toolchain change invalidates the id rather than silently reusing it.
5. **One stream per (table, shard), never per goroutine.** `NewStream(seed, table, shard)`; shard boundaries are fixed by row-id range, not worker assignment, so `GOMAXPROCS` and scheduling cannot affect output. No map iteration in any generation path.
6. **Referential integrity is arithmetic, and so is referential coherence.** Row `i` of table `T` gets `id = i+1`; nothing is read back from the database during seeding. But valid FKs are not the same as coherent data — an order shipping to a stranger's address is a ten-second credibility loss for a repo whose pitch is rigour, and it makes two suites join through noise. Fixed-block allocation makes coherence free:

```
ADDR_PER_CUSTOMER    = 2      orders.{billing,shipping}_address_id drawn from customer's own block
VARIANTS_PER_PRODUCT = 3      product_id = (variant_id-1)/3 + 1   -- DERIVED, never drawn
ITEMS_PER_ORDER      = 3 (fixed, so R6 is exactly 3 items for every order)
```

`TestSeedCoherence` runs the predicates as SQL and requires zero rows:

```sql
SELECT count(*) FROM order_items oi JOIN product_variants v ON v.id = oi.variant_id
 WHERE v.product_id <> oi.product_id;                                  -- must be 0
SELECT count(*) FROM orders o JOIN addresses a ON a.id = o.shipping_address_id
 WHERE a.customer_id <> o.customer_id;                                 -- must be 0
```

Enum and nullability distributions come from committed weight tables in `plan.go`, so "2% of products soft-deleted" and "exactly 50% NULL in `customer_profiles`" are declared constants, not emergent properties.

### 3.2 Loading

Binary `COPY` via `pgx.CopyFrom`, streamed not materialised — a `[][]any` for a 3 M-row table is tens of gigabytes of Go heap; `RowSource.Values()` generates row *n* on demand into a reused backing array. `id` is written explicitly (hence `BY DEFAULT`), then `setval(pg_get_serial_sequence(t,'id'), max(id))` per table. Eight workers pull `(table, shard)` units ordered by FK dependency depth; because non-enum FKs are added afterwards (`NOT VALID`, then validated in parallel), only tables need ordering, never shards. Seeding-connection-only settings, restored and recorded: `synchronous_commit=off`, `maintenance_work_mem=2GB`, `max_parallel_maintenance_workers=4`.

Measured budget at this scale: COPY ~90 s, `CREATE INDEX` ~60 s, `VALIDATE CONSTRAINT` ~20 s, `VACUUM (FREEZE, ANALYZE)` ~30 s → **~3.5 min**, once per dataset version. Written to `results/<run-id>/seed_timings.json`.

`SCALE=1` is the table in §2.9. `SCALE=0.02` is the CI/laptop default. `make bench` stamps `"scale": 0.02, "publishable": false` and the report generator renders such runs as smoke tests. Row counts are read from `internal/seed/plan.go` and echoed into `env.json`; nothing anywhere hardcodes a count.

### 3.3 The fingerprint — how "both tiers ran the same data" becomes a verified statement

`md5(string_agg(t.*::text, '|' ORDER BY t.id))` **does not execute** at this scale: it materialises one varlena holding every row's text and exceeds Postgres's 1 GB single-value limit. Two-level fold instead, with the session GUCs pinned because `t.*::text` renders through `TimeZone`, `DateStyle`, `IntervalStyle` and `extra_float_digits`:

```sql
SET LOCAL TimeZone='UTC'; SET LOCAL DateStyle='ISO, MDY';
SET LOCAL IntervalStyle='postgres'; SET LOCAL extra_float_digits=3; SET LOCAL bytea_output='hex';

SELECT count(*) AS bucket_count, md5(string_agg(h,'' ORDER BY g)) AS fingerprint
FROM (SELECT t.id % 1024 AS g, md5(string_agg(md5(t.*::text),'' ORDER BY t.id)) AS h
      FROM public.customers t GROUP BY t.id % 1024) s;
```

Per table into `results/<run-id>/seed-fingerprint.json`, asserted against `testdata/golden/seed-fingerprint.json` at seed time on **both** tiers. `report-generator` refuses to emit any cross-tier chart if the two tiers' fingerprints differ. This one file is what converts the repo's central cross-tier claim from an assumption into a verified statement.

`dataset_id = sha256(seed ‖ scale ‖ sha256(migrations/*) ‖ sha256(internal/seed/**) ‖ sha256(corpus/*) ‖ go_toolchain)[:12]`, stamped into `env.json` and into a one-row `_dataset_meta` table inside the database so a restored template self-identifies.

### 3.4 The golden fixture

`cmd/goldgen` runs against a freshly-seeded database and writes `testdata/golden/`:

```
schema.sql            pg_dump --schema-only --no-owner --no-privileges --exclude-table=_dataset_meta
enum_catalog.json     from v_enum_catalog
keys.json             frozen parameter sets: hot_customer_ids, hot_product_ids, hot_variant_ids,
                      hot_order_ids, hot_skus, hot_emails, hot_search_terms (>=3 chars, fixed
                      length distribution), low_stock_threshold (2.5th pct of seeded on_hand),
                      page_sizes, inventory_hot (bounded 20k-row T1 working set)
seed_head.jsonl       first 1,000 generated rows per table, pre-database (catches a corpus edit
                      or an RNG change on the day it happens, in CI, with no database)
rows/<suite>.jsonl    canonical result rows for the first 200 parameter values of every suite
seed-fingerprint.json per-table two-level fold
queryshapes.json      normalised query-shape hash -> {suite, variant set, calls/op}
stmtcounts.json       exact statements/op per (variant, suite)  -- see §8
plans/<suite>.planhash canonical EXPLAIN node tree hash
```

**`keys.json` is what stops the hardcoded-magic-size defect.** No suite contains a literal id, threshold, or `LIMIT` matched to the seed. `LIMIT` stays a SQL literal — a bound `LIMIT $n` changes the planner's row estimate and can flip the plan, which would be a worse confound — but the literals are *generated*: `internal/seed/suites.yaml` declares them, `cmd/suitegen` writes both the `LIMIT` in each `.sql` file and the matching entry in `keys.json`, and `make verify` re-parses the generated SQL and fails on any disagreement. The requirement is "derive from the data, or fail loudly on mismatch" — this is the second.

**Key spaces are ranges, not lists.** Loading 1.7 M ids once per process, ~90 processes per session, drags megabytes over the RDS hop before any measurement. The ids are dense sequences:

```go
type KeySpace struct{ Min, Max, Count int64 }
func (k KeySpace) At(s *Stream) int64 { return k.Min + int64(s.Uint64N(uint64(k.Count))) }

// LoadKeys derives the space in one round trip per table and asserts density
// (max-min+1 == count AND count == manifest[table]); a shrunken or gappy seed is
// log.Fatal, never a clamp. Five round trips at startup, not 1.7M rows.
const keyProbe = `SELECT min(id)::bigint, max(id)::bigint, count(*)::bigint FROM %s`
```

---

## 4. Variants: the shared interface and the seven implementations

### 4.1 The critical wire invariant

**All seven variants speak Postgres through `github.com/jackc/pgx/v5`** — `pgx-raw` and `sqlc-pgxpool` natively via `pgxpool`, the other five through `pgx/v5/stdlib`. `lib/pq` is banned, `bun/driver/pgdriver` is banned, `go-pg` is banned, and `docs/FAIRNESS.md` says so in one sentence with the reason, because the first comment otherwise is "you didn't test lib/pq". Consequence: no subtraction in this repo ever conflates a wire-protocol implementation with a library, one instrumentation point sees all seven identically, `*pgconn.PgError` handling is uniform, and the whole codec configuration in §2.7 applies once. `verify:driver` asserts `sql.Drivers()` contains only `pgx` and that each `database/sql` variant's driver is `*stdlib.Driver` by reflection.

### 4.2 The lattice

| Variant | Pool | Query text | Row→struct | Associations |
|---|---|---|---|---|
| `pgx-raw` | pgxpool | canon SQL | hand `Scan` | none |
| `sqlc-pgxpool` | pgxpool | sqlc | sqlc | none |
| `sqlc-stdlib` | database/sql | sqlc (**same** `queries/*.sql`) | sqlc | none |
| `sqlx-stdlib` | database/sql | canon SQL | sqlx `reflectx` | manual join + group |
| `gorm-raw` | database/sql | canon SQL | GORM `ScanRows` | none |
| `gorm-builder` | database/sql | GORM builder | GORM | `Preload` |
| `bun` | database/sql | bun builder | bun | `Relation` |

**Control slots, scheduled identically to real variants:**

| Slot | Purpose |
|---|---|
| `aa-pgx` / `aa-pgx-prime` | A/A pair on the cheapest variant. Two separate slots with independently constructed pools — never two labels over one pool, which understates the floor by eliminating pool-construction variance. |
| `aa-gorm` / `aa-gorm-prime` | A/A pair on the highest-variance variant. `gorm-builder`'s run-to-run scatter is not `pgx-raw`'s, and gating a GORM finding on a pgx floor makes sub-floor differences look like findings. |
| `nop` | A `Store` returning a canned value without touching the network. Measures the instrument: pacer error, harness allocation floor, `Sink` fill cost. |
| `pgx-reflect` | Completes the 2×2 factorial for the interaction test (§5). Thirty lines: `sqlc-pgxpool`'s SQL scanned with `pgx.CollectRows(rows, pgx.RowToStructByNameLax[T])`. |

**Configuration labels** (same binary, different config, published under their own names): `gorm-raw[builder-sql]`, `gorm-builder-joins`, `gorm-raw@noprep`, `<variant>@oversub`.

### 4.3 The interface

```go
// internal/runner/sink.go — the typed destination every variant must fill.
// It exists so no variant can skip materialising a result the way a discarded
// return value would allow.
type Sink struct {
	Customer     domain.Customer
	Orders       []domain.Order
	ProductDetail domain.ProductDetail
	Profile      domain.CustomerProfile
	Tags         domain.ProductTags
	Nested       domain.OrderWithItems
	VendorRows   []domain.VendorRevenueRow
	Ledger       []domain.LedgerEntry
	NewOrderID   int64
	N            int32   // scanned into by Z1
}

// internal/store/store.go
type Store interface {
	Name() string

	Ping(ctx context.Context, s *Sink) (rows int, err error)                       // Z1
	GetCustomer(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)  // R1
	ListOrders(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)   // R2
	GetProductDetail(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error) // R3
	GetProfile(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)   // R4
	GetProductTags(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)   // R5
	GetOrderWithItems(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error) // R6
	VendorRevenue(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error) // A1
	CreateOrder(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)  // W1
	CreateOrderItems(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error) // W2
	FulfilOrder(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)  // T1
	ListLedger(ctx context.Context, a *argen.Arg, s *Sink) (rows int, err error)   // N1

	PoolProbe(ctx context.Context) (pool.Snapshot, error)
	HoldConn(ctx context.Context, hold func() error) error   // prefill barrier, §7
	Close() error
}
```

**Every method returns `(rows int, err error)` and empty results are not errors.** GORM `Find` on a slice returns an empty slice with nil error; GORM `First`/`Take` returns `ErrRecordNotFound`; sqlc `:one` returns `pgx.ErrNoRows`; sqlc `:many` returns nil. Left alone, the same argument is a completion for one variant and an error for another — different throughput denominators, different per-op allocation denominators, and the "keyspace miss" taint firing for one variant and not the other. Rule: **not-found is `rows=0, err=nil` in every variant**, and `rows_returned_total` must match across variants within a `(suite, rep)` to within 0.5% or the run fails. A differing row count is a bug in one variant's query, not a performance result.

```go
// internal/errs/classify.go — the ONLY place a driver error is interpreted.
func Class(err error) string // "" | "no_rows" | "timeout" | "conn" | "constraint" | "stale_stmt" | "other"
```

Implemented with `errors.Is` against `pgx.ErrNoRows`, `sql.ErrNoRows`, `gorm.ErrRecordNotFound`, `context.DeadlineExceeded`, and `errors.As` on `*pgconn.PgError` for SQLSTATE. `TestNoStringErrorMatching` walks the module AST and fails on any call to `(error).Error()` outside `internal/errs` — checkable and sufficient, unlike a regex for comparison operands, which cannot see `strings.Contains(err.Error(), …)`. `no_rows` and `stale_stmt` counts must both be zero; a nonzero `stale_stmt` fails the run, not the window.

### 4.4 Symmetric materialisation

**Every variant, without exception, scans into a variant-local row struct and then constructs the domain value into the caller's `*Sink`.** `pgx-raw` declares its own `type customerRow struct{…}` in `variants/pgx-raw/rows.go` and scans field addresses off it; it does **not** scan into the locals that feed the literal. For multi-row methods every variant allocates exactly one intermediate slice and one destination slice with `make([]T, 0, 0)`; neither is presized, for anyone.

Granting `pgx-raw` an exemption — as the original variants design did — hands it one fewer struct copy per row and, on a 20-row page, one fewer slice allocation plus 20 fewer copies, inside the clock. That is 0.5–2 µs, the same order as the entire predicted signal of the sqlc-vs-pgx subtraction, and it biases every subtraction taken against the baseline. `TestMaterialisationShape` asserts, per variant per read suite from the instrumented pass, that the allocation *profile shape* matches `pgx-raw`'s to within the intermediate row count — the shape is the same and only its cost differs.

### 4.5 Projection is a constant

`cmd/suitegen` emits `internal/suites/projection_gen.go` with one canonical ordered column list per suite. `gorm-builder` must call `.Select(suites.R3Columns)` and `bun` `.Column(...)`; a bare `Find(&Product{})` emits `SELECT *` and decodes 21 columns where the others decode 8 — a 3× payload handicap invented by the harness. `make verify` compares the `FieldDescription` name list returned by each variant per suite and requires all seven to be identical — a cheap exact gate that does not depend on normalising SQL text. `QueryFields: true` on GORM. The `SELECT *` delta is measured once, in a labelled `S1_SelectStar` window, and published as a named side finding.

### 4.6 Per-variant construction notes

**`pgx-raw`** — the floor, and therefore it must be *ordinary* pgx code, not fast pgx code. Binding rule in `variants/pgx-raw/README.md`: only what the pgx README shows. Banned: `rows.RawValues()`, `rows.Values()`, `pgx.CollectRows` with a hand-written `RowToStructByPos` (that is codegen by another name and would flatter this variant relative to sqlc), `sync.Pool` of scan destinations, manual binary decode.

**`sqlc-pgxpool` / `sqlc-stdlib`** — two `sql:` blocks over **one** `queries/` directory, which is what makes the `database/sql` subtraction a one-variable change. The override list is split into `&shared_overrides` (the twelve enums, identical) plus a per-block list, because `products.tags` must map to `domain.TextArray` and the two blocks' other types differ; a single YAML anchor is wrong as printed. `TestSqlcTypeParity` reflects over both generated `Customer` types and requires field-for-field type equality; CI runs `sqlc generate` and diffs.

**`sqlx-stdlib`** — the library's own convenience functions (`GetContext`, `SelectContext`) are the idiom and are what people actually run. R6 is the interesting case: sqlx has no association support, so the idiomatic solution is a single flat join plus a hand-written grouping loop — which makes sqlx the "one round trip, manual assembly" datapoint between the generated side and GORM. That assembler is `assemble.OrderWithItems(...)`, **shared** with the replay variant so the assembly term is common to both sides of the headline subtraction, and microbenchmarked separately into `reports/assemble-bench.txt` so it can be subtracted out.

**`gorm-raw`** — `gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), …)` over the shared handle; GORM never opens its own connection. `&gorm.Config{Logger: gormlogger.Discard, SkipDefaultTransaction: true, PrepareStmt: <axis>, QueryFields: true, DisableAutomaticPing: true}`. `logger.Silent` is *not* used: it still invokes `Trace`, computes `time.Since`, and evaluates the SQL-builder closure in some paths — non-zero, and only GORM pays it. `Discard` is the no-op implementation and is declared as a deliberately favourable-to-GORM choice. **The label in every table is "GORM, scan only" — never "GORM baseline":** `.Raw()` does not avoid the `*gorm.Statement` allocation, the callback chain, or `ScanRows` reflection. `gorm-raw` must write `AND deleted_at IS NULL` literally, because `gorm.DeletedAt` does not apply to `Raw()`; CI greps for it in every query touching `products` or `customers`.

**`gorm-builder`** — `.Raw()` appears **zero times**; `TestGormBuilderHasNoRaw` walks the package AST. This variant is configured to *win* and the post says so explicitly: `Preload` correctly ordered and **column-projected**, `SkipDefaultTransaction`, `CreateInBatches`, `PrepareStmt` at the rungs where it applies, association tags that let GORM take its fast paths.

`OrderWithItems.Customer` must not force a variant to discard fetched data. A `domain.Customer` with "only four fields populated by contract" is unimplementable against a byte-identical gate: the canon LATERAL query selects four customer columns, `Preload("Customer")` populates nine, and GORM would then have to **zero five fields inside the timed window** — a harness tax paid by exactly one variant, and the implementer's most likely fix is the dishonest one. So:

```go
type CustomerRef struct{ ID CustomerID; FirstName, LastName, Email string }
type ProductRef  struct{ ID ProductID; Name string }
type OrderItem   struct{ ID int64; OrderID OrderID; ProductID ProductID; Product ProductRef
                         Quantity int32; UnitPriceMinor Minor; DiscountBP BasisPoints }
type OrderWithItems struct{ Order Order; Customer CustomerRef; Items []OrderItem }
```

```go
db.WithContext(ctx).
  Preload("Customer",      func(d *gorm.DB) *gorm.DB { return d.Select("id","first_name","last_name","email") }).
  Preload("Items",         func(d *gorm.DB) *gorm.DB { return d.Order("order_items.id") }).
  Preload("Items.Product", func(d *gorm.DB) *gorm.DB { return d.Select("id","name") }).
  Take(&o, id)
```

Stated consequence in METHODOLOGY: R6's Preload statements are column-projected so all variants return the same data, so **R6 does not carry the `SELECT *` wire-bytes finding** — R1, R3 and N1 carry it, and `bytes_recv_per_op` on those suites is where it is published. `Take` not `First`, because `First` appends `ORDER BY "customers"."id" LIMIT 1` and would make the shared-SQL claim false.

**`gorm-raw[builder-sql]`** — executes the byte-exact statement *sequence* captured from `gorm-builder`, so the SQL confound is removed by construction. R6's second statement binds a value produced by the first, so "byte-exact statements with `$n` placeholders" is not implementable without a binding grammar, and whatever the implementer invents becomes an uncontrolled part of the headline. The captured file carries it:

```
-- variant: gorm-builder  suite: R6  statements: 4  captured-at: <commit>
-- stmt 1
-- args: arg.OrderID, const.int(1)
SELECT ... FROM orders WHERE orders.id = $1 ORDER BY orders.id LIMIT $2
-- stmt 2
-- args: rows[1].customer_id
SELECT id, first_name, last_name, email FROM customers WHERE customers.id = $1
-- stmt 3
-- args: rows[1].id
SELECT ... FROM order_items WHERE order_items.order_id = $1 ORDER BY order_items.id
-- stmt 4
-- args: distinct(rows[3].product_id)
SELECT id, name FROM products WHERE products.id = ANY($1)
```

Grammar: `arg.<Field>`, `const.int(n)`, `rows[N].<column>`, `distinct(rows[N].<column>)` (deduplicated, sorted, one array parameter). Anything else fails the parse at load time, before timing. `TestBuilderSQLReplayMatchesTracer` asserts the replayed sequence's shape-hash list equals `gorm-builder`'s element for element.

**`bun`** — `bun.NewDB(sqlDB, pgdialect.New())` over the **same** `*sql.DB` construction path. No bun query hook is installed; the counter already sees everything, and installing one would charge bun for instrumentation the others don't pay. bun exists in the set to stop the post being "GORM is slow": if bun's builder is materially cheaper on identical SQL, the finding is about GORM's implementation, not about ORMs.

**`gorm-builder-joins`** — bun compiles has-one/belongs-to `Relation()` into a JOIN on the parent query; only has-many produces a second statement, so bun's R6 is **2** statements, not 4. On Tier C that is a 2×RTT advantage that has nothing to do with implementation quality, and it sits under the headline ORM-vs-ORM comparison. So `gorm-builder-joins` uses `Joins("Customer")` + `Preload("Items")` with a joined Product to match bun's shape, and **`bun − gorm-builder-joins` is the only published form of that subtraction**; `bun − gorm-builder` goes to the appendix with a "different round-trip strategy" marker. The statement-count column in every table is derived from measured `statements_per_op`, never from a design document.

### 4.7 Tag dialects on one set of domain structs

| Artifact | Tags | Used by |
|---|---|---|
| `internal/domain/*.go` | **none** | the interface, the golden serialiser, the report |
| `internal/model/*.go` | `gorm:"column:…"` **and** `db:"…"` on the same fields, plus `TableName()` | gorm-builder, gorm-raw, sqlx-stdlib |
| `variants/bun/model.go` | `bun:"table:…"` + `bun.BaseModel` | bun |
| generated | — | sqlc ×2 |
| none | — | pgx-raw, pgx-reflect (variant-local row structs) |

bun cannot share the model package: `bun.BaseModel` is a zero-field embedded struct GORM's schema parser rejects. That is bun's own requirement, gets three lines in METHODOLOGY, and is not a fairness problem because tag parsing happens once at schema-cache warm and never in the timed window.

Two tests, because the naive parity test cannot pass — `domain.OrderItem.Product` has no counterpart in `model.OrderItem` (which carries `ProductID` plus a GORM association), and `domain.OrderWithItems` has no table:

```go
// Mapping types match the SCHEMA, not the domain: scannable exported fields (excluding
// associations and bun.BaseModel) <-> the table's columns, by tag name, with a fixed
// kind-compatibility table, parsed from testdata/golden/schema.sql.
func TestModelMatchesSchema(t *testing.T)

// The domain value is TOTAL: every exported field of every domain type returned by every
// Store method is non-zero in at least one golden case. This catches "the conversion forgot
// a field", which is the failure the parity test was actually reaching for.
func TestDomainFieldsAllPopulated(t *testing.T)
```

Explicit `TableName()` on every model (GORM's inflection breaks on `inventory`), and the schema has **no** DB-side default on any column the write path touches — `created_at` is supplied as a parameter from the deterministic arg stream by every variant, because GORM auto-populates `CreatedAt` client-side while a hand-written query would use server-side `NOW()`, which is both an extra field on the wire and different data.

---

## 5. The decomposition argument (subtraction table)

### 5.1 The chain is a partition, not a hypothesis

Telescoping differences sum to the total by construction:

```
pgx + (sqlc−pgx) + (stdlib−sqlc) + (sqlx−stdlib) + (gormraw−sqlx) + (gormb−gormraw) ≡ gormb
```

A "residual" computed from these six terms is identically zero per rep. Any nonzero value in a median-of-reps rendering is median non-additivity, not layer interaction — and publishing that artifact under the label "the layers do not sum to the measured total" is the one number in the document a careful reader would check with a calculator. So the partition is labelled as a partition, and the falsification test is separate and real.

### 5.2 T7a — partition of `gorm-builder` p50 on R6, per tier

Row 1 of the naive version labelled `pgx-raw`'s entire latency as "wire + server" and assigned it most of the total. That quantity contains Postgres planning and execution, pgx's own encode/decode/scan, and the client syscall path — none of which is wire. It is split, and the anchor suite Z0 is actually used:

| Term | Isolated by | Tier L | Tier C |
|---|---|---|---|
| network + protocol floor | `Z0` p50 (bare `pgconn`, simple protocol, harness's own connection) | ~26 µs | ~412 µs |
| server execution + planning | `pg_stat_statements.(total_exec_time + total_plan_time)/calls`, R6's queryid set | ~14 µs | ~14 µs |
| pgx client encode/decode/scan | `pgx-raw`(R6) − floor − server exec | measured | measured |
| generated scan + typed mapping | `sqlc-pgxpool` − `pgx-raw` | measured | expected below floor |
| `database/sql` call overhead | `sqlc-stdlib` − `sqlc-pgxpool` | measured | expected below floor |
| reflective row mapping | `sqlx-stdlib` − `sqlc-stdlib` | measured | expected below floor |
| ORM scan + callbacks (identical SQL) | `gorm-raw` − `sqlx-stdlib` | measured | expected below floor |
| Preload assembly − hand assembly | `gorm-builder` − `gorm-raw[builder-sql]` | measured | measured |
| cost of the SQL GORM chose (4 RTs vs 1) | `gorm-raw[builder-sql]` − `gorm-raw` | measured | **dominant** |
| **measured `gorm-builder` p50** | | | |

Generated caption: *"This is a partition, not a hypothesis: the terms sum to the measured total by construction. The additivity assumption is tested in T7b."*

Three labelling rules, enforced by `internal/report/subtractions.go`:

1. **Any subtraction whose two sides have different captured SQL is refused**, unless SQL difference is the stated subject — only the last two rows and the R6 suite are on the allow-list. The generator reads the committed shape-hash files and will not emit the row otherwise.
2. **Any difference smaller than the A/A floor renders as `— (below noise: floor = X µs, delta CI = [a,b])`, never as a number.** Both quantities appear; a bare "below noise" is not enough.
3. **`gorm-raw` is not a baseline.** Any sentence of the form "GORM costs X" must name the two variants subtracted. `gorm-raw − pgx-raw` crosses two layers simultaneously and appears in the appendix with an explicit *not attributable* marker.

`bun` is excluded from the chain — its design does not differ from a neighbour by exactly one layer, and including it would be arithmetic theatre. It is reported as a standalone comparator against `gorm-builder-joins`.

### 5.3 T7b — the interaction test, which can actually fail

Complete the 2×2 that three existing variants already occupy:

|  | codegen-typed scan | reflective scan |
|---|---|---|
| **pgx transport** | `sqlc-pgxpool` | **`pgx-reflect`** |
| **`database/sql` transport** | `sqlc-stdlib` | `sqlx-stdlib` |

| Quantity | |
|---|---|
| predicted `pgx-reflect` = `sqlc-pgxpool` + (`sqlx-stdlib` − `sqlc-stdlib`) | point + CI |
| measured `pgx-reflect` | point + CI |
| **interaction** (measured − predicted), paired | point + CI |
| noise floor, this tier/suite/rate | |

This residual can be nonzero, and it tests precisely what the decomposition assumes: that a layer's cost does not depend on which other layers are present. `decompose.go` emits an automatic demotion paragraph — *"the transport and scan layers interact (interaction X µs, floor Y µs); the partition in T7a is descriptive, not additive"* — keyed to **this** number, and the waterfall's alert bar is driven by it, not by the identically-zero partition residual.

### 5.4 The `ladder/v0…v4` chain

Cumulative tuning, where each rung is a mutation rather than an alternative, so it is a branch chain with the harness on `main` merged forward. `git diff ladder/v0..ladder/v1` is one file, and that is the best thing the post can link.

| Rung | The one change | Scope |
|---|---|---|
| `v0` | library defaults on both sides — the only place defaults are permitted | Tier L, R1 + R6, REPS=10 |
| `v1` | pools pinned (§7) | same |
| `v2` | `stmt_mode = cache_statement` + GORM `PrepareStmt`, with the plan-cache sub-axis | same |
| `v3` | batching: `pgx.Batch` of multi-row INSERTs vs `CreateInBatches` vs bun bulk, all size 100, all returning generated ids | Tier L, W2 |
| `v4` | binary parameters, typed scan targets | Tier L, R1 + R6 |

**`v3` compares INSERT to INSERT.** `pgx.CopyFrom` uses the COPY sub-protocol — no per-row parse, no parameter binding, no `RETURNING` — so a 5–10× "batching win" that is really a protocol substitution would be the most attackable number in the repo. `CopyFrom` is measured and published as `bulk_load_ceiling`, a separately labelled line that never appears in the ORM comparison chart, captioned *"COPY is a different wire protocol; it does not return generated ids and is not a substitute for INSERT here."* `verify:batchsemantics` asserts the three INSERT implementations return the same generated id set, which `CopyFrom` structurally cannot — making the exclusion mechanical rather than editorial.

**`v2` is published twice**, because the prepared-statement rung has an asymmetry: `gorm-raw` at `PrepareStmt: true` uses GORM's own `*sql.Stmt` cache (its own `RWMutex`, its own per-conn slice scan) while `sqlx-stdlib` goes through pgx's per-conn cache — two different mechanisms under a row labelled "GORM's scanner". So the scan-layer row is published at `v1` (both off), and at `v2` we run `gorm-raw` and `gorm-raw@noprep` and publish `gorm-raw@noprep − sqlx-stdlib`, with the `v2/v1` delta on `gorm-raw` published separately as *what GORM's `PrepareStmt` buys*.

`verify:poolcfg` reads its expectation from `internal/ladder/manifest.json` keyed by rung, so `v0`'s library defaults are an asserted expectation rather than a gate exemption.

---

## 6. Workload suites

Thirteen suites. `internal/suites/registry.go` is generated from this table, `docs/PREREGISTRATION.md` embeds it verbatim before the first cloud run, and `verify:suites` diffs the three. **Budget is absorbed by reducing rate points and rep counts, never by dropping a suite** — cutting the suites where the ORM does fine produces an honest-looking, biased result set.

| ID | Name | Measures | Shape | RTs (sqlc/gorm) | rows | rate | window | samples | tier |
|---|---|---|---|---|---|---|---|---|---|
| `Z0` | `rtt_floor` | the network floor. **Harness-owned, not a variant** | bare `pgconn`, simple protocol, `SELECT 1`, serial | 1 | 1 | — | continuous 10 Hz + 500×2/window | — | both |
| `Z1` | `ping` | per-call library overhead at minimum payload; makes `R1−Z1` interpretable | `SELECT 1` through each variant's normal read path, scanned into `int32` | 1/1 | 1 | 4000/s | 10 s | 40,000 | both |
| `R1` | `point_read` | minimal per-op cost: one round trip, one narrow row | PK read, 9 cols | 1/1 | 1 | 3000/s | 10 s | 30,000 | both |
| `R2` | `list_page` | per-row scan cost amortised over a realistic page | index scan, `ORDER BY placed_at DESC, id DESC LIMIT 20` | 1/1 | 20 | 1500/s | 10 s | 15,000 | L |
| `R3` | `wide_row` | **per-column** scan/reflection cost. `R3−R1` gives cost-per-column, the number that generalises | `product_details`, 40 cols | 1/1 | 1 | 1200/s | 10 s | 12,000 | both |
| `R4` | `nullable_heavy` | NULL-handling paths; 12 of 16 cols nullable, exactly 50% NULL by construction | `customer_profiles` | 1/1 | 1 | 1500/s | 10 s | 15,000 | L |
| `R5` | `array_jsonb` | `TEXT[]` + `JSONB` decode | `products.tags` (6 elems) + `attributes` (~230 B) | 1/1 | 1 | 1500/s | 10 s | 15,000 | L |
| `R6` | `nested_one_to_many` | **the headline.** order + customer + 3 items + product names | see below | 1/**4** | 1+1+3 | 800/s | 14 s | 11,200 | both |
| `A1` | `agg_vendor_revenue` | server-CPU-dominated work; client overhead as a fraction. Proves the story inverts | 3-way join + agg, LIMIT 25 | 1/1 | 25 | 150/s, 4 workers | 14 s | 2,100 (p50/p90/p95 only) | L |
| `W1` | `write_order` | one explicit transaction, 1 order + 3 items | see §6.2 | 5/5 | — | 600/s | 20 s | 12,000 | both |
| `W2` | `write_batch` | batched insert, 100 items, one statement | multi-VALUES | 2/2 | — | 80/s | 25 s | 2,000 (p50/p95) | L |
| `T1` | `txn_fulfil` | transaction plumbing + round trips | 6 statements, §6.2 | 6/6 | — | 400/s | 25 s | 10,000 | both |
| `N1` | `numeric_as_text` | `NUMERIC` decode, quarantined | 100 rows × 5 cols, `amount::text` | 1/1 | 100 | 800/s | 14 s | 11,200 | L |

Secondary, labelled, never in a headline chart: `R6b_PreloadInLoop` (the configuration where N+1 *is* real), `R1_SelectStar`, `W2_CopyFrom` → `bulk_load_ceiling`, `N2_numeric_native` (each variant uses its library's native numeric type converted to `domain.Decimal` inside the clock — the honest quarantine, excluded from every subtraction by name), `Z1_TLS` on Tier L.

### 6.1 R6 expanded, because it carries the post

| Variant | Statements | Shape |
|---|---|---|
| `pgx-raw`, `sqlc-*`, `gorm-raw` (canon) | 1 | `LEFT JOIN LATERAL (SELECT json_agg(… ORDER BY oi.id) FROM order_items oi JOIN products p …)` |
| `sqlx-stdlib` | 1 | flat 4-way join returning 3 rows + `assemble.OrderWithItems` |
| `gorm-builder` | 4 | root `Take` + 3 column-projected `Preload`s |
| `gorm-builder-joins` | 2 | `Joins("Customer")` + `Preload("Items")` with joined Product |
| `bun` | 2 | `Relation()` — belongs-to compiles to a JOIN |
| `gorm-raw[builder-sql]` | 4 | the byte-exact four statements, replayed, + the same `assemble` call |

`gorm-builder − gorm-raw[builder-sql]` is Preload's assembly premium over hand assembly. `gorm-raw[builder-sql] − gorm-raw` is the cost of 4 round trips instead of 1. On Tier L those are comparable; on Tier C the second should swallow the first by an order of magnitude. **That contrast is the post.**

### 6.2 The write and transaction suites, enumerated

`T1` is described as "6 statements" and on Tier C six round trips at ~412 µs each *is* the number, so it is enumerated rather than left to each implementer:

```
1  BEGIN
2  SELECT variant_id, warehouse_id, on_hand FROM inventory
     WHERE variant_id = $1 AND warehouse_id = $2 FOR UPDATE
3  UPDATE inventory SET on_hand = on_hand - $3 WHERE variant_id = $1 AND warehouse_id = $2
4  INSERT INTO bench_orders (...) VALUES (...) RETURNING id
5  INSERT INTO bench_order_items (...) VALUES (...),(...),(...)
6  COMMIT
```

`statements_per_op == 6` and `round_trips_per_op == 6` are asserted for every variant on T1 from the accounting rep; a variant that differs is reported, not silently compared.

**Transactions are specified semantically, not by library default.** GORM wraps every write in `BEGIN…COMMIT` — a real cost users pay, but comparing it to a bare autocommit INSERT is not the same operation. Left alone, GORM loses on *semantics*; turned off silently, GORM wins by not providing the guarantee. So W1/W2/T1 are specified as *"one explicit transaction containing N statements"*, every variant implements it explicitly (`pgx.BeginFunc`, `sqlx.Tx`, GORM `SkipDefaultTransaction:true` + explicit `db.Transaction`), and that is the apples-to-apples headline. A second labelled axis `txn ∈ {explicit, library_default}` publishes the cost of GORM's default wrapper as its own named finding. `verify:txncount` asserts `Δxact_commit == completed` on the explicit axis, scoped to `datname='dblt'` with the probe and guards on `dblt_meta`.

**W2 gives every variant the same statement.** Handing `pgx-raw` a `pgx.Batch` of 50 separate INSERTs while everyone else gets one multi-VALUES statement is 50× the server-side statement work for the baseline. All variants issue one multi-VALUES INSERT; `statements_per_op == 1` is asserted at `v3`.

### 6.3 Parameterisation and per-suite rates

One global rate across a ~100 µs point read and a ~7 ms aggregate cannot work: whatever rate keeps A1 below the knee for the slowest variant starves R1, and whatever rate loads R1 puts A1 past the knee for the slowest variant only — at which point the standard forbids quoting that variant's percentile at all, so the slowest variant's headline number is unquotable while the fastest one's is fine.

`make calibrate` measures closed-loop capacity per (suite, tier) for the **slowest** variant and writes the committed, hashed `infra/params/workload.json`. `rate = 0.40 × min_over_variants(capacity)`, and independently the runner enforces a pool-capacity ceiling:

```
R_max(suite, tier) = MaxConns / (round_trips × rtt_p50 + server_exec_p50)
```

```
refusing RATE=8000 for R6 on tier C: pool capacity ceiling is 10,204 ops/s
(16 conns / (4 round trips × 412µs + 78µs)); at this rate you are measuring MaxConns.
```

This is the control that stops "GORM issues 4 round trips" from becoming "GORM saturated a 16-connection pool" wearing the label "ORM overhead". Rates are capped at `0.60 × R_max`.

Arguments are drawn uniformly over the derived key space (uniform maximises index-descent depth variance, but identically for all seven, so it cancels in every subtraction) and are **pre-generated before the window**, pointer-free:

```go
// internal/argen/args.go — no slices, no strings, no time.Time, no *time.Location.
// A 480k-element []Arg then costs the GC nothing to scan; with pointers, the write
// suites' item slices would make GC scan cost differ by suite inside the measurement.
type ItemArg struct{ ProductID, PriceMinor int64; Quantity int32; _ int32 }
type Arg struct {
	CustomerID, OrderID, ProductID, VariantID, TotalMinor int64
	CreatedAtUnixNano int64
	Items      [8]ItemArg
	ItemCount  uint8
	_          [7]byte
}
func Generate(s suite.Def, seed int64, workerID, n int) []Arg {
	r := rand.New(rand.NewPCG(uint64(seed), uint64(workerID)))  // NOT seed+workerID:
	// (42,1) and (43,0) would be the same stream, which weakens a determinism claim
	// that is a selling point.
	...
}
```

Every variant performs the identical `time.Unix(0, a.CreatedAtUnixNano).UTC()` inside the timed region — an explicit allowlisted exception in `verify:notax`, justified because it is the same constant term for all seven and is absorbed by the A/A floor.

---

## 7. Pool pinning and the equivalence assertion

### 7.1 The canonical spec

```go
// internal/pool/spec.go — the one literal. Every variant's Open takes this value.
type Spec struct {
	MaxConns, MinConns       int32
	MaxConnLifetime          time.Duration
	MaxConnIdleTime          time.Duration
	MaxConnLifetimeJitter    time.Duration
	HealthCheckPeriod        time.Duration
	ExecMode                 pgx.QueryExecMode
	StatementCacheCapacity   int
	DescriptionCacheCapacity int
	GormPrepareStmt          bool
	LoadWorkers              int
}

func Pinned() Spec {
	return Spec{
		MaxConns: 16, MinConns: 16,
		MaxConnLifetime: 24 * time.Hour,  // NOT 0: pgxpool substitutes 1h for zero
		MaxConnIdleTime: 24 * time.Hour,  // NOT 0: pgxpool substitutes 30m for zero
		MaxConnLifetimeJitter: 0,         // jitter would desynchronise the two pools
		// 1m, the default, is DELIBERATE and not 24h. With lifetime and idle both at 24h
		// the health check destroys nothing; it is the only mechanism that replenishes
		// MinConns after a transient loss. Setting it to 24h buys nothing and silently
		// disables that. database/sql has no MinConns analogue at all: SetMaxIdleConns
		// caps idle connections, it does not create them — which is why the prefill
		// barrier below is load-bearing for those five variants.
		HealthCheckPeriod: time.Minute,
		ExecMode: pgx.QueryExecModeCacheStatement,
		StatementCacheCapacity: 512, DescriptionCacheCapacity: 512,
		GormPrepareStmt: false,
		LoadWorkers: 64,                  // == 4 × MaxConns; see 7.2
	}
}
```

`database/sql` mapping: `SetMaxOpenConns(16)`, `SetMaxIdleConns(16)`, `SetConnMaxLifetime(24h)`, `SetConnMaxIdleTime(24h)`. **One `*sql.DB` per variant instance**, never one shared across the five — `application_name` is baked into the `ConnConfig` at `RegisterConnConfig` time, so a shared handle makes the `pg_stat_activity` filter return the union and per-variant backend counting meaningless. `Close()` calls `stdlib.UnregisterConnConfig(name)`; `TestNoConnConfigLeak` asserts the package-level registry is empty after constructing and closing all seven, which matters across ~90 process lifetimes.

Pinning two of six knobs is not pinning. Left at defaults, pgxpool recycles connections at 1 h and health-checks every minute while `database/sql` never expires anything — so over a long session the pgx-native variants burn a TLS handshake inside a measured window and the stdlib variants do not. That is the same defect the repo exists to expose, wearing a different hat.

### 7.2 Workers are not pool size

**[PATCH RECONCILED — variants vs harness.]** The variants design set `Workers == MaxConns`, which makes pool contention structurally impossible: a serial worker holds at most one connection, so acquire can never block once the barrier has materialised N connections, and the repo's own thesis becomes unmeasurable. The harness patch is right on the principle. **[PATCH OVERRIDDEN — harness §B.2a.]** Its value of 256 is more than needed and inflates scheduler noise into a ~100 µs measurement; `4 × MaxConns` makes queueing observable while keeping goroutine-layer scheduling well below the service time.

```go
// internal/orchestrate/validate.go
func checkWorkers(cfg Config, poolSizes []int) error {
	if cfg.LoadWorkers < 2*maxOf(poolSizes) {
		return fmt.Errorf("load_workers=%d must be >= 2x the largest pool size %d, "+
			"otherwise pool_waits is structurally zero", cfg.LoadWorkers, maxOf(poolSizes))
	}
	return nil
}
```

`load_workers = 64` in every headline cell, recorded per sample. Pool size is an **independent axis**: `{lib-default, 8, 16, 64}`. Because `MaxIdleConns=2` is the effect under study, `lib-default` is a *value on the pool axis run interleaved inside the same session*, not a different git branch run on a different day — a two-panel hero chart whose panels came from separate sessions differs by session, clone state, neighbour noise and wall clock, which are exactly the confounds the caption would claim are excluded. The `ladder/v0..v1` branches remain, for the narrative `git diff` link; the *numbers* come from the interleaved cells.

### 7.3 The prefill barrier — the proof, not the assertion

`database/sql` opens connections lazily and prefers a free cached connection, so 16 goroutines running 200 short ops each typically ends with 8–14 backends, never reliably 16; and pgxpool's `MinConns` top-up is performed by the background goroutine. A bare `ServerBackends == MaxConns` assertion after warm-up therefore fires at random.

```go
// internal/pool/prefill.go — forces N distinct backends to exist SIMULTANEOUSLY.
func Prefill(ctx context.Context, p Prober, n int) error {
	release := make(chan struct{}); ready := make(chan struct{}, n)
	errs := make(chan error, n); var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// HoldConn pins ONE physical connection and holds it until release.
			// pgxpool.Acquire / sql.DB.Conn, then SELECT pg_backend_pid().
			if err := p.HoldConn(ctx, func() error { ready <- struct{}{}; <-release; return nil }); err != nil {
				errs <- err
			}
		}()
	}
	for i := 0; i < n; i++ {
		select {
		case <-ready:
		case err := <-errs: return err
		case <-time.After(30 * time.Second):
			return fmt.Errorf("prefill: only %d/%d backends after 30s", i, n)
		}
	}
	close(release); wg.Wait(); return nil
}
```

Because every goroutine holds its connection until the barrier releases, the pool has no choice but to open N sockets and Postgres has no choice but to fork N backends. `SELECT pg_backend_pid()` is the server's identity for the socket, so the client cannot fake it; the full PID list is `warmup.backend_pids` in the sample file.

### 7.4 The equivalence assertion

The two pool implementations are genuinely different: `MinConns` is a floor maintained by a goroutine that *opens* connections; `MaxIdleConns` is a ceiling on how many returned connections are *retained*. They cannot be made semantically identical. What can be made identical is the **observable behaviour over the run**, and that is what is asserted:

> Set `MinConns = MaxConns = MaxIdleConns = MaxOpenConns = N`, set both lifetime knobs longer than the session, pre-fill the pool at a barrier, and neither pool can open or close a connection at any point during the measured window. Both are a fixed set of N permanently-established backends. The semantic difference between a floor and a ceiling is unobservable when the floor equals the ceiling equals the cap and nothing ever churns.

`pool.Assert(got Snapshot, want Spec)` hard-fails, `os.Exit(2)`, before any timing, if any declared value differs; if `ExecMode`/`StatementCacheCap` differ; if `Impl == "database/sql"` and `MaxIdle != MaxOpen`; or if:

```go
// Adjusted so the library-default arm is not deleted by the harness.
// A default database/sql pool has MaxOpenConns == 0 (unbounded) and MaxIdleConns == 2:
// the barrier legitimately materialises load_workers backends and then tears all but
// two down the instant it releases. Asserting == max_conns would mark every
// default-pool record invalid — the harness deleting the finding.
func (r *Record) checkBarrier() error {
	want := r.Pool.MaxConns
	if want == 0 { want = r.LoadWorkers }
	if r.Warmup.DistinctBackendPIDs != want { return fmt.Errorf(...) }
	return nil
}
```

`warmup.conns_closed_after_barrier`, read from `DBStats.MaxIdleClosed` immediately after release, **is the v0 story** and belongs in a valid record, not an excluded one.

### 7.5 Dial counting exists in the clean pass

`sql.DB.Stats()` exposes close counts but no open count, so without a dialer the clean pass — which produces every published number — has no way to detect a mid-run reconnect. The tap is split: a minimal `DialCounter` (two atomics per connection *lifetime*, zero hot-path cost) is installed in **both** passes; byte counting and the query tracer are accounting-rep only.

```go
type DialCounter struct{ dials, closes atomic.Int64 }
func (d *DialCounter) Wrap(inner pgconn.DialFunc) pgconn.DialFunc { ... }
```

End of every suite, both passes: `dials == MaxConns && closes == 0`. Any violation sets `pool_churn: true`, which excludes the variant from every subtraction. Re-probed after every suite: if `BackendPIDs` is not set-identical to the post-barrier snapshot, the whole variant's results carry the flag.

### 7.6 What is published

`pool_waits` carries `count`, `total_ns`, derived `mean_ns`, `empty_acquire_count`, `canceled_acquire_count`, `new_conns_count`, `closed_max_idle`, `closed_max_lifetime`, and:

```json
"pool_wait_source": "driver counters; totals only, no distribution available"
```

**There is no `pool_waits.p99_ns`.** Neither `sql.DBStats` nor `pgxpool.Stat` exposes a distribution, only totals; publishing a p99 would mean either fabricating it or instrumenting `Acquire` inside each variant, which is a per-variant harness tax. A distribution is recovered only in the instrumented pass, from the block profile, labelled as such.

`/sync/mutex/wait/total:seconds` is **relabelled**: it covers `sync.Mutex`, `sync.RWMutex` and runtime-internal locks. `puddle`/`pgxpool` blocks acquiring goroutines on a semaphore *channel* receive and `database/sql` on a `connRequests` *channel* receive — channel blocking is invisible to that metric. The stated mechanism metric for the pool thesis is `pool_waits.total_ns` from the driver counters, corroborated by `/sched/latencies:seconds` p99 and, in the instrumented pass only, the block profile.

The report's **first table, before any latency number, is the pool-equivalence table**: nine rows, one column per knob, all identical, plus the observed `ServerBackends` column. That table is the proof and it goes in the README.

---

## 8. Statement / round-trip / bytes counting

### 8.1 Counters live in one dedicated rep, never in a clean one

All seven variants speak pgx, so **one instrumentation point below every library sees all seven** with no per-library hook. But the instruments do not cost the same per variant: a `QueryTracer` is two callbacks per query, a `database/sql` driver wrapper interposes on `driver.Rows.Next()` **once per row**, a `net.Conn` wrapper interposes on every syscall, and a GORM callback chain is heavier than either. Leaving them armed during a timed window taxes GORM more than pgx — in exactly the direction of the pre-announced hypothesis, which is the worst direction.

```go
// internal/orchestrate/reps.go
const (
	RepAccounting RepKind = iota // 1 per cell. Every counter armed. Latency DISCARDED
	                             // from every percentile, throughput, A/A and bench.txt.
	RepClean                     // 10 per cell. tr == nil, unwrapped dialer.
)
```

`perturbation.json` gains `counter_overhead_pct` per (label, suite): the accounting rep's p50 against the clean reps'. That pre-empts "how much did your own instrumentation cost you?" with a measurement.

### 8.2 What is counted, and how

| Layer | Mechanism | Gives |
|---|---|---|
| `pgx.QueryTracer` on both the pgxpool config and the `stdlib.RegisterConnConfig` config | `TraceQueryStart/End`, `TraceBatch*`, `TracePrepare*`, `TraceConnect*` | statements, normalised SQL text, rows, per-statement attribution to a logical op |
| `pgconn.Config.DialFunc` returning a `*countingConn` | atomics on `Read`/`Write` | round trips, bytes sent, bytes received |

**A round trip is a write→read transition**, not a write syscall. pgx flushes through a buffered writer, so a payload larger than the buffer (W2's 100-row multi-VALUES, R3's wide rows) produces several `Write` calls for one logical flush, and a `Read` may return partially — counting either over-counts precisely on the suites where the number is most load-bearing.

```go
func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p); c.sent.Add(int64(n)); c.lastWasWrite.Store(true); return n, err
}
func (c *countingConn) Read(p []byte) (int, error) {
	if c.lastWasWrite.CompareAndSwap(true, false) { c.rtt.Add(1) }
	n, err := c.Conn.Read(p); c.recv.Add(int64(n)); return n, err
}
```

`"round_trip_definition": "net.Conn Read following >=1 Write since the previous Read"` ships in the schema, and `TestRoundTripsMatchExpectation` calibrates it: an already-prepared `SELECT $1::int` over the extended protocol must yield exactly 1.0, R1 = 1, R6 gorm-builder = 4, T1 = 6.

Attribution to a logical op: `DialFunc` registers `*connCounters` keyed by the socket; `TraceConnectEnd` maps `*pgx.Conn → *connCounters`; `TraceQueryStart` snapshots and `TraceQueryEnd` diffs into the `*opcount.Op` carried in the context. Because every library propagates the context down to pgx — GORM through `tx.Statement.Context`, and `Preload`'s cloned sessions inherit it — **Preload's three extra statements land in the same `Op` as the root query.** That is the mechanism that makes "you can see it in the data" true.

The conn→counters map is **not** a bare Go map "written once, read-only thereafter": that is a data race between connect goroutines and workers that `go test -race` will catch nondeterministically and that becomes real on any post-warm-up dial. It is `atomic.Pointer[map[...]]` with an explicit `Seal()` called after `Prefill` and before warm-up; `sync.Map` only during the build phase. Both tiers connect over TCP (keying by `LocalAddr()` is unsafe on a Unix socket, where the client-side address is empty and all connections collide), and `TestDialKeyUnique` asserts `MaxConns` distinct keys at prefill.

### 8.3 Server-side cross-check, and the gate/finding split

`pg_stat_statements` is in `shared_preload_libraries` and cannot be toggled without a restart, so it is loaded on both passes and its cost is constant across variants *within a suite* — but it taxes each *statement*, so a 4-statement variant pays 4× a 1-statement one. That is not hidden: it is measured. `reports/instrument-cost.txt` publishes, from a Tier L A/B on R1 and R6, `pg_stat_statements` per-statement overhead and the client tracer overhead as two separate numbers, and the post carries the sentence. Settings pinned: `track=top`, `track_utility=off`, `track_planning=off`, `max=10000`. The clean pass never resets or reads it inside a window.

**The gate and the finding are different mechanisms.** Requiring client and server statement counts to agree within 0.5% both blocks publication and contradicts the finding it enables: GORM wraps `Create` in `BEGIN`/`COMMIT`, which the server counts under `track_utility` and a GORM callback does not, so the gate fires on every write cell — and the same disagreement is how the round-trip claim is proven.

- **Gate (accounting rep only):** `|client − server| / server ≤ 0.5%` after `utility_statements_per_op` is reported separately and accounted for. Failure writes `opcount_crosscheck: "FAIL: tracer=190231 pgss=190235 delta=4"` and marks the suite `trusted: false`; `make report` refuses to publish a statements/op from an untrusted suite.
- **Finding (all clean reps):** server-side `query_statements_per_op` against `suite.Def.ExpectedStatements`, committed in `testdata/golden/stmtcounts.json`. That needs no client tracer at all.

The distinct-normalised-statement count is the check that catches a variant emitting non-parameterised SQL with literals inlined — thousands of distinct entries, an invalidated statement cache, and a real benchmark bitten by it before.

**Query identity survives the restore.** `queryid` is a hash over the post-parse-analysis tree, which contains relation OIDs, and the entry is keyed by `dbid` — and the per-rep `DROP DATABASE`/`CREATE DATABASE` changes both. A committed `queryids.json` therefore fails from rep 2 onward, and the failure is indistinguishable from someone editing a query. Identity is keyed on the normalised **shape**:

```sql
SELECT md5(regexp_replace(s.query, '\$\d+', '$N', 'g')) AS shape,
       sum(s.calls), sum(s.rows), sum(s.shared_blks_hit + s.shared_blks_read),
       min(s.queryid) AS queryid_in_window
FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid
WHERE d.datname = 'dblt' GROUP BY 1 ORDER BY 1;
```

`testdata/golden/queryshapes.json` maps `shape → {suite, variant_set, calls_per_op}`; `queryid_in_window` is a within-window join key only.

### 8.4 The auto-generated shared-SQL disclosure

The report groups variants by observed shape multiset per suite and emits, with no human writing it:

> *In R2, variants {pgx-raw, sqlx-stdlib, gorm-raw} issued identical SQL (shape `a91c…`, 1 call/op). The delta between them is scan and mapping cost only.*

This is the mechanical answer to the strawman accusation, and it is data in this repo rather than prose. The normaliser is a real Postgres-aware tokeniser, not a regex, because whether it strips quotes or renumbers placeholders decides which subtractions are publishable:

```go
// internal/sqlnorm/norm.go
// 1 lex (identifiers, quoted identifiers, strings, numerics, $n, operators, comments)
// 2 drop comments
// 3 unquote a double-quoted identifier IFF ^[a-z_][a-z0-9_]*$ and not reserved
// 4 lowercase keywords, leave identifier case after step 3
// 5 collapse whitespace; no space before , or ) ; one space after ,
// 6 renumber $n left-to-right; the permutation IS significant
// 7 do NOT normalise SELECT * against a column list; do NOT turn a literal into a
//   placeholder; do NOT reorder a column list, a WHERE conjunction, or a GROUP BY
func Normalize(sql string) (canon string, params int, err error)
func Equal(a, b string) bool
func Fingerprint(sql string) string   // sha256[:12] — what goes in the report
```

A1's SQL is identical across all seven **because `sql/A1.sql` is written to be byte-equal after `Normalize` to what GORM's builder emits**, and `TestA1CanonMatchesBuilder` asserts it. Anything else is a coincidence waiting to break on a GORM upgrade.

---

## 9. Correctness gate

### 9.1 Postgres is the oracle

`cmd/goldgen` runs `SELECT to_jsonb(t) FROM (<query>) t` over a bare `pgconn`, so no Go driver is privileged and the answer to "how do you know the golden is right" is "the database wrote it." `goldgen` has no dependency on `internal/store`, `internal/model` or any variant package; an import-graph test enforces it.

That comparison **cannot work against the canon SQL directly**: `to_jsonb` emits column names (`first_name`) while a Go emitter emits field names; `jsonb` sorts keys by length then bytewise so declaration order is unachievable from the oracle side; `timestamptz` renders `+00:00` not `Z`; and `numeric` renders as a JSON number while the Go field is a string. So each suite gets a second file with explicit domain-field aliases:

```sql
-- sql/R1.golden.sql
SELECT to_jsonb(t) FROM (
  SELECT c.id AS "ID", c.first_name AS "FirstName", c.last_name AS "LastName",
         c.email AS "Email", c.phone AS "Phone", c.tier AS "Tier",
         c.currency_id AS "CurrencyID", c.lifetime_value_minor AS "LifetimeValueMinor",
         to_char(c.created_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS "CreatedAt"
  FROM customers c WHERE c.id = $1 AND c.deleted_at IS NULL LIMIT 1
) t;
```

Every `goldgen` session opens with, and records, `SET TimeZone='UTC'; SET DateStyle='ISO, YMD'; SET extra_float_digits=3; SET bytea_output='hex'; SET intervalstyle='iso_8601'`.

Two tests hold the oracle to the same question: `TestGoldenSQLMatchesCanon` asserts `<suite>.golden.sql` and `<suite>.sql` have the same `FROM`/`WHERE`/`ORDER BY` after `sqlnorm.Normalize` with the projection masked; `TestGoldenAliasesMatchDomain` asserts the alias set equals the exported field-name set of the suite's domain return type, so adding a domain field fails here before it fails anywhere else.

### 9.2 Canonicalisation

Canonical JSON is **keys sorted bytewise ascending, compact, no HTML escaping**. `AppendCanonical(dst []byte) []byte` is `go:generate`d per domain type and emits in sorted-name order, sorted at codegen time so there is no runtime sort and no map iteration. `encoding/json` on a `map` is banned.

| Type | Rule |
|---|---|
| integers, ids, `Minor`, `BasisPoints`, enums | base 10, unquoted. **There is no float anywhere in the golden** — the second payoff of the money decision, and it removes the whole class of "your two variants disagree in the 15th digit" |
| money | `{"minor":129900,"currency":"USD"}` via `MoneyIn(minor, cur)` |
| enums | the stable `code` string, never the integer, so a renumbering is a visible schema change |
| `time.Time` | `.UTC().Format("2006-01-02T15:04:05.000000Z")` — fixed 6 digits. Never `RFC3339Nano`, which elides trailing zeros so two equal timestamps render differently |
| nullable | JSON `null`. Never `""`, never `0` |
| `[]string` | array in Postgres order; `[]` and `null` distinguished, which requires `to_json(p.tags)` on the oracle side |
| `json.RawMessage` | recursive key sort, compact, no HTML escaping, numbers re-emitted from their literal text |
| error cases | `{"case":N,"err":"NOT_FOUND"}` / `"CONFLICT"` |

### 9.3 Ordering nondeterminism — two mechanisms, both required

1. **Syntactic.** Every canon query carries a total order terminating in a unique column, and the supporting index carries it (§2.9). `Preload` and `Relation` are forced: `d.Order("order_items.id")`.
2. **Empirical, and this is the gate.** `dblt verify --golden-stability` regenerates the entire golden three times with different planner settings per session — `enable_seqscan=off, enable_hashagg=off`; `work_mem='64kB', max_parallel_workers_per_gather=0`; `enable_indexscan=off` — and all three must be byte-identical to the committed file. This catches what a syntactic lint cannot: a total order that is total only for the current statistics.

### 9.4 Deliberate misses

The fixture contains guaranteed-absent ids (negative, since all sequences are positive): 20 of R1's 500 cases, 10 of R3's, 10 of R6's. Their golden line is `{"case":N,"rows":0}` — and because not-found is `rows=0, err=nil` for all seven (§4.3), a variant that returns a driver error fails and a variant that returns a populated struct fails. W1's fixture contains one duplicate-key insert whose golden line is `{"case":N,"err":"CONFLICT"}`.

### 9.5 SQL and plan equivalence

**Text comparison across seven variants cannot pass.** `pg_stat_statements` renumbers parameters, GORM binds where hand-written SQL inlines, GORM quotes as `"products"."deleted_at"`. A gate that is red for legitimate reasons gets weakened until it stops catching the thing it exists to catch — GORM quietly adding or dropping the soft-delete predicate. So the gate asks the question the text comparison was reaching for:

```go
// TestPlanShapeEquivalence captures EXPLAIN (COSTS OFF, VERBOSE, FORMAT JSON) for each
// (variant, suite), strips every cost, row, width, timing and buffer field, and diffs the
// remaining node tree — node types, relation names, join order, Index Cond and Filter
// predicate strings — across all seven. Did every variant give the planner the same problem?
func TestPlanShapeEquivalence(t *testing.T)
```

`dblt verify --planlock` additionally captures the canonical tree hash per suite into `testdata/golden/plans/<suite>.planhash`, from a *16-session* run rather than a single idle session — a single-session `EXPLAIN` with all parallel workers free produces a plan the measured run never gets, which is one reason `max_parallel_workers_per_gather=0` is pinned (§15). Raw normalised query texts are committed to `reports/sql-equivalence.md` as evidence for the reader, next to the plan diff.

Soft delete gets three enforcement layers, because a comment is not enforcement: the seed sets `deleted_at` non-NULL on exactly 2% of products and customers so a variant that omits the predicate returns ~2% more rows and fails the fixture immediately; the plan-shape gate; and every index serving a soft-delete-filtered query is declared `WHERE deleted_at IS NULL` so the planner produces the same shape for all seven.

### 9.6 The gate extends into the measured window

`make verify` proves the seven agree on the fixture. It does not prove they agree during `make bench`, and `Op` returning only an error would let a variant return a lazily-scanned handle, skip a conversion, or take a driver-specific fast path — correct in verify, cheaper in bench. So the `*Sink` is folded, **outside the timing boundary**:

```go
// Order-independent, because workers pull parameters concurrently and the fold order
// differs between variants and between reps of one variant. Any chained hash would
// produce a different value for identical correct results.
h    := xxhash.Sum64(sink.CanonicalBytes(buf[:0]))   // buf is per-worker, reused
sum  += h                                            // wrapping uint64
xor  ^= h
```

`(sum, xor, count)` per (variant, suite, rep) goes into the sample file, and `make report` **refuses to render** if the seven disagree on any suite, naming the pair.

### 9.7 `make verify` — what it runs

```
TestModelMatchesSchema  TestDomainFieldsAllPopulated  TestSqlcTypeParity
TestNoStringErrorMatching  TestGormBuilderHasNoRaw  TestNoFloatInDomain
TestNamedTypeScanAllVariants  TestWireFormatAssumptions  TestEnums*  TestSeedCoherence
TestNullabilityMatchesPolicy  TestRowWidthMatchesPlan  TestRNGSequence  TestCorpusChecksum
go test -race ./...
dblt verify --golden gen --check          # regenerate from Postgres, must match committed
dblt verify --golden-stability            # 3 planner configurations
dblt verify --planlock                    # 16-session EXPLAIN tree hashes
dblt verify --poolcheck --all             # §7.4 on the verify DB
dblt verify --projection                  # FieldDescription name lists identical, all seven
dblt verify --variant=<v> && cmp golden/all.jsonl out/<v>.jsonl     # for all 9 slots
dblt verify --sqlcapture --all && git diff --exit-code testdata/golden/queryshapes.json
dblt verify --collation --versions --settings --fingerprint         # both tiers
```

`make verify-fast` (the AST and parity tests only) runs in seconds and is what a contributor runs; the full gate against the 1/100-scale `testdata/fixture.sql` takes **2–4 minutes on a laptop** and that is the number stated in the README. Claiming 30 seconds for a target that includes `-race` across nine variant packages, three golden regenerations and ~48,000 serial fixture round trips is a false claim in a document whose entire purpose is credibility.

---

## 10. Harness: runner, timing boundary, statistics, A/A

### 10.1 The timing boundary, stated once and authoritatively

```
argument preparation (pre-generated; RNG drawn before the window)     ── OUTSIDE
context.WithTimeout construction                                       ── OUTSIDE
t0 = time.Now()                        [monotonic reading]
    Store method call                                                  ── INSIDE
      library scan into the variant's own row struct                   ── INSIDE
      row struct → domain value into the caller's *Sink                ── INSIDE, all seven
    returns (rows int, err error)
t1 = time.Now()
cancel()                                                               ── OUTSIDE
errs.Class(err) — deferred to after wg.Wait()                          ── OUTSIDE
xxhash fold of the Sink                                                ── OUTSIDE
sample store: indexed write into a preallocated slice                  ── OUTSIDE
```

**Inside, deliberately:** connection acquisition from the pool (a pool wait *is* the cost being measured — this is the thesis), protocol encode, network, server execution, row scan, and construction of the shared domain value. A variant that needs a conversion pays for it, because the alternative is one side paying a tax the other does not and the result coming out backwards.

The fairness guarantee is **not** "conversions are hoisted out". It is: **the domain types are the driver-native type for all seven drivers, so there is no conversion for anyone to hoist** (§2.5). The two places where a per-driver conversion is genuinely unavoidable — Postgres arrays and `NUMERIC` — are quarantined into R5 and N1/N2, whose finding *is* that conversion.

*(This resolves the three-way disagreement: the harness's `*Sink` is the mechanism, the variants design's symmetric materialisation is the rule, and the schema design's digest is the correctness extension — but the digest is folded outside the clock, not inside, because it is harness code and there is no reason to pay for it in the measurement when the fold order is what has to be order-independent anyway.)*

### 10.2 The core loop

```go
type Config struct {
	LoadWorkers int
	RatePerSec  float64
	TotalOps    int           // derived from the percentile floor; the window follows FROM it
	OpTimeout   time.Duration
	StartDelay  time.Duration // 150ms: lets every goroutine reach its first timer
	Arrival     string        // "uniform-deterministic" | "poisson"; recorded
}

func Run(ctx context.Context, cfg Config, mk func(int) Op, ws []*Worker) Window {
	t0 := time.Now().Add(cfg.StartDelay)   // monotonic; NTP steps cannot corrupt it
	var wg sync.WaitGroup
	for _, w := range ws {
		wg.Add(1)
		go func(w *Worker) {
			defer wg.Done()
			op := mk(w.ID)                  // closure built ONCE; no per-op alloc
			tm := time.NewTimer(time.Hour); defer tm.Stop()
			for i, seq := range w.Seqs {
				// Global sequence: worker w owns seq in {w, w+W, ...} < TotalOps.
				// Absolute, no accumulation, and 5000/s across 64 workers is exact.
				intended := t0.Add(time.Duration(float64(seq) * float64(time.Second) / cfg.RatePerSec))

				// === TIMING BOUNDARY OPENS at `intended` — a wall position, not an event.
				// If the worker is behind, time.Until is negative, we do not sleep, and the
				// accumulated lateness is already inside the sample. This is the whole of
				// the coordinated-omission fix.
				if d := time.Until(intended); d > 0 {
					tm.Reset(d)
					select { case <-tm.C: case <-ctx.Done(): w.Truncated = true; return }
				}
				octx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
				dispatch := time.Now()
				rows, err := op(octx, &w.Args[i], &w.Sink)
				done := time.Now()
				cancel()
				// === TIMING BOUNDARY CLOSES

				if err != nil {
					n := w.NErr
					w.ErrAt[n], w.ErrRaw[n] = int32(seq), err        // preallocated len(Seqs)
					w.ErrLat[n] = done.Sub(intended).Nanoseconds()   // classified after wg.Wait()
					w.NErr = n + 1
					continue                                          // the file is STILL written
				}
				w.RowsTotal += int64(rows)
				h := xxhash.Sum64(w.Sink.AppendCanonical(w.buf[:0]))
				w.Sum += h; w.Xor ^= h
				n := w.NDone
				w.Lat[n]    = done.Sub(intended).Nanoseconds()
				w.Svc[n]    = done.Sub(dispatch).Nanoseconds()
				w.QDelay[n] = dispatch.Sub(intended).Nanoseconds()
				w.NDone = n + 1
			}
		}(w)
	}
	wg.Wait()
	return Window{T0: t0, LastCompletionMono: ..., Workers: ws}
}
```

Three things this fixes that a naive version gets wrong:

- **A per-op deadline exists.** Without it there is no `ErrTimeout` path, the tail is unbounded, and — because a worker is serial — one stuck operation defers that worker's entire remaining schedule, so every subsequent sample records the accumulated lateness. A single 5 s stall at t=2 s in a 12 s window turns thousands of samples into multi-second "latencies" and the variant reads as having collapsed. A coordinated-omission fix would have become a coordinated-amplification bug. `op_timeout_ms` is identical across variants and recorded; `stall_events` (service time > 10× service p50) are counted with their sequence numbers.
- **The loop allocates nothing on either path.** `ErrAt`/`ErrRaw`/`ErrLat` are preallocated to `len(Seqs)` and classification is deferred, so a variant with more errors does not allocate more inside the window.
- **`ctx.Done()` sets `Truncated`**, which forces `valid: false` and lists the cell in `reports/excluded.md`. Otherwise a partially cancelled run writes as a short but otherwise normal record and the sample-floor checks silently degrade percentiles to `null` instead of flagging truncation.

**Op count is derived from the percentile floor, not from a fixed window:**

```go
func WindowFor(rate float64, want []stats.Pctl) (totalOps int, window time.Duration) {
	totalOps = int(math.Round(rate * baseSeconds))
	if floor := stats.MinSamplesFor(want); totalOps < int(math.Ceil(1.25*float64(floor))) {
		totalOps = int(math.Ceil(1.25 * float64(floor)))
	}
	return totalOps, time.Duration(float64(totalOps)/rate*float64(time.Second))
}
```

`window_sec` is per-cell and recorded; it is not a constant.

### 10.3 Warm-up — three phases, and the write path is warmed

**Phase 1: the prefill barrier** (§7.3). **Phase 2: read-only load warm-up**, 6 s at the target rate, running R1/R2/R3/R6, filling each backend's server-side plan and statement caches, the client-side statement cache, and shared buffers. **Phase 3: write prime**, only for mutating suites.

Phase 3 exists because the read-only rule and the plan-settling rule cannot both hold otherwise. `plan_cache_mode=auto` builds a custom plan for the first five executions of a prepared statement then switches to a generic plan — **per connection, per statement**. Warm only the read statements and the W1/W2/T1 statements' first five executions land inside the measured window on 16 connections crossing the threshold at 16 different moments: bimodal latency attributed to the driver, on exactly the suites where the batching rung lives. So each held connection executes every statement, read and write, **eight times** (8 > 5), with the write executions inside a transaction that is rolled back against the scratch tables. A rolled-back execution still increments `custom_plans`/`generic_plans`, so the decision settles; it consumes identity values and emits WAL, both bounded and both recorded as `warmup.write_prime_ops`, `warm_identity_gap`, `warmup.restored_before_window: true`.

`guard.Plan` then asserts, per write window, that the `custom_plans` delta is **0** and the `generic_plans` delta equals `completed`. `plan_cache_mode` is also an explicit published axis (`auto` and `force_custom_plan`), with the difference reported as its own line item, because the prepared-statement rung otherwise conflates a planner effect with a parse-avoidance effect.

**Warm-up completeness is a decrease test, not an absolute level.** `pg_stat_statements.track_planning` is off (its cost is asymmetric), and pgx's `QueryExecModeExec` re-plans every op by design — so `plans_per_op > 0.01` as a completeness proof is both unavailable and, where available, wrong. Instead the completeness signal is the barrier's distinct-PID cardinality (connections) plus a per-connection `pg_prepared_statements` count (caches), which are two orthogonal proofs.

### 10.4 `kept_up`

```go
// kept_up is true iff ALL of:
//  1 (completed+errors)/total_ops >= 0.99 AND achieved/offered >= 0.99
//  2 queue_delay_p99 <= instrument.pacer_error_p99 + 0.25*service_p50
//  3 the OLS slope of the per-decile median queue delay is NOT significantly positive at
//    95% (two-sided t, 8 df) AND slope*window_sec < 0.25*service_p50
//  4 stall_events == 0
// Backlog is measured as time.Since(intended[head]) — NOT channel depth, which saturates
// at capacity and can make the coordinated-omission guard structurally unable to fire.
```

The earlier `queue_delay_p99 < 2 × per-worker period` scaled with worker count rather than with the system under test: at 64 workers that threshold is 128 ms at 500/s, so a cell whose queue delay is 300× its service time would pass. `kept_up_failure_reason` names the failing clause and prints on the hatched marker; the report refuses to draw a latency percentile from a `kept_up == false` cell.

### 10.5 The instrument measures itself first

Nothing is quoted without the instrument's own numbers next to it. `internal/instrument` runs the `nop` variant at every rate in the session, `REPS=3`, **first**, into `probe/instrument.json`: `nop_service_p50/p99_ns`, `pacer_error_p50/p99/max_ns`, `harness_bytes_per_op`, `harness_allocs_per_op`, `gomaxprocs`, `client_cpuset`. Go timer wake-up jitter is tens of microseconds under load; on a Tier L measurement whose p50 is ~90 µs that is a first-order term, and it lands in every sample, in `queue_delay_p99`, and in the `kept_up` decision. `PacerFloorPct = pacer_error_p99 / latency_p50` folds into the effective noise floor exactly as the transit floor does.

### 10.6 Statistics — one definition each

| Quantity | Definition |
|---|---|
| Latency | `t1 − t0` around one `Store` call, from `intended` send, nanoseconds |
| Percentile | Hyndman & Fan **type 7** — linear interpolation at rank `h = p(n−1)`, zero-indexed. Named in every caption. `internal/stats/quantile.go`, one implementation |
| **Reportable ceiling** | Report `p_q` only if `count × (1−q) ≥ 100`. Derived from `count`, never hardcoded. **p99.9 is therefore suppressed everywhere in this design**; p99 requires ≥ 10,000 and is suppressed for A1 and W2. Suppressed cells render `—` with a generated footnote naming the rule and the count |
| Reported statistic | **Median across reps** of that rep's statistic (merging arrays across reps hides between-process variance, which is most of the real variance) |
| Confidence interval | **BCa** bootstrap over the per-rep values, 10,000 resamples, `rand.NewPCG(0x64622d6c74, 42)`. Plain percentile bootstrap undercovers badly at n=10 (~85% actual for a nominal 95%); BCa costs one jackknife pass. `TestBCaCoverage` runs a synthetic 10-sample lognormal 2,000× and asserts empirical coverage ≥ 0.92 |
| Delta | BCa over **rep-group-paired** values, resample index shared. Absolute ns and ratio |
| **Ratio, normatively** | Per resample *b*: `median(A*_b)/median(B*_b)`. **Not** the median of per-rep ratios |
| Throughput | `count_completed ÷ (t_last_completion − t_first_intended)`. `internal/stats/throughput.go` is the only place it is computed |
| Achieved rate | `(completed + errors) ÷ window` — a **different** quantity, named as one, with its own schema field |
| Errored ops | timed into a separate `latency_ns_err` array; never enter a percentile; `errors` always written even when zero |
| Load model | **open loop**, fixed concurrency 64, uniform-deterministic arrivals in the headline. A labelled Poisson pass on R1 and R6 publishes the difference, because "your arrival process is deterministic" is otherwise a free hit |

**Pairing is verified, not assumed.** Pairing by rep index is only legitimate if variants were interleaved; if the runner ran all of A then all of B, rep *i* of each shares nothing but an integer, the pairing cancels no drift, and the interval is systematically narrower than the data supports.

```go
func Pairable(a, b *Cell, maxGroupSpan time.Duration) bool  // same rep_group_id, same window
func PairedDelta(a, b *Cell, sel func(Rep) float64, iters int, seed uint64) Delta
// falls back to an unpaired bootstrap and renders "(unpaired)" in the CI column
```

Enforcement of one-definition: the regex-over-identifiers test cannot see `r.AchievedRatePerSec = …` (a `SelectorExpr`) and would wrongly ban a legitimate local. Replace with a targeted AST check — fail if any package outside `internal/stats` contains a `QUO` `BinaryExpr` whose RHS calls `(time.Duration).Seconds`, with a commented allowlist file.

### 10.7 A/A, positions, and the floor

**Two pairs, every run, every tier, at every (tier, suite, rate) from which a delta is published.** Borrowing a 10k/s R1 floor for a 40k/s R1 or a 10k/s R6 finding is not permitted — percentile noise is strongly n- and rate-dependent, so the borrowed floor is simultaneously too tight at low rate and too loose at high.

```go
// FloorPct = max(PointDeltaPct, CIHiPct, PositionPct, PacerFloorPct, TransitFloorPct)
// CI upper bound rather than the point delta, because the point delta of two identical
// things is an unbiased estimate of zero and would under-report the floor exactly when
// the sample is small.
if f.Floor == nil {
	return fmt.Errorf("finding %s vs %s on %s/%s@%g has no A/A floor measured at its own "+
		"coordinate; refusing to render", f.A, f.B, f.Tier, f.Suite, f.Rate)
}
```

**Position.** Randomisation converts a systematic bias into variance; it does not remove it — it hides it inside the interval. So: rep is the outer loop; within each rep the cells are permuted by a seeded shuffle recorded as `order_index` and `order_seed`; **position 0 of every rep is a discarded settle cell** (§11.3), and the A/A probes sit at positions **1 and n−1**. `aa.position_effect_pct` then measures the residual drift rather than template-clone recovery — which, taken at position 0, would have measured a cold cache and then become the gate every finding must clear. On top of the floor, `internal/aa` fits `metric ~ variant + position` and publishes a `position_adjusted_delta_pct` next to the raw one; if they disagree by more than the floor, the report says so in the same sentence as the number.

**Cross-session.** The tiers run as separate sessions from separate `terraform apply`s, so every cross-tier delta spans them and a within-session floor contains none of the between-session variance. Each session opens and closes with a bracket: `sqlc-pgxpool × {R1, R6} × 5 reps` at the headline rate. `reports/noise-floor.txt` publishes three blocks — `within_window`, `within_session`, `cross_session` — and the generator hard-errors if a cross-tier chart is requested with no `cross_session` block.

`docs/METHODOLOGY.md` states precedence: **`internal/aa` governs publication; `benchstat`'s Mann-Whitney output is committed as corroboration and may disagree.** Where it does, both are shown and neither is quietly dropped. `reports/benchstat-input.txt` carries one line per rep (`BenchmarkR6/pgx-raw-4  20000  41234 ns/op …`, value = that rep's p50) so what benchstat is being fed is explicit.

---

## 11. Continuous capture (Go side and DB side, both tiers)

### 11.1 Where the DB-side capture runs — resolved

**`cmd/dblt-observer`, a separate process**, on a dedicated `*pgx.Conn` to database `dblt_meta`, as role `dblt_observer` with `application_name='dblt-capture'`. It is started by the orchestrator before the window and stopped after. This resolves the infra-vs-harness disagreement and it is not cosmetic: an in-process wait sampler issues a `pg_stat_activity` aggregate every 100 ms and scans a multi-row result, and those allocations are attributed to the variant's operations by any process-wide counter. Moving it out costs nothing — it already uses a separate connection and role — and its samples are joined by run-id and monotonic anchor at report time.

Four roles, four `application_name`s, and the grants spelled out because RDS has no superuser:

| Role | `application_name` | Database | Grants |
|---|---|---|---|
| `dblt_bench` | `dblt-pool-<variant>` | `dblt` | owner of the scratch tables only; `NOSUPERUSER` |
| `dblt_observer` | `dblt-capture` | `dblt_meta` | `pg_monitor` |
| `dblt_admin` | `dblt-orch` | `dblt_meta` | `CREATEDB`, `pg_checkpoint`, `pg_read_all_stats`, `EXECUTE ON pg_prewarm`, member of `dblt_bench` so `DROP DATABASE … WITH (FORCE)` may terminate them; `rds_superuser` on Tier C |
| probe | `dblt-rttprobe` | `dblt_meta` | login only |

`make verify` asserts `rolsuper = false` for `dblt_bench` on both tiers.

### 11.2 Client side — `internal/capture`

`runtime/metrics` only, 250 ms ticker, **preallocated** ring sized `ceil(1.5 × (warmup+window)/250ms)`, floor 512 slots, `[numScalar]float64` arrays not maps. `Float64Histogram` `Value` objects are primed in `New` so `metrics.Read` reuses their slices; `capture_test.go` asserts zero allocation over 1,000 ticks with `testing.AllocsPerRun`. If the ring wraps, `timeseries_wrapped: true` — and `Validate()` rejects it, so the field is a real invariant rather than decoration.

Scalars: `/cpu/classes/{gc/total,total,user,idle}:cpu-seconds`; `/gc/cycles/total`; `/gc/heap/{goal,allocs:bytes,allocs:objects,frees:bytes,objects,live}`; `/gc/limiter/last-enabled:gc-cycle` (**the `GOGC=off` death-spiral guard firing** — non-zero in a `GOGC=off+GOMEMLIMIT` cell means that cell is invalid as a "run hot to the ceiling" measurement); `/memory/classes/{heap/objects,total,heap/released}:bytes`; `/sched/goroutines` (must be flat at `load_workers + ~12`); `/sync/mutex/wait/total:seconds`; `/cgo/go-to-c-calls:calls` (must be 0 — non-zero means a cgo build slipped in and the comparison is invalid).

Histograms: `/gc/pauses:seconds` and `/sched/latencies:seconds`, reduced to p50/p99/max **through the same `internal/stats` interpolation**, suffixed `_hist_ns`, with the raw buckets dumped verbatim to `histograms/<label>__<suite>__r<NN>.json` — a p99 of a histogram is a lossy summary interpolated *within* an exponentially-spaced bucket, so histogram-derived and sample-derived percentiles are never plotted on the same axis.

Pool stats on the same tick via `PoolStatser`, normalised across drivers (§7.6).

Output: `results/<run-id>/timeseries/<label>__<suite>__r<NN>.csv`, one row per tick, header naming every column with its exact metric path.

### 11.3 DB side — `internal/dbcapture`, in the observer process

**Snapshot before and after each window**, diffed, into `dbstats/<label>__<suite>__r<NN>.json`:

1. `pg_stat_statements` — filtered by `userid = dblt_bench` and `datname='dblt'`, plus **`pg_stat_statements_info.{dealloc, stats_reset}` in both snapshots**. An entry evicted and reinserted between snapshots yields `after − before < 0` and silently corrupts every server-side per-op figure; a changed `dealloc` or moved `stats_reset` fails the cell, and `Validate()` rejects any negative diff component. Never `pg_stat_statements_reset()` in the clean pass — it is global and makes the run non-idempotent.
2. `pg_stat_database` for `dblt` — xact, blks, tup_*, temp, deadlocks, blk times, session/active/idle-in-txn time.
3. `pg_stat_bgwriter` and `pg_stat_checkpointer`. **PG17 moved the checkpoint columns out of bgwriter into checkpointer**, and also renamed `pg_stat_statements.blk_read_time`/`blk_write_time` to `shared_blk_*`. `dbcapture` selects the column set from `server_version_num` for all three views and records `stats_column_set: "pg17"` — getting this wrong silently produces zeros, which is exactly the class of thing a reader checks.
4. `pg_stat_io` — per backend_type × object × context. The best available separation of client-driven I/O from checkpointer I/O.
5. `pg_stat_wal` — records, fpi, bytes, buffers_full, write/sync counts and times.
6. `pg_stat_user_tables` for the mutable relations + `pg_relation_size`/`pg_total_relation_size`.
7. `pg_stat_slru` for `MultiXactMember` (§2.8).
8. `pg_settings` for the full pinned GUC list, once per run into `env.json`.

**Wait-event sampling, 100 ms, excluding idle backends.** An idle backend's `Client:ClientRead` means "no query has been sent", not "the server is waiting on the network". At 500 ops/s across 16 backends at 412 µs each, every backend is busy ~1.3% of the time, so ~99% of observations would be idle and the predicted ">60% Client:ClientRead, the server's own testimony that it is waiting on the network" would be guaranteed true and mean nothing — and it would make the Performance Insights overlay apples-to-oranges, since PI's `db.load.avg` excludes idle sessions by definition.

```sql
SELECT clock_timestamp() AS ts, state,
       coalesce(wait_event_type,'CPU') AS wait_event_type,
       coalesce(wait_event,'CPU')      AS wait_event, count(*) AS n
FROM pg_stat_activity
WHERE datname = current_database() AND application_name LIKE 'dblt-pool-%'
  AND pid <> pg_backend_pid() AND state IN ('active','idle in transaction')
GROUP BY 1,2,3,4;

-- same tick, so the denominator is explicit rather than implied
SELECT count(*) FILTER (WHERE state='active')              AS n_active,
       count(*) FILTER (WHERE state='idle')                AS n_idle,
       count(*) FILTER (WHERE state='idle in transaction') AS n_idle_in_txn
FROM pg_stat_activity WHERE datname=current_database() AND application_name LIKE 'dblt-pool-%';
```

Shares are computed over **active** backend-observations only, each with a **Wilson 95% interval** — 100 ticks is not a basis for two decimal places.

**Clock alignment.** Client samples carry monotonic nanoseconds plus two `(wall, mono)` anchor pairs at window open and close, so anyone can convert to wall time and simultaneously see how far the wall clock drifted. DB samples carry `clock_timestamp()`; the observer records its own monotonic time before and after each round trip and assigns the **midpoint**, storing `db_sample_rtt_ns` so alignment error is explicitly bounded at ±rtt/2 rather than assumed away. At session start and end, 200 sequential `SELECT clock_timestamp()` calls fit the offset by Crist