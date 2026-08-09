// Package pgxstdlib is pgx-raw's SQL and scan strategy, moved behind
// database/sql.
//
// This variant exists for exactly one subtraction, and it is the repository's
// thesis:
//
//	pgx-stdlib − pgx-raw  =  the database/sql layer
//
// Same wire protocol (pgx/v5/stdlib), same statements byte for byte, same
// hand-written scans, same pinned pool numbers. What differs is driver.Value
// boxing, the sql.Rows indirection, and database/sql's connRequest channel. Any
// gap here is the tax the standard library charges — before a single line of ORM
// code enters the picture.
//
// Most published "sqlc+pgx versus GORM" numbers conflate this cost with the ORM's,
// because the pgx side runs on pgxpool and the GORM side necessarily runs on
// database/sql. Separating it is the whole point.
package pgxstdlib

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/pool"
	"github.com/srkyaganti/db-lt/internal/store"
)

type Store struct {
	db   *sql.DB
	name string
}

func New(ctx context.Context, dsn string) (store.Store, error) {
	db, err := Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, name: "pgx-stdlib"}, nil
}

// Open builds the *sql.DB every stdlib-side variant shares.
//
// One handle per variant instance, never one shared across all five: the
// application_name is baked into the connection config, and a shared handle would
// make the pg_stat_activity filter return the union, so per-variant backend
// counting would be meaningless.
func Open(ctx context.Context, dsn string) (*sql.DB, error) {
	spec := pool.Pinned()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.DefaultQueryExecMode = spec.ExecMode
	cfg.StatementCacheCapacity = spec.StatementCacheCapacity
	cfg.DescriptionCacheCapacity = spec.DescriptionCacheCapacity
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	for k, v := range pool.SessionParams() {
		cfg.RuntimeParams[k] = v
	}

	db := stdlib.OpenDB(*cfg)
	pool.ApplyStdlib(db, spec)

	// database/sql has no MinConns: SetMaxIdleConns caps how many idle connections
	// are kept, it does not open any. Without this barrier the first N concurrent
	// operations of the timed window each pay a connection setup, which shows up
	// as a maximum sample orders of magnitude above the minimum and is
	// indistinguishable from a tail-latency finding.
	if err := Prefill(ctx, db, int(spec.MaxConns)); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Prefill forces the pool to materialise every connection, by holding all of them
// open simultaneously. Issuing N sequential queries would not do it — database/sql
// hands back the same cached connection each time.
func Prefill(ctx context.Context, db *sql.DB, n int) error {
	conns := make([]*sql.Conn, 0, n)
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < n; i++ {
		c, err := db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("prefill connection %d/%d: %w", i+1, n, err)
		}
		if err := c.PingContext(ctx); err != nil {
			return fmt.Errorf("prefill ping %d/%d: %w", i+1, n, err)
		}
		conns = append(conns, c)
	}
	return nil
}

func (s *Store) Name() string { return s.name }
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) DB() *sql.DB  { return s.db }

func (s *Store) Ping(ctx context.Context) error {
	var one int32
	return Norm(s.db.QueryRowContext(ctx, store.SQLPing).Scan(&one))
}

func (s *Store) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	var (
		c     domain.Customer
		phone sql.NullString
		last  sql.NullTime
		money int64
	)
	err := s.db.QueryRowContext(ctx, store.SQLCustomerByID, id).Scan(
		&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
		&money, &c.CurrencyID, &c.MarketingOptIn, &c.CreatedAt, &last)
	if err != nil {
		return domain.Customer{}, Norm(err)
	}
	c.LifetimeValue = domain.Money(money)
	c.Phone = domain.NullString{V: phone.String, Valid: phone.Valid}
	c.LastLoginAt = domain.NullTime{V: last.Time, Valid: last.Valid}
	return c, nil
}

func (s *Store) OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error) {
	rows, err := s.db.QueryContext(ctx, store.SQLOrdersByCustomer, customerID, limit, offset)
	if err != nil {
		return nil, Norm(err)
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
			return nil, Norm(err)
		}
		o.Subtotal, o.Discount, o.Tax = domain.Money(sub), domain.Money(disc), domain.Money(tax)
		o.Shipping, o.Total = domain.Money(ship), domain.Money(total)
		o.CancelledAt = domain.NullTime{V: cancelled.Time, Valid: cancelled.Valid}
		out = append(out, o)
	}
	return out, Norm(rows.Err())
}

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
		return domain.Product{}, Norm(err)
	}
	p.ListPrice, p.Cost = domain.Money(list), domain.Money(cost)
	p.DeletedAt = domain.NullTime{V: deleted.Time, Valid: deleted.Valid}
	// Array decode is the one genuine asymmetry in this schema and it is a
	// finding, not a defect: pgx decodes text[] natively, while every
	// database/sql path receives the wire literal and must parse it. Both sides
	// use the same shared parser so the cost is at least identical across the
	// five stdlib variants, and the suite that exercises it is excluded from the
	// scan-layer subtractions by name.
	p.Tags, err = store.ParseTextArray(tags)
	if err != nil {
		return domain.Product{}, fmt.Errorf("decode tags: %w", err)
	}
	return p, nil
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
		return domain.CustomerProfile{}, Norm(err)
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
		return domain.OrderWithItems{}, Norm(err)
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
	rows, err := s.db.QueryContext(ctx, store.SQLVendorRevenue, since, limit)
	if err != nil {
		return nil, Norm(err)
	}
	defer rows.Close()
	var out []domain.VendorRevenue
	for rows.Next() {
		var v domain.VendorRevenue
		var revenue int64
		if err := rows.Scan(&v.VendorID, &v.VendorName, &v.CurrencyID,
			&v.Orders, &v.ItemsSold, &revenue); err != nil {
			return nil, Norm(err)
		}
		v.Revenue = domain.Money(revenue)
		out = append(out, v)
	}
	return out, Norm(rows.Err())
}

func (s *Store) PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, Norm(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful commit

	var id int64
	err = tx.QueryRowContext(ctx, store.SQLInsertOrder,
		o.CustomerID, o.BillingAddressID, o.ShippingAddressID, o.OrderNo,
		o.Status, o.PaymentStatus, o.CurrencyID,
		int64(o.Subtotal), int64(o.Discount), int64(o.Tax), int64(o.Shipping),
		int64(o.Total), int32(len(o.Items)), o.PlacedAt).Scan(&id)
	if err != nil {
		return 0, Norm(err)
	}
	for _, it := range o.Items {
		if _, err := tx.ExecContext(ctx, store.SQLInsertOrderItem,
			id, it.VariantID, it.ProductID, it.Quantity,
			int64(it.UnitPrice), int64(it.Discount), int64(it.Tax),
			int64(it.LineTotal), it.ReturnStatus); err != nil {
			return 0, Norm(err)
		}
	}
	return id, Norm(tx.Commit())
}

// Norm is shared by every database/sql-side variant.
func Norm(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}
