# db-lt — Variant Layer, Workload, and the Decomposition

Subsystem design. Sibling subsystems (harness/runner, stats, infra/Terraform, report generator, seed loader) are referenced by the interfaces they must honour, not designed here.

Reference-repo defects this design is written against (all verified in `/Users/srikaryaganti/workspaces/pred/pgx-sqlc-vs-gorm/`, all §14 hits): `internal/bench/runner.go:80-81` swaps allocs/bytes; `runner.go:41,58` shares one `*rand.Rand`; `runner.go:42-44` warm-up is single-threaded *and* mutating (S4/S5 write); `internal/bench/cmd.go:90` `continue`s on error; `internal/bench/suites.go:113` matches `"no rows in result set"` literally; no pool configuration exists anywhere; `internal/db/sqlc/store.go:52-57` pays a `big.Rat` conversion per parameter that GORM does not (§14.4, and it is inside the timed window); `stats.go:48` and `runner.go:85` define throughput two different ways; `suites.go:170` hardcodes ID ranges to seed sizes; five of six `C*` suites call `.Raw()` on the GORM side.

---

## 0. Schema decisions that the workload depends on

Full schema is another subsystem's deliverable; these six choices are load-bearing for A–G and are fixed here.

| Choice | Why (one line) |
|---|---|
| All money is `BIGINT` minor units (`price_minor`, `total_minor`), Go type `domain.Minor int64` | `NUMERIC` has no natural Go type — pgx gives `pgtype.Numeric`, `database/sql` gives `[]byte`/`string` — so any `NUMERIC` in a shared suite *is* §14.4. Also makes golden output exact with no float formatting rule. |
| All rates are integer basis points (`discount_bp INT`, `rating_bp INT`) | Same reason; `1 - discount` becomes `(10000 - discount_bp)` integer arithmetic, identical on all seven. |
| All IDs are `BIGINT`, Go types `domain.CustomerID int64` etc. | `database/sql` always hands back `int64`; `INT4` would force a narrowing convert on five of seven variants and not on two. |
| Enums are `SMALLINT`, Go types `domain.OrderStatus int16` | Decision 7. Named integer types are natively scannable by all seven (pgx v5 underlying-type wrap plan; `database/sql` `convertAssign` reflect Int-kind path; bun reflect fallback). `TEXT` enums would make GORM's `string` and pgx's `string` differ in allocation behaviour. |
| Nullable columns are `*T` in Go, never `sql.NullString`/`pgtype.Text` | `database/sql` explicitly supports pointer-to-pointer scan destinations; pgx, GORM, sqlx, bun all do too. It is the one nullable representation natural to all seven. |
| Arrays and JSONB live in `product_details`, not `products`; `NUMERIC` lives only in `ledger_numeric` | GORM's `First(&Product{})` emits `SELECT *`. Putting a `TEXT[]` on `products` would make every narrow read suite silently include array decode. Isolating them into their own tables makes R5 and N1 deliberate measurements instead of hidden taxes. |

Tables: `categories`, `vendors`, `customers`, `customer_profiles`, `products`, `product_details`, `inventory`, `orders`, `order_items`, `reviews`, `ledger_numeric`, plus write targets `orders_bench`, `order_items_bench` (identical DDL to `orders`/`order_items`, seeded empty).

Bench-scale cardinalities: categories 500, vendors 5 000, customers 200 000, customer_profiles 200 000, products 500 000, product_details 500 000, inventory 1 000 000, orders 1 000 000, order_items 4 000 000 (exactly 4 per order, fixed), reviews 2 000 000, ledger_numeric 1 000 000. Total ≈ 6 GB. `shared_buffers=8GB` on Tier L, `db.m7g.2xlarge` has 32 GB on Tier C. **Stated loudly in the first third of the post: the working set is buffer-resident by construction. This benchmark measures driver CPU and round trips. Disk is out of scope.** (§14 framing rule.)

Verify-scale fixture is a separate database `dblt_verify` at 1/100 scale: customers 2 000, products 5 000, orders 10 000, order_items 40 000, ledger_numeric 10 000. Committed as `testdata/fixture.sql` (plain `COPY` blocks, ~8 MB, deterministic). `make verify` runs on a laptop in under 30 s with no cloud.

---

## A. The decomposition

### A.1 The layer stack

Seven variants are seven points on a four-dimensional lattice. Nothing else about them varies.

| Layer | Values across the seven |
|---|---|
| **P — pool + `database/sql`** | `pgxpool` \| `database/sql` (over `pgx/v5/stdlib`) |
| **C — query text origin** | hand-written canon SQL \| sqlc-generated \| GORM builder \| bun builder |
| **S — row → struct** | hand-written `Scan(&a,&b,…)` \| sqlc-generated `Scan` \| sqlx `reflectx` \| GORM `ScanRows` \| bun scanner |
| **A — association assembly** | none \| GORM `Preload` \| bun `Relation` |

| Variant | P | C | S | A |
|---|---|---|---|---|
| `pgx-raw` | pgxpool | canon | hand | none |
| `sqlc-pgxpool` | pgxpool | sqlc | sqlc | none |
| `sqlc-stdlib` | database/sql | sqlc | sqlc | none |
| `sqlx-stdlib` | database/sql | canon | sqlx | none |
| `gorm-raw` | database/sql | canon | GORM | none |
| `gorm-builder` | database/sql | GORM | GORM | Preload |
| `bun` | database/sql | bun | bun | Relation |

**The critical wire invariant:** all seven speak Postgres through `github.com/jackc/pgx/v5`. `pgx-raw` and `sqlc-pgxpool` use `pgxpool` directly. The other five use one `*sql.DB` opened over `pgx/v5/stdlib`. `lib/pq` is banned, `bun/driver/pgdriver` is banned, `go-pg` is banned. Consequence: no subtraction in this repo ever conflates a wire-protocol implementation with a library, and one instrumentation point (§F) sees all seven.

### A.2 The subtraction table

Read "meaningful" as "publishable as a labelled quantity." Predictions are stated so a reader can score the design against the result.

| # | Difference | Isolates | Meaningful | Predicted (Tier L, R1) | Confound → how removed |
|---|---|---|---|---|---|
| 1 | `sqlc-stdlib − sqlc-pgxpool` | the `database/sql` layer and its pool: `driver.Value` boxing, `sql.Rows` indirection, `connRequest` channel, pool semantics | **YES — the thesis** | 6–15 µs/op | (a) different generated code → both packages generated from **one** `queries/*.sql` by one `sqlc generate`; (b) different statement-cache behaviour → both pin `pgx.ConnConfig.DefaultQueryExecMode` and `StatementCacheCapacity` (§D); (c) different nullable/int types → `sqlc.yaml` `overrides` force `*string`/`int64`/named types on **both** outputs |
| 2 | `sqlc-pgxpool − pgx-raw` | sqlc codegen overhead: params struct, row struct, generated `Scan` | **YES**, expected ≈ 0 — a near-zero here is a finding worth publishing | < 1 µs, inside A/A | `pgx-raw` could be hand-tuned past what anyone writes → rule: `pgx-raw` uses only what the pgx README shows (`pool.QueryRow(ctx,sql,args...).Scan(&a,&b,…)`); no `RawValues`, no `sync.Pool` of destinations, no `QueryExecModeExec` tricks. Enforced by review checklist in `variants/pgx-raw/README.md` |
| 3 | `sqlx-stdlib − sqlc-stdlib` | **reflection scan vs generated scan**, identical pool, identical SQL, identical driver | **YES** | 2–6 µs/op on R1, growing ~linearly in column count (see R3) | slice preallocation differences → both use the library's documented call (`sqlx.GetContext`/`SelectContext`; sqlc's generated `for rows.Next()` with `make([]T,0,0)`); neither presizes |
| 4 | `gorm-raw − sqlx-stdlib` | **GORM's scanner and per-call machinery**: `*gorm.Statement` construction, callback chain, `ScanRows` reflection — identical pool, identical SQL | **YES** | 8–25 µs/op | none needed; `Statement` allocation *is* GORM's cost. Note it is charged even in `.Raw()` mode, which is why `gorm-raw` is not a "GORM-free" baseline and must never be labelled one |
| 5 | `gorm-builder − gorm-raw[builder-sql]` | **clause building + schema cache lookup + association assembly (Preload)**, with the SQL confound removed entirely | **YES — headline** | 15–40 µs on R1; 3–10× on R6 | GORM's own SQL differs from canon → removed by construction: `gorm-raw[builder-sql]` executes the byte-exact statement sequence captured from `gorm-builder` at verify time. Also `PrepareStmt` → pinned identically (§D) and is ladder rung `v2` |
| 6 | `gorm-raw[builder-sql] − gorm-raw` | **the cost of the SQL GORM chose** — `SELECT *`, `ORDER BY pk LIMIT 1`, and Preload's N+1 — separated from the cost of GORM's Go code | **YES — the novel one** | ≈ 0 on R1; the whole of R6's gap | none: same binary, same code path, only the statement text/sequence differs |
| 7 | `bun − gorm-builder` | ORM implementation quality at equal feature level (both builders, both associations, same stack) | **YES** | bun 30–60 % of GORM's overhead | two wire stacks → bun is constructed as `bun.NewDB(sqlDB, pgdialect.New())` over **the same `*sql.DB`**; `pgdriver` banned |
| 8 | `bun − sqlx-stdlib` | bun's builder + scan over the reflection-scan floor | YES | — | — |
| 9 | `gorm-builder − pgx-raw` | "the ORM tax" end-to-end | **Sum-check only** | — | crosses ≥ 3 layers. Published only as: does it equal (1)+(2)+(3)+(4)+(5)+(6) within the A/A floor? A residual means an unmodelled layer, and the residual is itself reported as `unexplained_ns` per suite |
| 10 | `gorm-raw − pgx-raw` | nothing clean | **NO — never published as a quantity** | — | crosses P and S simultaneously; decomposable only via (1)+(2)+(3)+(4). It appears in the appendix table with an explicit "not attributable" marker |
| 11 | `pgx-raw − pgx-raw-b` | **the instrument** (A/A, §7) | — | 0.5–2 µs Tier L; 20–60 µs Tier C | run in the same pass, same binary, two labels, interleaved rep order |
| 12 | `<variant>@TierC − <variant>@TierL` | network RTT + RDS-vs-container server | **YES — the expected headline** | +350–500 µs on every read | RDS ≠ containerised PG (different hardware, different `postgresql.conf`) → the delta is **not** attributed to network. Reported against two controls: the `Z1_ping` suite (`SELECT 1`, the measured RTT floor) and `client_cpu_ns` from the instrumented pass's CPU profile, which should be tier-invariant |

