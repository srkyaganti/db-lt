// Package gormstore provides both GORM variants.
//
//	gorm-raw      GORM's scanner over the canonical SQL. NOT a "GORM-free"
//	              baseline — *gorm.Statement construction and the callback chain
//	              are still paid on every call, which is precisely why it is
//	              useful: gorm-raw − sqlx-stdlib isolates GORM's per-call
//	              machinery from its query building.
//
//	gorm-builder  GORM as a GORM user writes it: the query builder, Preload for
//	              associations, the model structs. This is the variant that is
//	              allowed to choose its own SQL, because choosing the SQL is what
//	              an ORM does.
//
// Both run on the same *sql.DB over pgx/v5/stdlib with the same pinned pool, so
// neither the wire protocol nor the pool is ever a confound.
//
// The framing failure this design exists to avoid: the private harness this repo
// replaces used .Raw() on the GORM side for five of six "complex" suites, so those
// suites ran byte-identical SQL on both sides and measured only row scanning —
// while being labelled ORM overhead. Here, .Raw() is confined to gorm-raw, and the
// report states per suite whether the SQL differed.
package gormstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/pool"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/variants/pgxstdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// Models. Tags live here and nowhere else — internal/domain stays tag-free so no
// variant's scan targets are shaped by another variant's library.
type Customer struct {
	ID                 int64 `gorm:"primaryKey"`
	Email              string
	FirstName          string
	LastName           string
	Phone              sql.NullString
	Tier               domain.CustomerTier
	LifetimeValueMinor int64
	CurrencyID         domain.Currency
	MarketingOptIn     bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
	LastLoginAt        sql.NullTime
	DeletedAt          gorm.DeletedAt
}

type Order struct {
	ID                int64 `gorm:"primaryKey"`
	CustomerID        int64
	BillingAddressID  int64
	ShippingAddressID int64
	CouponID          sql.NullInt64
	OrderNo           string
	Status            domain.OrderStatus
	PaymentStatus     domain.PaymentStatus
	CurrencyID        domain.Currency
	SubtotalMinor     int64
	DiscountMinor     int64
	TaxMinor          int64
	ShippingMinor     int64
	TotalMinor        int64
	ItemCount         int32
	PlacedAt          time.Time
	UpdatedAt         time.Time
	CancelledAt       sql.NullTime
	Note              sql.NullString

	Customer Customer    `gorm:"foreignKey:CustomerID"`
	Items    []OrderItem `gorm:"foreignKey:OrderID"`
}

type OrderItem struct {
	ID             int64 `gorm:"primaryKey"`
	OrderID        int64
	VariantID      int64
	ProductID      int64
	Quantity       int32
	UnitPriceMinor int64
	DiscountMinor  int64
	TaxMinor       int64
	LineTotalMinor int64
	ReturnStatus   domain.ReturnStatus

	Product Product `gorm:"foreignKey:ProductID"`
}

type Product struct {
	ID   int64 `gorm:"primaryKey"`
	Name string
}

func (Customer) TableName() string  { return "customers" }
func (Order) TableName() string     { return "orders" }
func (OrderItem) TableName() string { return "order_items" }
func (Product) TableName() string   { return "products" }

type Store struct {
	gdb   *gorm.DB
	sqlDB *sql.DB
	name  string
	// builder selects between the two variants. One implementation, two
	// behaviours, so the pool, the models and the connection are provably
	// identical between them and the only difference is where the SQL comes from.
	builder bool
}

func NewRaw(ctx context.Context, dsn string) (store.Store, error) { return open(ctx, dsn, false) }
func NewBuilder(ctx context.Context, dsn string) (store.Store, error) {
	return open(ctx, dsn, true)
}

func open(ctx context.Context, dsn string, builder bool) (store.Store, error) {
	sqlDB, err := pgxstdlib.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	spec := pool.Pinned()
	gdb, err := gorm.Open(
		postgres.New(postgres.Config{Conn: sqlDB}),
		&gorm.Config{
			// Silent, not the default. GORM's default logger formats and prints a
			// line per slow query, and leaving it on would charge GORM for
			// fmt.Sprintf work that has nothing to do with database access.
			Logger: logger.Default.LogMode(logger.Silent),

			// GORM pluralises table names by default; the models above override it
			// explicitly, and this keeps the naming deterministic anyway.
			NamingStrategy: schema.NamingStrategy{SingularTable: false},

			// PrepareStmt is a published axis, never a silent default. "sqlc
			// prepares and GORM does not" is factually wrong here — GORM runs on
			// pgx and already has pgx's statement cache — so leaving this
			// unstated would be a strawman in GORM's disfavour.
			PrepareStmt: spec.GormPrepareStmt,

			// Left at false, i.e. GORM's own default: every Create runs inside a
			// transaction. Turning it off would make GORM look faster than a GORM
			// user's code actually is. The other variants open an explicit
			// transaction in PlaceOrder to match.
			SkipDefaultTransaction: false,
		})
	if err != nil {
		sqlDB.Close()
		return nil, err
	}
	name := "gorm-raw"
	if builder {
		name = "gorm-builder"
	}
	return &Store{gdb: gdb, sqlDB: sqlDB, name: name, builder: builder}, nil
}

