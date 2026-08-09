// Package sqlxstore is the reflection-scan variant: the canonical SQL, the same
// *sql.DB, and sqlx's reflectx mapper turning rows into structs.
//
// It exists for one subtraction:
//
//	sqlx-stdlib − pgx-stdlib  =  reflective row mapping vs hand-written Scan
//
// Identical pool, identical driver, identical statements. The only difference is
// that pgx-stdlib names its destinations at compile time and sqlx discovers them
// at run time. That is the cost of reflection, isolated — and it is also the floor
// that GORM's scanner is measured against, since gorm-raw runs the same SQL
// through GORM's own reflective scanner.
package sqlxstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/variants/pgxstdlib"
)

// Row structs carrying db tags. Separate from internal/domain, like GORM's
// models, so no variant's scan targets are shaped by another variant's library.
type customerRow struct {
	ID                 int64               `db:"id"`
	Email              string              `db:"email"`
	FirstName          string              `db:"first_name"`
	LastName           string              `db:"last_name"`
	Phone              sql.NullString      `db:"phone"`
	Tier               domain.CustomerTier `db:"tier"`
	LifetimeValueMinor int64               `db:"lifetime_value_minor"`
	CurrencyID         domain.Currency     `db:"currency_id"`
	MarketingOptIn     bool                `db:"marketing_opt_in"`
	CreatedAt          time.Time           `db:"created_at"`
	LastLoginAt        sql.NullTime        `db:"last_login_at"`
}

type orderRow struct {
	ID            int64                `db:"id"`
	OrderNo       string               `db:"order_no"`
	CustomerID    int64                `db:"customer_id"`
	Status        domain.OrderStatus   `db:"status"`
	PaymentStatus domain.PaymentStatus `db:"payment_status"`
	CurrencyID    domain.Currency      `db:"currency_id"`
	SubtotalMinor int64                `db:"subtotal_minor"`
	DiscountMinor int64                `db:"discount_minor"`
	TaxMinor      int64                `db:"tax_minor"`
	ShippingMinor int64                `db:"shipping_minor"`
	TotalMinor    int64                `db:"total_minor"`
	ItemCount     int32                `db:"item_count"`
	PlacedAt      time.Time            `db:"placed_at"`
	CancelledAt   sql.NullTime         `db:"cancelled_at"`
}

type vendorRevenueRow struct {
	ID           int64           `db:"id"`
	Name         string          `db:"name"`
	CurrencyID   domain.Currency `db:"currency_id"`
	Orders       int64           `db:"orders"`
	ItemsSold    int64           `db:"items_sold"`
	RevenueMinor int64           `db:"revenue_minor"`
}

type Store struct {
	db *sqlx.DB
}

func New(ctx context.Context, dsn string) (store.Store, error) {
	raw, err := pgxstdlib.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &Store{db: sqlx.NewDb(raw, "pgx")}, nil
}

func (s *Store) Name() string { return "sqlx-stdlib" }
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) DB() *sql.DB  { return s.db.DB }

func (s *Store) Ping(ctx context.Context) error {
	var one int32
	return pgxstdlib.Norm(s.db.GetContext(ctx, &one, store.SQLPing))
}

func (s *Store) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	var r customerRow
	if err := s.db.GetContext(ctx, &r, store.SQLCustomerByID, id); err != nil {
		return domain.Customer{}, pgxstdlib.Norm(err)
	}
	return domain.Customer{
		ID: r.ID, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		Phone:          domain.NullString{V: r.Phone.String, Valid: r.Phone.Valid},
		Tier:           r.Tier,
		LifetimeValue:  domain.Money(r.LifetimeValueMinor),
		CurrencyID:     r.CurrencyID,
		MarketingOptIn: r.MarketingOptIn,
		CreatedAt:      r.CreatedAt,
		LastLoginAt:    domain.NullTime{V: r.LastLoginAt.Time, Valid: r.LastLoginAt.Valid},
	}, nil
}

func (s *Store) OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error) {
	// SelectContext, the documented call. No presizing, matching every other
	// variant — presizing one side would put a thumb on exactly the scale this
	// suite is meant to weigh.
	var rows []orderRow
	if err := s.db.SelectContext(ctx, &rows, store.SQLOrdersByCustomer, customerID, limit, offset); err != nil {
		return nil, pgxstdlib.Norm(err)
	}
	out := make([]domain.OrderSummary, len(rows))
	for i, r := range rows {
		out[i] = domain.OrderSummary{
			ID: r.ID, OrderNo: r.OrderNo, CustomerID: r.CustomerID,
			Status: r.Status, PaymentStatus: r.PaymentStatus, CurrencyID: r.CurrencyID,
			Subtotal: domain.Money(r.SubtotalMinor), Discount: domain.Money(r.DiscountMinor),
			Tax: domain.Money(r.TaxMinor), Shipping: domain.Money(r.ShippingMinor),
			Total: domain.Money(r.TotalMinor), ItemCount: r.ItemCount,
			PlacedAt:    r.PlacedAt,
			CancelledAt: domain.NullTime{V: r.CancelledAt.Time, Valid: r.CancelledAt.Valid},
		}
	}
	return out, nil
}