### A.3 Which differences are *not* meaningful — the stated rules

1. **Any subtraction whose two sides have different tracer-captured SQL, unless SQL difference is the stated subject.** Only rows 5, 6, 9 and suites R6/W2 are exempt. Enforced mechanically: the report generator reads `testdata/golden/sql/<suite>/<variant>.sql` and refuses to emit a subtraction row for a pair whose captured SQL differs unless the pair is on an explicit allow-list in `internal/report/subtractions.go`.
2. **Any difference smaller than the A/A delta for that tier and suite.** Rendered as `— (below noise: A/A = X µs)`, never as a number.
3. **`gorm-raw` is not a baseline.** It is GORM-minus-builder. Any sentence of the form "GORM costs X" must name the two variants subtracted.
4. **Tier C read subtractions.** The prediction is that on Tier C, subtractions 1–4 and 7–8 all fall below the A/A floor and only 5, 6 and R6 survive. If that is what happens, that *is* the post's conclusion and it goes in the first three lines of the README, not in a footnote (§14 framing rule).

---

## B. The shared interface

### B.1 Timing boundary, stated once

```
argument preparation (RNG draw, key lookup, slice refill)   ── OUTSIDE
t0 = runtime nanotime
    Store method call                                        ── INSIDE
    returns fully-materialised domain values
t1 = runtime nanotime
error → sentinel mapping (errors.Is against 4 sentinels)     ── INSIDE, identical for all seven
golden serialisation, statistics, sample append              ── OUTSIDE
```

The fairness guarantee is **not** "conversions are hoisted out." It is: **the domain types are the driver-native type for all seven drivers, so there is no conversion for anyone to hoist.** That is what §0's schema table buys. The two places where a genuine per-driver conversion is unavoidable — Postgres arrays and `NUMERIC` — are quarantined into suites R5 and N1, whose finding *is* that conversion.

Every variant pays exactly one struct materialisation per row: it scans into its own scan targets and then constructs a `domain.X{…}` composite literal. No variant scans directly into a reused domain struct. This is symmetric by construction and is asserted by a test that greps each variant package's AST for a `domain.` type appearing as a `Scan`/`Get`/`Find` destination (allowed only in `pgx-raw`, where the scan targets *are* the local variables that feed the literal).

### B.2 Domain package — `internal/domain/`, no struct tags anywhere

```go
package domain

type CustomerID int64
type OrderID     int64
type ProductID   int64
type VendorID    int64
type Minor       int64 // currency minor units
type BasisPoints int32

type OrderStatus int16
const (
	OrderPending   OrderStatus = 1
	OrderConfirmed OrderStatus = 2
	OrderShipped   OrderStatus = 3
	OrderDelivered OrderStatus = 4
	OrderCancelled OrderStatus = 5
)

type CustomerTier int16 // 1..4

type Customer struct {
	ID          CustomerID
	FirstName   string
	LastName    string
	Email       string
	Phone       *string
	City        *string
	CountryCode string
	Tier        CustomerTier
	CreatedAt   time.Time
}

type Order struct {
	ID            OrderID
	CustomerID    CustomerID
	Status        OrderStatus
	SubtotalMinor Minor
	TaxMinor      Minor
	ShippingMinor Minor
	TotalMinor    Minor
	Currency      string     // CHAR(3)
	PlacedAt      time.Time
	ShippedAt     *time.Time
}

type OrderItem struct {
	ID            int64
	OrderID       OrderID
	ProductID     ProductID
	ProductName   string
	Quantity      int32
	UnitPriceMinor Minor
	DiscountBP    BasisPoints
}

type OrderWithItems struct {
	Order     Order
	Customer  Customer   // only ID, FirstName, LastName, Email populated; others zero by contract
	Items     []OrderItem
}

type ProductDetail struct { // R3: 40 columns
	ProductID ProductID
	SKU, Name string
	CategoryID int64
	VendorID   VendorID
	PriceMinor Minor
	WeightMg   *int64
	Status     int16
	Description string
	Spec01 string; Spec02 string; /* … */ Spec08 string
	Spec09 *string; /* … */ Spec12 *string
	Spec13 int64; Spec14 int64; Spec15 bool; Spec16 time.Time
	CreatedAt, UpdatedAt time.Time
	// … exactly 40 scanned columns; full list in internal/domain/product.go
}

type ProductTags struct { // R5
	ProductID  ProductID
	Tags       []string        // TEXT[]
	Attributes json.RawMessage // JSONB — never unmarshalled inside the timed window
}

type CustomerProfile struct { // R4: 16 cols, 12 nullable
	CustomerID CustomerID
	Locale     string
	Timezone   string
	MarketingOptIn bool
	Nickname, Company, JobTitle, Street2, Region, Postcode,
	  ReferralCode, Notes, ExternalRef, TaxID *string
	LastSeenAt, VerifiedAt *time.Time
}

type LedgerEntry struct { // N1
	ID        int64
	OrderID   OrderID
	AmountText string // NUMERIC(18,4) scanned as text — see §E, N1
	FxRateText string // NUMERIC(12,8)
	PostedAt  time.Time
}

type VendorRevenueRow struct {
	VendorID     VendorID
	VendorName   string
	OrderCount   int64
	ItemsSold    int64
	RevenueMinor Minor
}

type NewOrder struct {
	CustomerID CustomerID
	Status     OrderStatus
	SubtotalMinor, TaxMinor, ShippingMinor, TotalMinor Minor
	Currency   string
	PlacedAt   time.Time
}
type NewOrderItem struct {
	OrderID OrderID; ProductID ProductID
	Quantity int32; UnitPriceMinor Minor; DiscountBP BasisPoints
}
type FulfilRequest struct {
	OrderID OrderID; ProductID ProductID; WarehouseID int16; Quantity int32
	Items   []NewOrderItem // 3
}
type FulfilResult struct {
	OrderID OrderID; RemainingQty int32; ItemsInserted int64
}
```

### B.3 The interface — `internal/store/store.go`