func (s *Store) Name() string   { return s.name }
func (s *Store) Close() error   { return s.sqlDB.Close() }
func (s *Store) DB() *sql.DB    { return s.sqlDB }
func (s *Store) Gorm() *gorm.DB { return s.gdb }

func (s *Store) Ping(ctx context.Context) error {
	var one int32
	return norm(s.gdb.WithContext(ctx).Raw(store.SQLPing).Row().Scan(&one))
}

func (s *Store) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	if s.builder {
		var m Customer
		// First() adds ORDER BY primary key and LIMIT 1, and the gorm.DeletedAt
		// field adds `deleted_at IS NULL` — this is GORM's SQL, not the canonical
		// statement, which is the point of this variant.
		if err := s.gdb.WithContext(ctx).First(&m, id).Error; err != nil {
			return domain.Customer{}, norm(err)
		}
		return domain.Customer{
			ID: m.ID, Email: m.Email, FirstName: m.FirstName, LastName: m.LastName,
			Phone:          domain.NullString{V: m.Phone.String, Valid: m.Phone.Valid},
			Tier:           m.Tier,
			LifetimeValue:  domain.Money(m.LifetimeValueMinor),
			CurrencyID:     m.CurrencyID,
			MarketingOptIn: m.MarketingOptIn,
			CreatedAt:      m.CreatedAt,
			LastLoginAt:    domain.NullTime{V: m.LastLoginAt.Time, Valid: m.LastLoginAt.Valid},
		}, nil
	}

	var (
		c     domain.Customer
		phone sql.NullString
		last  sql.NullTime
		money int64
	)
	row := s.gdb.WithContext(ctx).Raw(store.SQLCustomerByID, id).Row()
	err := row.Scan(&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
		&money, &c.CurrencyID, &c.MarketingOptIn, &c.CreatedAt, &last)
	if err != nil {
		return domain.Customer{}, norm(err)
	}
	c.LifetimeValue = domain.Money(money)
	c.Phone = domain.NullString{V: phone.String, Valid: phone.Valid}
	c.LastLoginAt = domain.NullTime{V: last.Time, Valid: last.Valid}
	return c, nil
}

func (s *Store) OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error) {
	if s.builder {
		var ms []Order
		err := s.gdb.WithContext(ctx).
			Where("customer_id = ?", customerID).
			Order("placed_at DESC, id DESC").
			Limit(int(limit)).Offset(int(offset)).
			Find(&ms).Error
		if err != nil {
			return nil, norm(err)
		}
		out := make([]domain.OrderSummary, len(ms))
		for i, m := range ms {
			out[i] = toSummary(m)
		}
		return out, nil
	}

	rows, err := s.gdb.WithContext(ctx).
		Raw(store.SQLOrdersByCustomer, customerID, limit, offset).Rows()
	if err != nil {
		return nil, norm(err)
	}
	defer rows.Close()
	var out []domain.OrderSummary
	for rows.Next() {
		var (
			o                           domain.OrderSummary
			sub, disc, tax, ship, total int64
			cancelled                   sql.NullTime
		)
		if err := rows.Scan(&o.ID, &o.OrderNo, &o.CustomerID, &o.Status, &o.PaymentStatus,
			&o.CurrencyID, &sub, &disc, &tax, &ship, &total, &o.ItemCount,
			&o.PlacedAt, &cancelled); err != nil {
			return nil, norm(err)
		}
		o.Subtotal, o.Discount, o.Tax = domain.Money(sub), domain.Money(disc), domain.Money(tax)
		o.Shipping, o.Total = domain.Money(ship), domain.Money(total)
		o.CancelledAt = domain.NullTime{V: cancelled.Time, Valid: cancelled.Valid}
		out = append(out, o)
	}
	return out, norm(rows.Err())
}

func toSummary(m Order) domain.OrderSummary {
	return domain.OrderSummary{
		ID: m.ID, OrderNo: m.OrderNo, CustomerID: m.CustomerID,
		Status: m.Status, PaymentStatus: m.PaymentStatus, CurrencyID: m.CurrencyID,
		Subtotal: domain.Money(m.SubtotalMinor), Discount: domain.Money(m.DiscountMinor),
		Tax: domain.Money(m.TaxMinor), Shipping: domain.Money(m.ShippingMinor),
		Total: domain.Money(m.TotalMinor), ItemCount: m.ItemCount,
		PlacedAt:    m.PlacedAt,
		CancelledAt: domain.NullTime{V: m.CancelledAt.Time, Valid: m.CancelledAt.Valid},
	}
}