// ProductByID uses positional Scan rather than sqlx's struct mapper.
//
// Deliberate, and worth stating: the projection joins vendor and category names,
// so two columns are both called "name" and reflectx cannot disambiguate them by
// tag. Aliasing them would change the SQL, and this variant must run the canonical
// statement byte for byte or its subtraction stops meaning anything. The report
// marks this suite as not exercising sqlx's mapper.
func (s *Store) ProductByID(ctx context.Context, id int64) (domain.Product, error) {
	var (
		p          domain.Product
		list, cost int64
		deleted    sql.NullTime
		tags       []byte
	)
	err := s.db.QueryRowContext(ctx, store.SQLProductByID, id).Scan(
		&p.ID, &p.VendorID, &p.CategoryID, &p.SKU, &p.Name, &p.Description,
		&p.Status, &p.CurrencyID, &list, &cost,
		&p.WeightGrams, &p.LengthMM, &p.WidthMM, &p.HeightMM,
		&tags, &p.Attributes, &p.CreatedAt, &p.UpdatedAt, &deleted,
		&p.VendorName, &p.CategoryName)
	if err != nil {
		return domain.Product{}, pgxstdlib.Norm(err)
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
	err := s.db.QueryRowContext(ctx, store.SQLCustomerProfile, id).Scan(
		&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
		&c.CreatedAt, &last, &deleted,
		&addrID, &line1, &line2, &city, &region, &post, &ctry)
	if err != nil {
		return domain.CustomerProfile{}, pgxstdlib.Norm(err)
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

func (s *Store) OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error) {
	var (
		w                           domain.OrderWithItems
		sub, disc, tax, ship, total int64
		cancelled                   sql.NullTime
		payload                     []byte
	)
	err := s.db.QueryRowContext(ctx, store.SQLOrderWithItems, orderID).Scan(
		&w.Order.ID, &w.Order.OrderNo, &w.Order.CustomerID, &w.Order.Status,
		&w.Order.PaymentStatus, &w.Order.CurrencyID,
		&sub, &disc, &tax, &ship, &total, &w.Order.ItemCount,
		&w.Order.PlacedAt, &cancelled,
		&w.Customer.ID, &w.Customer.Email, &w.Customer.FirstName, &w.Customer.LastName,
		&payload)
	if err != nil {
		return domain.OrderWithItems{}, pgxstdlib.Norm(err)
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
	var rows []vendorRevenueRow
	if err := s.db.SelectContext(ctx, &rows, store.SQLVendorRevenue, since, limit); err != nil {
		return nil, pgxstdlib.Norm(err)
	}
	out := make([]domain.VendorRevenue, len(rows))
	for i, r := range rows {
		out[i] = domain.VendorRevenue{
			VendorID: r.ID, VendorName: r.Name, CurrencyID: r.CurrencyID,
			Orders: r.Orders, ItemsSold: r.ItemsSold, Revenue: domain.Money(r.RevenueMinor),
		}
	}
	return out, nil
}

func (s *Store) PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error) {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, pgxstdlib.Norm(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful commit

	var id int64
	err = tx.QueryRowContext(ctx, store.SQLInsertOrder,
		o.CustomerID, o.BillingAddressID, o.ShippingAddressID, o.OrderNo,
		o.Status, o.PaymentStatus, o.CurrencyID,
		int64(o.Subtotal), int64(o.Discount), int64(o.Tax), int64(o.Shipping),
		int64(o.Total), int32(len(o.Items)), o.PlacedAt).Scan(&id)
	if err != nil {
		return 0, pgxstdlib.Norm(err)
	}
	for _, it := range o.Items {
		if _, err := tx.ExecContext(ctx, store.SQLInsertOrderItem,
			id, it.VariantID, it.ProductID, it.Quantity,
			int64(it.UnitPrice), int64(it.Discount), int64(it.Tax),
			int64(it.LineTotal), it.ReturnStatus); err != nil {
			return 0, pgxstdlib.Norm(err)
		}
	}
	return id, pgxstdlib.Norm(tx.Commit())
}