```go
package store

import (
	"context"
	"time"
	"github.com/srkyaganti/db-lt/internal/domain"
)

// Store is implemented once per variant. Every method returns fully-materialised
// domain values; the benchmark clock brackets exactly one method call.
type Store interface {
	Name() string // "gorm-builder"

	GetCustomer(ctx context.Context, id domain.CustomerID) (domain.Customer, error)                                  // R1
	ListOrdersByCustomer(ctx context.Context, id domain.CustomerID, limit, offset int32) ([]domain.Order, error)     // R2
	GetProductDetail(ctx context.Context, id domain.ProductID) (domain.ProductDetail, error)                         // R3
	GetCustomerProfile(ctx context.Context, id domain.CustomerID) (domain.CustomerProfile, error)                    // R4
	GetProductTags(ctx context.Context, id domain.ProductID) (domain.ProductTags, error)                             // R5
	GetOrderWithItems(ctx context.Context, id domain.OrderID) (domain.OrderWithItems, error)                         // R6
	VendorRevenue(ctx context.Context, since time.Time, limit int32) ([]domain.VendorRevenueRow, error)              // A1
	CreateOrder(ctx context.Context, in domain.NewOrder) (domain.OrderID, error)                                     // W1
	CreateOrderItems(ctx context.Context, in []domain.NewOrderItem) (int64, error)                                   // W2
	FulfilOrder(ctx context.Context, in domain.FulfilRequest) (domain.FulfilResult, error)                           // T1
	ListLedger(ctx context.Context, orderID domain.OrderID, limit int32) ([]domain.LedgerEntry, error)               // N1
	Ping(ctx context.Context) error                                                                                  // Z1

	PoolProbe(ctx context.Context) (PoolSnapshot, error)
	Close() error
}

// Sentinels. No variant may compare error strings.
var (
	ErrNotFound = errors.New("db-lt: not found")
	ErrConflict = errors.New("db-lt: unique violation")
)

// MapErr is written once and called by all seven. internal/store/errmap.go
func MapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows),
	     errors.Is(err, sql.ErrNoRows),
	     errors.Is(err, gorm.ErrRecordNotFound):
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return err
}
```

`MapErr` covers all seven because all seven sit on pgx: bun and sqlx surface `sql.ErrNoRows`, GORM surfaces `gorm.ErrRecordNotFound`, pgx surfaces `pgx.ErrNoRows`, and *every* variant surfaces `*pgconn.PgError` for server errors. That last property is worth one sentence in the post: because the wire layer is shared, constraint-violation handling is identical across all seven, which removes a whole class of confound.

Variant constructor signature, identical for all seven, registered in `internal/variants/registry.go`:

```go
type Factory func(ctx context.Context, cfg Config) (store.Store, error)

type Config struct {
	DSN         string
	AppName     string        // "db-lt/<variant>/<run-id>" → pg_stat_activity filter
	Pool        pool.Spec     // §D — identical for every variant
	Instrument  *opcount.Registry // nil during the clean pass
	SQLCanon    sqlcanon.Mode // Canon | BuilderSQL — only gorm-raw honours BuilderSQL
}

var Registry = map[string]Factory{
	"pgx-raw": pgxraw.New, "sqlc-pgxpool": sqlcpgx.New, "sqlc-stdlib": sqlcstd.New,
	"sqlx-stdlib": sqlxstd.New, "gorm-raw": gormraw.New, "gorm-builder": gormbuilder.New,
	"bun": bunv.New,
}
```

### B.4 How four tag dialects land on one set of domain structs

| Artifact | Path | Tags | Used by |
|---|---|---|---|
| Domain structs | `internal/domain/*.go` | **none** | the interface, the golden serialiser, the report |
| Shared tagged models | `internal/model/*.go` | `gorm:"column:…"` **and** `db:"…"` on the same fields, plus `func (X) TableName() string` | `gorm-builder`, `gorm-raw`, `sqlx-stdlib` |
| bun models | `variants/bun/model.go` | `bun:"table:…"` + embedded `bun.BaseModel` | `bun` |
| sqlc row structs | `internal/gen/sqlcpgx/`, `internal/gen/sqlcstd/` | generated | `sqlc-pgxpool`, `sqlc-stdlib` |
| none | — | — | `pgx-raw` (scans into local variables) |

GORM and sqlx tolerate each other's tags, so three variants share one model package. bun cannot join them: `bun.BaseModel` is a zero-field embedded struct that GORM's schema parser rejects. That is bun's own requirement and it gets its own file — three lines of justification in `docs/METHODOLOGY.md`, not a fairness problem, because tag parsing happens once at schema-cache warm and never in the timed window (GORM `schema.Parse` caches by `reflect.Type`; sqlx `reflectx.Mapper` caches; bun caches).

**Drift is prevented by a reflection test**, `internal/model/parity_test.go`:

```go
func TestModelParity(t *testing.T) {
	pairs := []struct{ domain, model any }{
		{domain.Customer{}, model.Customer{}},
		{domain.Customer{}, bunmodel.Customer{}},
		// … every domain type × every mapping type
	}
	// For each pair: the mapping type's exported fields, excluding
	// association fields (slice/struct of another mapping type) and
	// bun.BaseModel, must equal the domain type's fields in NAME, ORDER,
	// and underlying kind. Fails CI on any drift.
}
```

This is the answer to "one set of domain structs without duplicating them per variant": there is exactly one canonical declaration, N mapping declarations that are each a library's mandatory artifact rather than a copy, and one test that pins them together. Adding a column touches `internal/domain`, `internal/model`, `variants/bun/model.go`, `sql/schema.sql`, and the golden — and the parity test fails until all of them agree.

### B.5 Where a variant *would* pay a tax, and what is done about it

| Would-be tax | Who pays | Resolution |
|---|---|---|
| `pgtype.Numeric` ↔ `float64` | sqlc-pgxpool only | eliminated: no `NUMERIC` in any shared suite (§0). Isolated in N1, where **every** variant scans `NUMERIC` as text |
| `pgtype.Text` ↔ `string` | sqlc (both) | eliminated: `sqlc.yaml` `emit_pointers_for_null_types: true` for the pgx output, and per-column `overrides: {nullable: true, go_type: "*string"}` for the `database/sql` output. Both emit `*string`. **This is the single most important config line in the repo** — without it, subtraction #1 measures pgtype vs `sql.NullString` and the thesis collapses |
| `pgtype.Timestamptz` ↔ `time.Time` | sqlc-pgxpool | same mechanism: `go_type: "time.Time"` / `"*time.Time"` |
| `int32` → `int64` narrowing | the two pgxpool variants | eliminated: all IDs are `BIGINT` |
| `TEXT[]` decode | the five `database/sql` variants | **not** eliminated — quarantined to R5 and reported as the finding "`database/sql` has no native array type; five of seven variants parse the Postgres array literal in Go." Labelled, not hidden |
| JSONB unmarshal | nobody | `domain.ProductTags.Attributes` is `json.RawMessage`. All seven receive `[]byte` and copy it. Canonicalisation for the golden happens outside the clock |
| Named-type scan | nobody | verified natively supported by all seven; a table-driven test `TestNamedTypeScanAllVariants` proves it for `CustomerID`, `Minor`, `OrderStatus` on every variant before any suite runs |

---

## C. The seven variants

Versions below are the floor at design time. `go.mod` is the authority; `env.json.library_versions` records what actually ran; CI runs `go mod tidy` with a diff check and no direct dependency may be marked `// indirect`.

Shared floor for all five `database/sql` variants — the `*sql.DB` is built **once** in `internal/pool/stdlib.go` and handed to each:

```go
// internal/pool/stdlib.go
func OpenStdlib(ctx context.Context, dsn, appName string, spec Spec) (*sql.DB, error) {
	cc, err := pgx.ParseConfig(dsn)
	cc.RuntimeParams["application_name"] = appName
	cc.DefaultQueryExecMode      = spec.ExecMode              // identical to the pgxpool side
	cc.StatementCacheCapacity    = spec.StatementCacheCapacity
	cc.DescriptionCacheCapacity  = spec.DescriptionCacheCapacity
	if spec.Tracer != nil { cc.Tracer = spec.Tracer }
	if spec.DialFunc != nil { cc.DialFunc = spec.DialFunc }
	name := stdlib.RegisterConnConfig(cc)
	db, err := sql.Open("pgx", name)
	db.SetMaxOpenConns(int(spec.MaxConns))
	db.SetMaxIdleConns(int(spec.MaxConns))   // == MaxOpenConns, see §D
	db.SetConnMaxLifetime(spec.MaxConnLifetime)
	db.SetConnMaxIdleTime(spec.MaxConnIdleTime)
	return db, err
}
```

### C.1 `pgx-raw` — the floor

- `github.com/jackc/pgx/v5 v5.9.2`, `pgxpool`.
- Construction: `pgxpool.NewWithConfig(ctx, cfgFromSpec(spec))`. No `AfterConnect` hook beyond the mandatory `SET application_name` (already in `RuntimeParams`).
- Idiomatic rule (binding, in `variants/pgx-raw/README.md`): only what the pgx README shows. `pool.QueryRow(ctx, q, args...).Scan(&f1,…,&fn)` for single rows; `pool.Query` + `for rows.Next()` + `rows.Scan` for multi-row. **Banned:** `rows.RawValues()`, `rows.Values()`, `pgx.CollectRows` with a custom `RowToStructByPos` (that is codegen-by-another-name and would flatter this variant relative to sqlc), `sync.Pool` of scan destinations, manual binary decode.
- SQL: the canon statements from `sql/<suite>.sql`, embedded with `//go:embed`.
- **Credited for:** binary parameter and result encoding, prepared-statement cache, zero `database/sql` indirection. **Charged for:** nothing the other variants aren't. It is the reference point and must therefore be *ordinary* pgx code, not fast pgx code.