// ProductByID and CustomerProfile run the canonical SQL in BOTH modes.
//
// Stated rather than hidden: for these two suites gorm-builder and gorm-raw
// execute identical statements, so any difference between them is scanner noise,
// not query building. The report marks these suites `sql_identical: true` and the
// decomposition refuses to attribute their delta to the builder.
func (s *Store) ProductByID(ctx context.Context, id int64) (domain.Product, error) {
	var (
		p          domain.Product
		list, cost int64
		deleted    sql.NullTime
		tags       []byte
	)
	row := s.gdb.WithContext(ctx).Raw(store.SQLProductByID, id).Row()
	err := row.Scan(&p.ID, &p.VendorID, &p.CategoryID, &p.SKU, &p.Name, &p.Description,
		&p.Status, &p.CurrencyID, &list, &cost,
		&p.WeightGrams, &p.LengthMM, &p.WidthMM, &p.HeightMM,
		&tags, &p.Attributes, &p.CreatedAt, &p.UpdatedAt, &deleted,
		&p.VendorName, &p.CategoryName)
	if err != nil {
		return domain.Product{}, norm(err)
	}
	p.ListPrice, p.Cost = domain.Money(list), domain.Money(cost)
	p.DeletedAt = domain.NullTime{V: deleted.Time, Valid: deleted.Valid}
	p.Tags, err = store.ParseTextArray(tags)
	return p, err
}

func (s *Store) CustomerProfile(ctx context.Context, id int64) (domain.CustomerProfile, error) {
	var (
		c                                             domain.CustomerProfile
		phone, line1, line2, city, region, post, ctry sql.NullString
		last, deleted                                 sql.NullTime
		addrID                                        sql.NullInt64
	)
	row := s.gdb.WithContext(ctx).Raw(store.SQLCustomerProfile, id).Row()
	err := row.Scan(&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
		&c.CreatedAt, &last, &deleted,
		&addrID, &line1, &line2, &city, &region, &post, &ctry)
	if err != nil {
		return domain.CustomerProfile{}, norm(err)
	}
	c.Phone = domain.NullString{V: phone.String, Valid: phone.Valid}
	c.LastLoginAt = domain.NullTime{V: last.Time, Valid: last.Valid}
	c.DeletedAt = domain.NullTime{V: deleted.Time, Valid: deleted.Valid}
	c.AddressID = domain.NullInt64{V: addrID.Int64, Valid: addrID.Valid}
	c.Line1 = domain.NullString{V: line1.String, Valid: line1.Valid}
	c.Line2 = domain.NullString{V: line2.String, Valid: line2.Valid}
	c.City = domain.NullString{V: city.String, Valid: city.Valid}
	c.Region = domain.NullString{V: region.String, Valid: region.Valid}
	c.PostalCode = domain.NullString{V: post.String, Valid: post.Valid}
	c.Country = domain.NullString{V: ctry.String, Valid: ctry.Valid}
	return c, nil
}

// OrderWithItems is the headline suite and the one place the two GORM modes
// genuinely diverge.
//
// gorm-builder uses Preload, which is what a GORM user writes. Preload does NOT
// issue one query per row: it batches with IN (...), so this is four statements
// regardless of how many items the order has. That is worth stating plainly,
// because the widely-repeated claim — including one I published myself — is that
// Preload produces N+1. It does not, in this shape.
func (s *Store) OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error) {
	if s.builder {
		var m Order
		err := s.gdb.WithContext(ctx).
			Preload("Customer").
			Preload("Items").
			Preload("Items.Product").
			First(&m, orderID).Error
		if err != nil {
			return domain.OrderWithItems{}, norm(err)
		}
		w := domain.OrderWithItems{
			Order: toSummary(m),
			Customer: domain.OrderCustomer{
				ID: m.Customer.ID, Email: m.Customer.Email,
				FirstName: m.Customer.FirstName, LastName: m.Customer.LastName,
			},
			Items: make([]domain.OrderItem, len(m.Items)),
		}
		for i, it := range m.Items {
			w.Items[i] = domain.OrderItem{
				ID: it.ID, OrderID: it.OrderID, ProductID: it.ProductID,
				VariantID: it.VariantID, ProductName: it.Product.Name,
				Quantity:     it.Quantity,
				UnitPrice:    domain.Money(it.UnitPriceMinor),
				Discount:     domain.Money(it.DiscountMinor),
				Tax:          domain.Money(it.TaxMinor),
				LineTotal:    domain.Money(it.LineTotalMinor),
				ReturnStatus: it.ReturnStatus,
			}
		}
		return w, nil
	}

	var (
		w                           domain.OrderWithItems
		sub, disc, tax, ship, total int64
		cancelled                   sql.NullTime
		payload                     []byte
	)
	row := s.gdb.WithContext(ctx).Raw(store.SQLOrderWithItems, orderID).Row()
	err := row.Scan(&w.Order.ID, &w.Order.OrderNo, &w.Order.CustomerID, &w.Order.Status,
		&w.Order.PaymentStatus, &w.Order.CurrencyID,
		&sub, &disc, &tax, &ship, &total, &w.Order.ItemCount,
		&w.Order.PlacedAt, &cancelled,
		&w.Customer.ID, &w.Customer.Email, &w.Customer.FirstName, &w.Customer.LastName,
		&payload)
	if err != nil {
		return domain.OrderWithItems{}, norm(err)
	}
	w.Order.Subtotal, w.Order.Discount = domain.Money(sub), domain.Money(disc)
	w.Order.Tax, w.Order.Shipping, w.Order.Total = domain.Money(tax), domain.Money(ship), domain.Money(total)
	w.Order.CancelledAt = domain.NullTime{V: cancelled.Time, Valid: cancelled.Valid}
	items, err := store.DecodeItems(payload)
	if err != nil {
		return domain.OrderWithItems{}, err
	}
	w.Items = items
	return w, nil
}

