package domain

import (
	"database/sql"
	"time"
)

// The result types every variant materialises. Deliberately free of struct tags:
// GORM, sqlx and bun tags live on separate model types in internal/model, so that
// no variant's scan targets are shaped by another variant's library.
//
// Nullable columns use sql.Null[T] rather than *T. This is a fairness decision,
// not a style one. GORM idiomatically uses *string and *time.Time, and every
// non-NULL row would then cost a heap allocation — making GORM lose on
// allocations-per-op for a reason this repository chose rather than a reason GORM
// chose. sql.Null[T] is a value type, so converting into it from pgtype.Text or
// from sql.NullString is the same two-field copy on both sides.
//
// Each variant still *scans* into its own library's native carrier (pgtype.Text on
// the pgx path, sql.NullString on the database/sql path) and converts here. Forcing
// sql.NullString onto pgx would push it into the sql.Scanner fallback and hand pgx
// a handicap; the difference between the two carriers is part of what is measured.

type NullString = sql.Null[string]
type NullInt64 = sql.Null[int64]
type NullTime = sql.Null[time.Time]
type NullMoney = sql.Null[Money]

// ---------------------------------------------------------------------------
// Narrow reads
// ---------------------------------------------------------------------------

// Customer is the point-read shape: nine columns, one narrow row. The minimal
// per-operation cost lives here, and R1 minus Z1 separates "one round trip" from
// "one round trip that returns something".
type Customer struct {
	ID             int64
	Email          string
	FirstName      string
	LastName       string
	Phone          NullString
	Tier           CustomerTier
	LifetimeValue  Money
	CurrencyID     Currency
	MarketingOptIn bool
	CreatedAt      time.Time
	LastLoginAt    NullTime
}

// CustomerProfile is the nullable-heavy shape: twelve of sixteen columns nullable,
// half of them NULL by construction in the seed, spanning three type families so
// the report can separate the cost of the NULL check from the cost of the value.
type CustomerProfile struct {
	ID          int64
	Email       string
	FirstName   string
	LastName    string
	Phone       NullString
	Tier        CustomerTier
	CreatedAt   time.Time
	LastLoginAt NullTime
	DeletedAt   NullTime

	AddressID  NullInt64
	Line1      NullString
	Line2      NullString
	City       NullString
	Region     NullString
	PostalCode NullString
	Country    NullString
}

// Product is the wide-row shape: forty columns including an array and a JSONB
// value. R3 minus R1 gives cost-per-column, which is the number that generalises
// beyond this schema.
type Product struct {
	ID           int64
	VendorID     int64
	CategoryID   int64
	SKU          string
	Name         string
	Description  string
	Status       ProductStatus
	CurrencyID   Currency
	ListPrice    Money
	Cost         Money
	WeightGrams  int32
	LengthMM     int32
	WidthMM      int32
	HeightMM     int32
	Tags         []string
	Attributes   []byte
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    NullTime
	VendorName   string
	CategoryName string
}

// OrderSummary is one row of a paged list. R2 amortises per-row scan cost over a
// realistic page of twenty.
type OrderSummary struct {
	ID            int64
	OrderNo       string
	CustomerID    int64
	Status        OrderStatus
	PaymentStatus PaymentStatus
	CurrencyID    Currency
	Subtotal      Money
	Discount      Money
	Tax           Money
	Shipping      Money
	Total         Money
	ItemCount     int32
	PlacedAt      time.Time
	CancelledAt   NullTime
}

// ---------------------------------------------------------------------------
// The nested read — the suite that carries the post
// ---------------------------------------------------------------------------

// OrderWithItems is one order, its customer, and its line items with product
// names. The generated-SQL variants fetch this in one statement via a LATERAL
// join; GORM's builder fetches it in four via Preload. That difference, and
// whether it survives a real network, is the headline.
type OrderWithItems struct {
	Order    OrderSummary
	Customer OrderCustomer
	Items    []OrderItem
}

// OrderCustomer is the projection of a customer that the nested read needs.
//
// It is a distinct type rather than a partially-populated Customer on purpose. A
// Customer with four fields set and the rest zero is indistinguishable from a
// Customer whose data really is zero, and GORM's Preload("Customer") emits
// SELECT * — so comparing a full struct against a partial one would either fail
// the correctness gate or hide a real difference in bytes on the wire.
type OrderCustomer struct {
	ID        int64
	Email     string
	FirstName string
	LastName  string
}

type OrderItem struct {
	ID           int64
	OrderID      int64
	ProductID    int64
	VariantID    int64
	ProductName  string
	Quantity     int32
	UnitPrice    Money
	Discount     Money
	Tax          Money
	LineTotal    Money
	ReturnStatus ReturnStatus
}

// ---------------------------------------------------------------------------
// Aggregation, inventory, movements
// ---------------------------------------------------------------------------

// VendorRevenue is the server-CPU-dominated shape. A1 exists to show the story
// inverting: when the server does most of the work, client overhead becomes a
// small fraction and the ORM difference stops mattering. A benchmark that only
// includes the cases where the ORM looks bad is a biased result set.
type VendorRevenue struct {
	VendorID   int64
	VendorName string
	Orders     int64
	ItemsSold  int64
	Revenue    Money
	CurrencyID Currency
}

type LowStockItem struct {
	VariantID     int64
	VariantSKU    string
	ProductName   string
	WarehouseCode string
	OnHand        int32
	Reserved      int32
	ReorderPoint  int32
}

type Movement struct {
	ID           int64
	VariantID    int64
	WarehouseID  int64
	MovementType InventoryMovementType
	Delta        int32
	OrderID      NullInt64
	OccurredAt   time.Time
}

// Shipment carries the larger JSONB payload. Two JSONB sizes in the schema let the
// report distinguish a fixed per-value decode cost from one that scales with
// payload; TrackingEvents is []byte on every variant because unmarshalling inside
// the timed window would add an encoding/json cost identical everywhere and far
// larger than the driver difference, drowning the signal.
type Shipment struct {
	ID             int64
	OrderID        int64
	WarehouseID    int64
	Status         ShipmentStatus
	Carrier        string
	TrackingNo     NullString
	WeightGrams    int32
	Cost           Money
	CurrencyID     Currency
	TrackingEvents []byte
	ShippedAt      NullTime
	DeliveredAt    NullTime
	CreatedAt      time.Time
}

// ---------------------------------------------------------------------------
// Write shapes
// ---------------------------------------------------------------------------

// NewOrder is the input to the write suite. Every field is a value type, so the
// argument stream can be pre-generated and no allocation happens inside the timed
// window on any variant.
type NewOrder struct {
	CustomerID        int64
	BillingAddressID  int64
	ShippingAddressID int64
	OrderNo           string
	Status            OrderStatus
	PaymentStatus     PaymentStatus
	CurrencyID        Currency
	Subtotal          Money
	Discount          Money
	Tax               Money
	Shipping          Money
	Total             Money
	PlacedAt          time.Time
	Items             []NewOrderItem
}

type NewOrderItem struct {
	VariantID    int64
	ProductID    int64
	Quantity     int32
	UnitPrice    Money
	Discount     Money
	Tax          Money
	LineTotal    Money
	ReturnStatus ReturnStatus
}

// StockAdjustment is the contended upsert: ON CONFLICT (variant_id, warehouse_id)
// DO UPDATE. Contention is the point — it is what makes the pool configuration
// visible rather than theoretical.
type StockAdjustment struct {
	VariantID    int64
	WarehouseID  int64
	Delta        int32
	MovementType InventoryMovementType
	OccurredAt   time.Time
}