### C.2 `sqlc-pgxpool`

- `sqlc v1.30.0` generator, `sql_package: "pgx/v5"`, output `internal/gen/sqlcpgx`. Runtime deps identical to C.1.
- Construction: `sqlcpgx.New(pool)` over the same `pgxpool.Pool` built by the same code path as `pgx-raw`.
- Store methods are thin: call the generated method, map its row struct into the domain struct with a composite literal.
- **Credited for:** compile-time-checked SQL, no reflection. **Charged for:** the params struct and row struct allocations, and the `Querier` interface indirection. Nothing else — and the design's job is to make (#2) come out near zero and then say so.

### C.3 `sqlc-stdlib`

- Second sqlc output from **the same `queries/*.sql`**, `sql_package: "database/sql"`, output `internal/gen/sqlcstd`. `sqlc.yaml` declares two `sql:` blocks over one `queries:` directory. This is what makes (#1) a one-variable change.
- Construction: `sqlcstd.New(db)` over the shared `*sql.DB` from `OpenStdlib`.
- Nullable overrides forced to `*string`/`*time.Time` (§B.5). Verified by a generated-code assertion test that reflects over `sqlcstd.Customer` and `sqlcpgx.Customer` and requires field-for-field type equality. If sqlc ever emits different types on the two sides, CI goes red before a number is produced.
- **Credited for:** the same generated scan code. **Charged for:** `database/sql`'s `driver.Value` round trip, `sql.Rows` locking, and `database/sql`'s pool.

### C.4 `sqlx-stdlib`

- `github.com/jmoiron/sqlx v1.4.0` over the shared `*sql.DB` via `sqlx.NewDb(db, "pgx")`.
- Idiomatic: `sqlx.GetContext(ctx, db, &m, q, args...)` for one row, `sqlx.SelectContext(ctx, db, &ms, q, args...)` for many. `db:` tags on `internal/model`. No `sqlx.Named`, no `StructScan` loops written by hand — the library's own convenience functions are the idiom and are what people actually run.
- R6 is the interesting case: sqlx has no association support, so the idiomatic sqlx solution is a **single flat join** returning order×items rows plus a hand-written grouping loop. That is what a competent sqlx user writes, and it makes sqlx the "one round trip, manual assembly" datapoint that sits between the generated side and GORM.
- **Credited for:** one round trip everywhere, minimal API. **Charged for:** `reflectx` per-field reflection on every scan, and (R6) hand-written grouping.

### C.5 `gorm-raw`

- `gorm.io/gorm v1.31.1`, `gorm.io/driver/postgres v1.6.0`, constructed as `gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{...})` over **the shared `*sql.DB`** — GORM never opens its own connection. This is what makes (#4) and (#7) legitimate.
- `&gorm.Config{Logger: logger.Discard, SkipDefaultTransaction: true, PrepareStmt: <ladder>, QueryFields: false}`. `SkipDefaultTransaction: true` is stated loudly: GORM wraps single writes in a transaction by default, and leaving it on would make W1 a 3-round-trip operation against everyone else's 1. Turning it off is the *charitable* configuration for GORM and the post says so.
- Every method: `db.WithContext(ctx).Raw(canonSQL, args...).Scan(&m)` (or `.Row().Scan(...)` where a single row and `Exec` for writes).
- Two SQL modes, selected by `Config.SQLCanon`:
  - `Canon` (default): the same `sql/<suite>.sql` text that `pgx-raw`, `sqlc-*` and `sqlx-stdlib` use.
  - `BuilderSQL`: the byte-exact statement **sequence** captured from `gorm-builder` at verify time and committed to `testdata/golden/sql/<suite>/gorm-builder.sql` (one statement per `-- stmt N` block, `$n` placeholders). A test asserts the committed file is exactly what the tracer sees when `gorm-builder` runs, so the two can never drift. Reported as a separate row, `gorm-raw[builder-sql]`, run only on R1, R2, R3, R6, A1, W1.
- **Credited for:** nothing GORM-specific; it is deliberately GORM in its cheapest mode. **Charged for:** the `*gorm.Statement` allocation, the callback chain, and `ScanRows` reflection — all of which `.Raw()` does *not* avoid. **The label in every table is "GORM, scan only" — never "GORM baseline."**

### C.6 `gorm-builder` — GORM as a GORM user writes it

Same construction as C.5. This is the variant the reference repo got wrong, so the per-suite call is specified exactly:

| Suite | Call | Emitted SQL vs canon |
|---|---|---|
| R1 | `db.WithContext(ctx).First(&m, id)` | differs: `SELECT * … ORDER BY "customers"."id" LIMIT 1` |
| R2 | `db.WithContext(ctx).Where("customer_id = ?", id).Order("placed_at DESC, id DESC").Limit(l).Offset(o).Find(&ms)` | differs: `SELECT *` |
| R3 | `db.WithContext(ctx).First(&m, "product_id = ?", id)` | differs: `SELECT *` + `ORDER BY` |
| R4 | `db.WithContext(ctx).First(&m, "customer_id = ?", id)` | differs |
| R5 | `db.WithContext(ctx).Select("product_id","tags","attributes").First(&m, "product_id = ?", id)` | differs (`ORDER BY` only) |
| **R6** | `db.WithContext(ctx).Preload("Customer").Preload("Items", func(d *gorm.DB) *gorm.DB { return d.Order("order_items.id") }).Preload("Items.Product").First(&o, id)` | **differs: 4 statements vs 1** |
| A1 | `db.WithContext(ctx).Model(&model.Vendor{}).Select("vendors.id, vendors.name, count(distinct o.id), sum(oi.quantity), sum(...)").Joins(...).Where("o.placed_at >= ?", since).Group("vendors.id, vendors.name").Order("revenue_minor DESC, vendors.id ASC").Limit(l).Scan(&rows)` | **identical normalised text** (verified by the tracer) |
| W1 | `db.WithContext(ctx).Create(&m)` | differs: `RETURNING "id"` shape |
| W2 | `db.WithContext(ctx).CreateInBatches(items, 50)` | one multi-VALUES INSERT — differs from the v0 loop, matches v3 |
| T1 | `db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { … Clauses(clause.Locking{Strength:"UPDATE"}).First(&inv, …); tx.Model(&inv).Update(…); tx.Create(&order); tx.Create(&items) })` | same statement set, GORM's text |
| N1 | `db.WithContext(ctx).Where("order_id = ?", id).Limit(l).Find(&ms)` | differs (`SELECT *`) |
| Z1 | `sqlDB.PingContext(ctx)` — GORM has no ping; documented exception | identical |

`.Raw()` appears **zero times** in `variants/gorm-builder/`. Enforced: `TestGormBuilderHasNoRaw` walks the package AST and fails on any `Raw` or `Exec` selector on a `*gorm.DB`.

- **Credited for:** `Preload` correctly ordered, `SkipDefaultTransaction`, `CreateInBatches`, `PrepareStmt` at the ladder rungs where it applies, `logger.Discard`, association tags that let GORM take its fast paths. This variant is configured to *win*, and the post says that explicitly.
- **Charged for:** clause construction, schema-cache lookups, `Statement` allocation, reflection scan, Preload's extra round trips, and `SELECT *` wire bytes. Rows 5 and 6 of the subtraction table split these into "GORM's Go code" and "GORM's SQL."

### C.7 `bun`

- `github.com/uptrace/bun v1.2.15` + `bun/dialect/pgdialect`, constructed as `bun.NewDB(sqlDB, pgdialect.New())` over **the shared `*sql.DB`**. `bun/driver/pgdriver` is banned — it is a second wire implementation and would make (#7) and (#8) uninterpretable. Stated in `variants/bun/README.md`.
- Idiomatic: `db.NewSelect().Model(&m).Where("id = ?", id).Scan(ctx)`; R6 uses `.Relation("Customer").Relation("Items", func(q *bun.SelectQuery) *bun.SelectQuery { return q.Order("order_items.id") }).Relation("Items.Product")`; W2 uses `db.NewInsert().Model(&items).Exec(ctx)` (bun bulk-inserts a slice as one multi-VALUES); T1 uses `db.RunInTx`.
- No bun query hook is installed (the pgx tracer already sees everything, §F) — installing one would charge bun for instrumentation the others don't pay.
- **Credited for:** its own struct cache, bulk insert, relation support. **Charged for:** builder construction and reflection scan. bun exists in the set to stop the post being "GORM is slow": if bun's builder is materially cheaper than GORM's on identical SQL, the finding is about GORM's implementation, not about ORMs.

---

## D. Pool pinning

### D.1 The canonical spec — `internal/pool/spec.go`

```go
package pool

type Spec struct {
	MaxConns                 int32         // 16
	MinConns                 int32         // 16  — deliberately == MaxConns
	MaxConnLifetime          time.Duration // 4h
	MaxConnLifetimeJitter    time.Duration // 0   — jitter would desynchronise the two pools
	MaxConnIdleTime          time.Duration // 4h
	HealthCheckPeriod        time.Duration // 1h  — longer than any run
	ExecMode                 pgx.QueryExecMode        // ladder-dependent, see below
	StatementCacheCapacity   int           // 512
	DescriptionCacheCapacity int           // 512
	GormPrepareStmt          bool          // ladder-dependent
	Workers                  int           // 16 (== MaxConns) default; 64 in the oversubscribed sub-run
}

func Default() Spec { /* the table above */ }
```

Values, and why:

| Knob | Value | Why |
|---|---|---|
| `MaxConns` / `SetMaxOpenConns` | 16 | equals `Workers` in the default configuration, so no operation ever queues for a connection and the measurement is driver CPU, not pool scheduling |
| `MinConns` / `SetMaxIdleConns` | 16 | **equal to max on both sides — this is the trick, see D.2** |
| `MaxConnLifetime` / `SetConnMaxLifetime` | 4 h | longer than any run; nothing recycles mid-measurement |
| `MaxConnIdleTime` / `SetConnMaxIdleTime` | 4 h | same |
| `HealthCheckPeriod` | 1 h | pgxpool's background reaper never fires during a run; `database/sql` has no equivalent, so the only way to make them equivalent is to make pgxpool's never run |
| `ExecMode` | `QueryExecModeCacheStatement` (v2+), `QueryExecModeDescribeExec` (v0/v1) | the single knob that makes prepared-statement behaviour identical on both sides |
| `StatementCacheCapacity` | 512 | > the total distinct statements in the suite set (≈ 30), so no eviction ever occurs; asserted at end of run |
| `GormPrepareStmt` | false at v0/v1, true at v2 | GORM's own `*sql.Stmt` cache is a *different* mechanism from pgx's per-connection cache; both are pinned and the distinction is documented |

### D.2 Proving `pgxpool.MinConns` ≡ `database/sql.MaxIdleConns`

They are genuinely different: `MinConns` is a floor maintained by a background goroutine that *opens* connections; `MaxIdleConns` is a ceiling on how many returned connections are *retained* rather than closed. They cannot be made semantically identical. What can be made identical is the **observable behaviour over the run**, and that is what the design does:

> Set `MinConns = MaxConns = MaxIdleConns = MaxOpenConns = N`, set both lifetime knobs longer than the run, disable pgxpool's health-check cadence, and pre-fill the pool during warm-up. Then **neither pool can open or close a connection at any point during the measured window**. Both are a fixed set of N permanently-established backends. The semantic difference between a floor and a ceiling is unobservable when the floor equals the ceiling equals the cap and nothing ever churns.

This is the sentence that answers the HN comment, and it is verified rather than asserted (D.3, D.4).

### D.3 Startup assertion — `internal/pool/assert.go`

Every variant implements:

```go
type PoolSnapshot struct {
	Variant       string
	Impl          string // "pgxpool" | "database/sql"
	// declared, read back from the library, never from our own Spec
	MaxOpen, MinIdle, MaxIdle   int32
	MaxLifetimeNS, MaxIdleTimeNS, HealthCheckNS int64
	ExecMode, StatementCacheCap string
	// observed, client side
	TotalConns, IdleConns, AcquiredConns int32
	// observed, server side — the library-independent proof
	ServerBackends int32
	BackendPIDs    []int32 // sorted
	NewConnsSinceLastProbe int64
}
```

`PoolProbe` reads the declared values back out of the library (`pgxpool.Pool.Config()`, `sql.DB.Stats()` plus the values we set — `database/sql` does not expose them, so `OpenStdlib` returns them alongside the handle and the variant carries them; a test asserts the carried values are what was passed) and then issues, on the variant's own pool:

```sql
SELECT count(*)::int, coalesce(array_agg(pid ORDER BY pid), '{}')::int[]
FROM pg_stat_activity
WHERE datname = current_database()
  AND backend_type = 'client backend'
  AND application_name = $1;   -- 'db-lt/<variant>/<run-id>'
```

`pool.Assert(got PoolSnapshot, want Spec) error` fails — hard, `os.Exit(2)`, before any timing — if:

1. any declared value differs from `want`;
2. `ServerBackends != want.MaxConns` after warm-up;
3. `ExecMode`/`StatementCacheCap` differ from `want`;
4. `Impl == "database/sql"` and `MaxIdle != MaxOpen`.

Re-probed **after** every suite. If `BackendPIDs` is not set-identical to the post-warm-up snapshot, the run is marked `pool_churned: true` and the whole variant's results are written with that flag and excluded from every published subtraction. A reconnect mid-run is exactly the §14.2 failure this repo exists to expose; it must never be able to happen silently *inside* this repo.

Also asserted at end of run, via the tracer's own counter: `stdlib`/`pgxpool` dial count == `MaxConns`. Any dial after warm-up is a hard failure.

### D.4 Recorded artifacts

- `results/<run-id>/pool/<variant>.json` — the post-warm-up and post-run snapshots, plus a diff.
- Every `samples/<variant>-<suite>.json` carries an inline `"pool": {...}` block with `max_open`, `min_idle`, `exec_mode`, `server_backends`, `pool_churned`, `acquire_wait_p99_ns` (pgxpool: `Stat().AcquireDuration()`; `database/sql`: `Stats().WaitDuration` differenced — labelled as *cumulative mean*, not p99, because `database/sql` does not expose a distribution; the field is named `acquire_wait_ns_note` to prevent §14.18).
- The report's first table, before any latency number, is the pool-equivalence table: seven rows, one column per knob, all identical, plus the `ServerBackends` column. That table is the proof and it goes in the README.

### D.5 The oversubscribed sub-run

`Workers=64, MaxConns=16`, run only on R1 and R6, only in the instrumented pass, labelled `<variant>@oversub`. This is where pgxpool's `puddle` semaphore and `database/sql`'s `connRequest` channel genuinely diverge, and where `/sync/mutex/wait/total:seconds` (§8) becomes the story. It is a separate labelled configuration, never mixed into the headline table. Cost: 2 suites × 7 variants × 10 reps × 6 s ≈ 14 min.

---

## E. The workload

### E.1 Suite table

Cardinality is per operation. "SQL identical?" is the *design intent*; the published value is derived from `testdata/golden/sql/` (§G.6), not from this table.

| ID | Name | Measures | Rows × cols | SQL identical across variants? | Guards against |
|---|---|---|---|---|---|
| **Z1** | `ping` | RTT floor + per-call fixed overhead | 1×1 | yes (`SELECT 1`) | attributing network to the library (§A.2 #12) |
| **R1** | `point_read_customer` | minimal per-op cost: one round trip, one narrow row | 1×9 | **no** for `gorm-builder` (`SELECT *` + `ORDER BY pk LIMIT 1`) and `bun`; yes for the other five | §14.2 (pool defaults dominate this suite if unpinned) |
| **R2** | `list_orders` | per-row scan cost amortised over a realistic page | 20×11 | **no** for `gorm-builder`/`bun` (`SELECT *`); yes otherwise | reading a 1-row suite as if it generalised |
| **R3** | `wide_row_read` | **per-column** scan/reflection cost | 1×40 | as R2 | R1 alone would understate reflection; R3−R1 gives cost-per-column, which is the number that generalises |
| **R4** | `nullable_heavy_read` | NULL-handling paths; 12 of 16 columns nullable, exactly 50 % NULL by seed construction | 1×16 | as R2 | §14.4 — `*string` vs `sql.NullString` vs `pgtype.Text` is the classic hidden tax; here it is the subject |
| **R5** | `array_jsonb_read` | `TEXT[]` + `JSONB` decode | 1×3 (tags: exactly 6 elements; attributes: 512 B canonical JSONB) | SQL yes, **decode path deliberately differs** | §14 framing: the two pgxpool variants get binary array decode, the five `database/sql` variants parse the array literal. Stated as the finding, quarantined to this suite |
| **R6** | `nested_one_to_many` | **the headline.** Order + customer + 4 items + product names | 1 order, 1 customer, 4 items | **deliberately no** — this is the point | the reference repo's exact failure: it used `.Raw()` on both sides and measured nothing |
| **A1** | `agg_vendor_revenue` | server-CPU-dominated work; client overhead as a fraction | 25×5 | **yes for all seven**, including `gorm-builder` via the query builder | proves the client-overhead story inverts when the server does real work — the "negative result" §15 asks for |
| **W1** | `write_single_order` | one INSERT … RETURNING | 1 row in, 1 col out | **no** for `gorm-builder`/`bun` (RETURNING shape) | GORM's default transaction wrapper — disabled and stated |
| **W2** | `write_batch_items` | batched insert | 50 rows | **deliberately no** — this is ladder rung v3 | measuring a loop against a batch and calling it a library difference |
| **T1** | `txn_fulfil` | transaction plumbing + round trips | 6 statements | yes (statement set); text differs for builders | GORM's `SkipDefaultTransaction`, and `database/sql` conn pinning under `*sql.Tx` |
| **N1** | `numeric_decode` | `NUMERIC` wire decode, scanned as text by all seven | 100×5 | yes | the quarantined §14.4 case; answers "you removed NUMERIC to make it easy" |

R6, expanded, because it carries the post:

| Variant | Statements | Shape |
|---|---|---|
| `pgx-raw`, `sqlc-pgxpool`, `sqlc-stdlib`, `gorm-raw` (canon) | **1** | `LEFT JOIN LATERAL (SELECT json_agg(… ORDER BY oi.id) FROM order_items oi JOIN products p …) items ON true` |
| `sqlx-stdlib` | **1** | flat `orders ⋈ customers ⋈ order_items ⋈ products` returning 4 rows; hand-written grouping loop |
| `gorm-builder` | **4** | `Preload("Customer")` + `Preload("Items")` + `Preload("Items.Product")` + the root `First` |
| `bun` | **4** | `Relation()` × 3 + root |
| `gorm-raw[builder-sql]` | **4** | the byte-exact four statements GORM emitted, executed via `.Raw()` |

`gorm-builder − gorm-raw[builder-sql]` = Preload's **assembly** cost (the `sync.Map` of foreign keys, the reflect-driven back-fill). `gorm-raw[builder-sql] − gorm-raw` = the cost of **4 round trips instead of 1**. On Tier L those two are comparable; on Tier C the second should swallow the first by an order of magnitude. That contrast is the post.

### E.2 Parameterisation and key selection

`internal/workload/keys.go` loads keys from the database at startup — never hardcoded (§14.20):

```go
type Keys struct {
	CustomerIDs []domain.CustomerID // all 200 000, shuffled with the run seed
	ProductIDs  []domain.ProductID
	OrderIDs    []domain.OrderID    // orders with exactly 4 items (all of them, by seed construction)
	LedgerOrderIDs []domain.OrderID
	Since       time.Time           // A1: max(placed_at) - 30d, derived
}
func LoadKeys(ctx context.Context, admin *pgxpool.Pool, seed uint64) (*Keys, error)
```

`LoadKeys` asserts every count against `testdata/fixture-manifest.json` (bench-scale variant: `manifest-bench.json`) and returns a hard error on mismatch. A shrunken seed cannot silently produce a faster benchmark.

Distribution: **uniform** over the full key space, per-worker. Stated: uniform maximises index-descent depth variance, but identically for all seven, so it cancels in every subtraction; and the whole set is buffer-resident so it is not an IO experiment.

RNG (§14.3): `rand.New(rand.NewPCG(seed, uint64(workerID)))` from `math/rand/v2`, one per worker, never shared, `seed` and per-worker stream index recorded in `env.json`.

Suite argument preparation is outside the clock and allocation-free after the first op:

```go
// internal/workload/suite.go
type Args struct {
	I0, I1, I2 int64
	S0         string
	T0         time.Time
	Order      domain.NewOrder
	Items      []domain.NewOrderItem // per-worker, cap 50, re-sliced not reallocated
	Fulfil     domain.FulfilRequest
}

type Suite struct {
	ID      string          // "R6"
	Name    string          // "nested_one_to_many"
	Kind    Kind            // Read | Write | Txn
	Prepare func(r *rand.Rand, k *Keys, a *Args)              // OUTSIDE the clock
	Invoke  func(ctx context.Context, s store.Store, a *Args) error  // the clock brackets exactly this
	Verify  func(ctx context.Context, s store.Store, a *Args, w *golden.Writer) error
	MinSamples int  // 1000 floor per §7
}
```

### E.3 Counts, duration, budget

Per (variant, suite, rep): run for a fixed **wall-clock window** rather than a fixed op count, so a slow variant is not given a longer run. Window = 20 s on Tier L, **6 s on Tier C**. `REPS=10` on both tiers, each rep a fresh process (§7).

| Suite | Workers | Est. op cost Tier L / Tier C | Samples per rep, Tier C |
|---|---|---|---|
| Z1 | 16 | 25 µs / 380 µs | 250 000 |
| R1 | 16 | 40–90 µs / 420 µs | 225 000 |
| R2 | 16 | 90–200 µs / 500 µs | 190 000 |
| R3 | 16 | 110–350 µs / 540 µs | 175 000 |
| R4 | 16 | 60–160 µs / 450 µs | 210 000 |
| R5 | 16 | 70–180 µs / 470 µs | 200 000 |
| R6 | 16 | 150 µs (1-stmt) – 900 µs (4-stmt) / 500 µs – 1.9 ms | 50 000–190 000 |
| A1 | 4 | 8–14 ms / 9–15 ms | 1 600–2 700 |
| W1 | 16 | 120 µs / 520 µs | 180 000 |
| W2 | 16 | 900 µs – 6 ms / 1.3–7 ms | 13 000–74 000 |
| T1 | 16 | 500 µs / 2.6 ms | 36 000 |
| N1 | 16 | 400 µs / 850 µs | 110 000 |

Every suite clears the 1 000-sample floor (§7) at every rep. A1 at 4 workers × 6 s clears it only just; A1's `MinSamples` is 1 500 and the runner extends A1's window until it is met, recording `window_extended_to_sec`.

Budget, Tier C: 12 suites × 7 variants × 10 reps × 6 s = 84 min of measurement. Plus 6 suites × 1 control variant (`gorm-raw[builder-sql]`) × 10 × 6 s = 6 min. Plus A/A (`pgx-raw-b`, 12 × 10 × 6 s = 12 min). Plus warm-up (all 16 conns × 200 ops per variant-rep, ~2 s each = 24 min) and inter-variant restore. **≈ 2 h 20 m.** Inside the 2–3 h budget. The oversubscribed sub-run and the instrumented pass run only on Tier L.

### E.4 Warm-up and state restoration (§7, §14.5, §14.6)

- Warm-up is **read-only** for every suite, including the write suites: warm-up always runs R1 and R3, never W* or T1.
- Warm-up runs `Workers` goroutines × 200 ops so **every** connection is established and every prepared statement cached on every backend before the clock starts (§14.6). Verified: `ServerBackends == MaxConns` and `StatementCacheCap` unevicted.
- Write suites target `orders_bench` / `order_items_bench`, seeded empty. Restoration between variants is `TRUNCATE orders_bench, order_items_bench RESTART IDENTITY` — deterministic, sub-second, no snapshot machinery.
- T1 mutates `inventory.quantity`. `inventory` carries a `quantity_seed INT NOT NULL` shadow column; restoration is `UPDATE inventory SET quantity = quantity_seed WHERE quantity <> quantity_seed`. Recorded per variant as `restored: true, rows_restored: N`.
- `ANALYZE` on the four touched tables after every restore, so no variant inherits a different plan from the previous variant's statistics drift. Recorded.
- Variant order is **round-robin across reps**, not blocked: rep 1 runs the seven variants in registry order, rep 2 in rotated order, etc. This removes ordering as a hidden variable even if restoration is imperfect. The permutation is derived from the seed and recorded.

---

## F. The statement counter

### F.1 The insight that makes it work for all seven

All seven variants speak Postgres through `pgx/v5`. Therefore **one instrumentation point below every library sees all seven identically**, with no per-library hook and no per-library instrumentation cost asymmetry. Two layers are tapped:

| Layer | Mechanism | Gives |
|---|---|---|
| `pgx.QueryTracer` on `pgx.ConnConfig.Tracer` (installed on both the `pgxpool` config and the `stdlib.RegisterConnConfig` config) | `TraceQueryStart/End`, `TraceBatchStart/End`, `TracePrepareStart/End`, `TraceConnectStart/End` | **statements**, normalised SQL text, rows returned, per-statement attribution to a logical op |
| `pgconn.Config.DialFunc` returning a `*countingConn` wrapping `net.Conn` | two atomics per `Read`/`Write` | **round trips** (= write-syscall count, i.e. flushes to the server), **bytes sent**, **bytes received** |

The `DialFunc` tap is the right mechanism for round trips because `pgx` counts a cached prepared statement as one flush (Bind/Execute/Sync) and an uncached one as two (Parse/Describe/Sync then Bind/Execute/Sync) — a `QueryTracer` cannot see that distinction, and the distinction is precisely what ladder rung `v2` buys. It also makes `bytes_sent_per_op` free, which turns "`SELECT *` costs you wire bytes" from a claim into a measurement.

### F.2 The abstraction — `internal/opcount/`

```go
package opcount

type Delta struct {
	Statements   int64 `json:"statements"`
	RoundTrips   int64 `json:"round_trips"`
	BytesSent    int64 `json:"bytes_sent"`
	BytesRecv    int64 `json:"bytes_recv"`
	RowsReturned int64 `json:"rows_returned"`
	Prepares     int64 `json:"prepares"`
}

// Op accumulates one logical operation. Allocated once per worker and reset,
// never per op — the instrumented pass must not add allocation noise.
type Op struct{ d Delta }
func (o *Op) Reset()
func (o *Op) Delta() Delta

type ctxKey struct{}
func With(ctx context.Context, o *Op) context.Context
func from(ctx context.Context) *Op   // nil-safe: no Op in ctx → all adds are no-ops

// Registry owns the tracer, the dial func, and the conn→counters map.
type Registry struct{ /* … */ }
func NewRegistry() *Registry
func (r *Registry) Tracer() pgx.QueryTracer
func (r *Registry) DialFunc() func(context.Context, string, string) (net.Conn, error)
func (r *Registry) GormPlugin() gorm.Plugin  // labelling only, see F.4
```

Attribution of socket bytes to a logical op:

1. `DialFunc` creates a `*connCounters{sent, recv, flushes atomic.Int64}` and registers it in a `sync.Map` keyed by the new socket's `LocalAddr().String()` (unique per TCP/unix socket pair).
2. The tracer's `TraceConnectEnd` receives the `*pgx.Conn`; it reads `conn.PgConn().Conn().LocalAddr().String()`, looks up the counters, and stores them in `map[*pgx.Conn]*connCounters` (written once per connection at warm-up, read-only thereafter — no lock in the hot path).
3. `TraceQueryStart(ctx, conn, …)` snapshots that conn's three counters into the `*Op` from `ctx`; `TraceQueryEnd` diffs and adds. `Statements++`, `RowsReturned += data.CommandTag.RowsAffected()` for writes / a counted `rows.Next()` for reads (the tracer's `TraceQueryEnd` fires after `rows.Close()`, so `CommandTag` carries the row count for `SELECT` too).

The runner:

```go
op := &opcount.Op{}                    // per worker, allocated once
opCtx := opcount.With(ctx, op)         // per worker, built once
// per operation:
op.Reset()
t0 := nanotime(); err := suite.Invoke(opCtx, s, a); t1 := nanotime()
d := op.Delta()   // 6 int64 loads
```

Because the `*Op` lives in the context and every library propagates the context down to `pgx` — GORM through `tx.Statement.Context` (Preload's cloned sessions inherit it), sqlx and sqlc through `database/sql`'s `ctx` parameter, bun through its own — **Preload's three extra statements land in the same `*Op` as the root query.** That is the mechanism that makes "you can see Preload's N+1 in the data" true.

### F.3 First-class metric, not a debug log

`samples/<variant>-<suite>.json` from the **instrumented** pass carries:

```json
"instrumented": true,
"statements_per_op":  4.0,
"round_trips_per_op": 4.0,
"bytes_sent_per_op":  318,
"bytes_recv_per_op":  2914,
"rows_returned_per_op": 7.0,
"prepares_per_op": 0.0,
"opcount_histogram": {"1": 0, "4": 190231}
```

and the clean pass carries `"instrumented": false` with every one of those fields **absent** (not zero — §14.7's cousin: a zero is a claim, an absent field is a fact). `statements_per_op` is a column in the headline README table, next to p50 and p99, for every suite. The `opcount_histogram` exists so that a variant with a *variable* statement count (none, by design) would be caught.

### F.4 The GORM callback — labelling and cross-validation

`Registry.GormPlugin()` registers `Query`, `Row`, `Raw`, `Create`, `Update` and `gorm:preload` callbacks that, on each fire, increment a *separate* per-`Op` label counter tagged with the GORM callback name. Its job is not counting:

- **Labelling.** The report can state "R6's statements 2–4 are attributed to `gorm:preload`," which is what turns the chart caption into an explanation.
- **Cross-validation.** After each instrumented suite, assert `sum(gorm label counts) == tracer.Statements` for the two GORM variants. A mismatch means GORM emitted a statement on a context we did not thread, i.e. our attribution has a hole. Hard failure.

The plugin is installed **only** in the instrumented pass and **only** on the two GORM variants; since it never contributes to a published statement count, it cannot bias a comparison. Stated in `docs/METHODOLOGY.md`.

### F.5 Cross-check against `pg_stat_statements`

Two database roles: `bench_ops` (used by every variant pool) and `bench_admin` (used by the harness's own bookkeeping connection — key loading, pool probes, restoration, `pg_stat_statements` reads). `pg_stat_statements` has no `application_name` but does have `userid`, so the harness's own queries are filterable.

Per (variant, suite) in the instrumented pass:

```sql
-- before
SELECT pg_stat_statements_reset(userid => 'bench_ops'::regrole);
-- after
SELECT sum(calls)::bigint, sum(rows)::bigint, count(*)::int
FROM pg_stat_statements WHERE userid = 'bench_ops'::regrole;
```

Assertions, tolerance **zero**:

- `sum(calls) == tracer.Statements` (total, not per-op).
- `sum(rows)  == tracer.RowsReturned`.
- `count(*)` (distinct normalised statements) == the number of distinct statements the tracer saw for that variant+suite. This is the one that catches a variant accidentally emitting non-parameterised SQL with literals inlined — which would produce thousands of distinct `queryid`s and would also invalidate the statement cache. It has bitten real benchmarks.

Failure writes `opcount_crosscheck: "FAIL: tracer=190231 pgss=190235 delta=4"` into the result file and marks the suite `trusted: false`; `make report` refuses to publish a `statements_per_op` from an untrusted suite. Note `pg_stat_statements.max` must exceed the distinct-statement count (set to 5 000 in the parameter group) and `pg_stat_statements.track = 'all'` so statements inside T1's transaction are counted; both recorded in `env.json`.

`pg_stat_statements` is also the source of `server_total_exec_time_ms` per suite, which lets the report separate "time the server spent" from "time the client spent," and is what makes A1's inversion legible.

---

## G. The correctness gate

### G.1 The golden artifact, and why Postgres is the oracle

`testdata/golden/<suite>.jsonl` — one canonical JSON line per fixture case, uncompressed and committed (total ≈ 3 MB across 12 suites, diffable in a PR).

Generated by `cmd/goldengen`, which is **not** one of the seven variants. For each fixture case it runs

```sql
SELECT to_jsonb(t) FROM ( <the canon query> ) t
```

over a bare `pgconn`, receives the JSONB text, and passes it through the canonicaliser. **Postgres serialises; Go only canonicalises.** No Go driver is the oracle, so no variant is privileged, and the answer to "how do you know the golden is right?" is "the database wrote it."

`cmd/goldengen` is ~200 lines, has no dependency on `internal/store`, `internal/model` or any variant package, and CI enforces that with an import-graph test.

### G.2 Canonicalisation rules

Applied by `internal/golden/canon.go`, both to the oracle's output and to each variant's output. Hand-written emitter over the domain structs; **`encoding/json` on a `map` is banned** (key order, HTML escaping, float formatting all vary).

| Type | Rule |
|---|---|
| field order | declaration order of the domain struct, emitted by a generated `AppendCanonical(dst []byte) []byte` method per domain type (`go:generate`, committed) |
| all integers, IDs, `Minor`, `BasisPoints`, enums | base-10, no separators, no quotes. Money is integer minor units, so **there is no float in the golden at all** — this is the second payoff of the §0 money decision, and it removes an entire class of "your two variants disagree in the 15th digit" bug |
| `float64` | **absent from the domain model by construction.** A test asserts no domain type has a float field |
| `time.Time` | `.UTC().Format("2006-01-02T15:04:05.000000Z")` — fixed 6 fractional digits, Postgres's actual resolution. Never `RFC3339Nano` (it elides trailing zeros, so two equal timestamps can render differently) |
| `*T` nil | literal `null`. Never `""`, never `0`. This is why every nullable field is `*T` |
| `[]string` | JSON array in Postgres array order (Postgres preserves it); empty slice → `[]`, nil → `null`, and the two are distinguished |
| `json.RawMessage` | `jsoncanon.Canonicalize`: recursively sort object keys, compact, no HTML escaping, numbers re-emitted from their literal text |
| `string` | JSON-escaped with `\u` only for control characters; no `<`/`>`/`&` escaping |
| error cases | the whole line is `{"case":N,"err":"NOT_FOUND"}` or `"CONFLICT"` |
| line order | fixture case index, ascending. The fixture case list is committed and ordered |

### G.3 Eliminating ordering nondeterminism

Two mechanisms, both required:

1. **Syntactic.** Every canon query carries a total order terminating in a unique column: `ORDER BY o.placed_at DESC, o.id DESC`; `json_agg(… ORDER BY oi.id)`; A1's `ORDER BY revenue_minor DESC, v.id ASC`. GORM `Preload` is forced: `Preload("Items", func(d *gorm.DB) *gorm.DB { return d.Order("order_items.id") })`; bun likewise via `Relation(..., func(q *bun.SelectQuery) *bun.SelectQuery { return q.Order("order_items.id") })`.
2. **Empirical, and this is the gate.** `dblt golden stability` regenerates the entire golden three times with different planner settings applied per session:
   - `SET enable_seqscan=off; SET enable_hashagg=off;`
   - `SET work_mem='64kB'; SET max_parallel_workers_per_gather=0;`
   - `SET max_parallel_workers_per_gather=4; SET enable_indexscan=off;`

   All three must be byte-identical to the committed file. A query whose output order depends on the plan will differ under at least one of these, and the gate fails with the offending suite named. This catches what a syntactic lint cannot: a total order that is total only for the current statistics.

### G.4 "No rows" across four error vocabularies (§14.8)

- The interface contract is `store.ErrNotFound` / `store.ErrConflict`.
- Mapping is written **once**, in `store.MapErr` (§B.3), and every variant's every method returns `store.MapErr(err)`. The four sentinels are checked with `errors.Is`; the constraint code with `errors.As` on `*pgconn.PgError`.
- `TestNoStringErrorMatching` walks the AST of `variants/...` and `internal/store/...` and fails on any of: `err.Error() ==`, `err.Error() !=`, `strings.Contains(err.Error(),`, `strings.HasPrefix(err.Error(),`. This is a five-line test that makes the reference repo's `suites.go:113` defect structurally impossible.
- **The fixture contains deliberate misses.** 20 of R1's 500 cases, 10 of R3's, 10 of R6's use IDs guaranteed absent (negative IDs, since all sequences are positive). Their golden line is `{"case":N,"err":"NOT_FOUND"}`. A variant that returns `nil` error and a zero struct fails. A variant that returns a raw driver error fails.
- W1's fixture contains one duplicate-`sku` insert whose golden line is `{"case":N,"err":"CONFLICT"}`.
- `errors.Is(err, ErrNotFound)` is inside the timed window for all seven and costs the same for all seven (a slice of four pointer comparisons). Stated.

### G.5 Per-variant serialisation for comparison

`dblt verify --variant=<v>` runs every suite's fixture cases **serially, single worker, deterministic order**, and for each case calls `suite.Verify`, which invokes the same `Store` method the benchmark times and then writes the canonical line:

```go
// internal/golden/writer.go
type Writer struct{ w *bufio.Writer; buf []byte }
func (w *Writer) Case(n int, v interface{ AppendCanonical([]byte) []byte })
func (w *Writer) Err(n int, err error)   // maps to "NOT_FOUND"/"CONFLICT"/"UNEXPECTED:<type>"
```

Output: `testdata/out/<variant>.jsonl`. Comparison is `bytes.Equal` on the whole file; on mismatch the tool prints the first differing line number, both lines, and a `go-cmp` diff of the two parsed structs, so a failure is a five-second debug rather than an eyeball diff of 3 MB.

Crucially, `AppendCanonical` operates on the **domain** struct — so the gate proves the seven variants agree on the *interface's* output, which is exactly what the timed window produces. It does not compare each variant's internal model type; those are allowed to differ and the parity test (§B.4) constrains them separately.

### G.6 SQL identity capture — the framing gate

`dblt sqlcapture --all` runs every suite's first fixture case for every variant with the tracer on, and writes the normalised statement sequence to `testdata/golden/sql/<suite>/<variant>.sql`:

```
-- variant: gorm-builder  suite: R6  statements: 4
-- stmt 1
SELECT "orders"."id","orders"."customer_id",... FROM "orders" WHERE "orders"."id" = $1 ORDER BY "orders"."id" LIMIT $2
-- stmt 2
SELECT * FROM "customers" WHERE "customers"."id" = $1
...
```

These files are committed. `make verify` regenerates them and **fails if `git diff --exit-code testdata/golden/sql/` is non-empty**. Consequences:

- A library upgrade that silently changes the emitted SQL is caught before it changes a number.
- `gorm-raw[builder-sql]` reads its statements from this directory, so it can never drift from `gorm-builder`.
- `cmd/report-generator` computes the SQL-identity matrix from these files and emits `reports/sql-identity.md` plus a per-suite `sql_identical: true|false` column in the headline table. **The claim "the SQL is the same" is data in this repo, not prose.** That is the direct structural fix for the reference repo's framing failure, and it is the thing to point at when someone on HN says "you're comparing different queries."

### G.7 `make verify` flow

```make
verify: build fixture-up
	go test ./... -run 'TestModelParity'                    # §B.4 domain↔model fieldsets
	go test ./... -run 'TestNoStringErrorMatching'          # §14.8, AST walk
	go test ./... -run 'TestSqlcTypeParity'                 # sqlcpgx.X ≡ sqlcstd.X field types (§C.3)
	go test ./... -run 'TestGormBuilderHasNoRaw'            # §C.6, AST walk
	go test ./... -run 'TestNoFloatInDomain'                # §G.2
	go test ./... -run 'TestAllocMagnitudes'                # §14.1
	go test ./... -run 'TestNamedTypeScanAllVariants'       # §B.5
	go test -race ./...
	./bin/dblt golden gen --check                           # regenerate from Postgres, must match committed
	./bin/dblt golden stability                             # §G.3, 3 planner configurations
	./bin/dblt poolcheck --all                              # §D.3 on the verify DB
	@for v in $(VARIANTS) gorm-raw@builder-sql; do \
	   ./bin/dblt verify --variant=$$v || exit 1; \
	   cmp testdata/golden/all.jsonl testdata/out/$$v.jsonl || exit 1; \
	 done
	./bin/dblt sqlcapture --all
	git diff --exit-code testdata/golden/sql/                # §G.6
	@echo "verify: 8 implementations, one golden fixture, identical output"

bench: verify
	@test -z "$$(git status --porcelain)" || { echo "git dirty; refusing"; exit 1; }   # §5
	...
```

`fixture-up` loads `testdata/fixture.sql` into `dblt_verify` on the Tier L Docker Postgres (digest-pinned, §14.13). Whole target runs in under 30 s on a laptop, requires no cloud, and is the first thing CI does.

The sentence for the README and the post: **"Eight implementations, one golden fixture written by Postgres, byte-identical output — and the SQL each one sent is committed next to the results."**

---

## H. Ladder rungs, restated as they touch this subsystem

| Rung | Change confined to | Concretely |
|---|---|---|
| `ladder/v0` | `internal/pool/spec.go` | `Spec` is ignored; `pgxpool.New(dsn)` and `sql.Open("pgx", dsn)` with library defaults. `database/sql` gets `MaxIdleConns=2`, `MaxOpenConns=0`. `GormPrepareStmt=false`. **This rung is expected to reproduce the published "GORM is 3× slower" numbers, and that is its purpose.** |
| `ladder/v1` | `internal/pool/spec.go` only | `Spec.Default()` applied everywhere; §D assertions enabled. `git diff v0..v1` is one file. |
| `ladder/v2` | `Spec.ExecMode`, `Spec.GormPrepareStmt` | `QueryExecModeDescribeExec` → `QueryExecModeCacheStatement`; GORM `PrepareStmt: true`. |
| `ladder/v3` | `variants/*/write.go`, `sql/W2.sql` | W2: loop → `pgx.Batch` (pgx/sqlc-pgx), multi-VALUES (sqlc-std/sqlx), `CreateInBatches` (GORM), slice insert (bun). |
| `ladder/v4` | `Spec.ExecMode`, `internal/model` | `QueryExecModeCacheStatement` with binary result format forced; typed scan targets replace `any` where any library allowed one. |

Every rung merges `main` forward; `git diff ladder/vN..ladder/vN+1` is exactly the change. The subtraction table in §A is computed at `v4`; the `v0` column is published alongside it, because **`v0 → v1` is the number the whole post exists to show**.