func (s *Store) VendorRevenue(ctx context.Context, since time.Time, limit int32) ([]domain.VendorRevenue, error) {
	rows, err := s.gdb.WithContext(ctx).Raw(store.SQLVendorRevenue, since, limit).Rows()
	if err != nil {
		return nil, norm(err)
	}
	defer rows.Close()
	var out []domain.VendorRevenue
	for rows.Next() {
		var v domain.VendorRevenue
		var revenue int64
		if err := rows.Scan(&v.VendorID, &v.VendorName, &v.CurrencyID,
			&v.Orders, &v.ItemsSold, &revenue); err != nil {
			return nil, norm(err)
		}
		v.Revenue = domain.Money(revenue)
		out = append(out, v)
	}
	return out, norm(rows.Err())
}

func (s *Store) PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error) {
	if s.builder {
		m := Order{
			CustomerID: o.CustomerID, BillingAddressID: o.BillingAddressID,
			ShippingAddressID: o.ShippingAddressID, OrderNo: o.OrderNo,
			Status: o.Status, PaymentStatus: o.PaymentStatus, CurrencyID: o.CurrencyID,
			SubtotalMinor: int64(o.Subtotal), DiscountMinor: int64(o.Discount),
			TaxMinor: int64(o.Tax), ShippingMinor: int64(o.Shipping),
			TotalMinor: int64(o.Total), ItemCount: int32(len(o.Items)),
			PlacedAt: o.PlacedAt, UpdatedAt: o.PlacedAt,
			Items: make([]OrderItem, len(o.Items)),
		}
		for i, it := range o.Items {
			m.Items[i] = OrderItem{
				VariantID: it.VariantID, ProductID: it.ProductID, Quantity: it.Quantity,
				UnitPriceMinor: int64(it.UnitPrice), DiscountMinor: int64(it.Discount),
				TaxMinor: int64(it.Tax), LineTotalMinor: int64(it.LineTotal),
				ReturnStatus: it.ReturnStatus,
			}
		}
		// Create with an association slice; GORM wraps it in its own transaction
		// and batches the children.
		if err := s.gdb.WithContext(ctx).Omit("Customer").Create(&m).Error; err != nil {
			return 0, norm(err)
		}
		return m.ID, nil
	}

	var id int64
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(store.SQLInsertOrder,
			o.CustomerID, o.BillingAddressID, o.ShippingAddressID, o.OrderNo,
			o.Status, o.PaymentStatus, o.CurrencyID,
			int64(o.Subtotal), int64(o.Discount), int64(o.Tax), int64(o.Shipping),
			int64(o.Total), int32(len(o.Items)), o.PlacedAt).Row().Scan(&id); err != nil {
			return err
		}
		for _, it := range o.Items {
			if err := tx.Exec(store.SQLInsertOrderItem,
				id, it.VariantID, it.ProductID, it.Quantity,
				int64(it.UnitPrice), int64(it.Discount), int64(it.Tax),
				int64(it.LineTotal), it.ReturnStatus).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return id, norm(err)
}

// norm maps GORM's and database/sql's "no rows" onto the shared sentinel.
// Comparison is by errors.Is, never by string — GORM says "record not found"
// where pgx says "no rows in result set", and matching either literally is how a
// whole variant silently disappears from a dataset.
func norm(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}
