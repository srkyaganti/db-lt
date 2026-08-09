// Package pgxraw is the floor: hand-written pgx with no code generation and no
// mapping layer.
//
// It is deliberately *not* hand-tuned past what the pgx README shows. No
// RawValues, no sync.Pool of scan destinations, no QueryExecModeExec tricks, no
// reused row buffers. The rule exists because `sqlc-pgxpool − pgx-raw` is supposed
// to isolate sqlc's code generation overhead, and if this variant were tuned
// beyond what a competent engineer would actually write, that subtraction would
// measure my cleverness instead.
package pgxraw

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/pool"
	"github.com/srkyaganti/db-lt/internal/store"
)

type Store struct {
	pool *pgxpool.Pool
}

func New(ctx context.Context, dsn string) (store.Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.ApplyPgx(cfg, pool.Pinned()); err != nil {
		return nil, err
	}
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{pool: p}, nil
}

func (s *Store) Name() string { return "pgx-raw" }
func (s *Store) Close() error { s.pool.Close(); return nil }

// Pool exposes the underlying pool to the warm-up barrier and the pool-state
// probe. Not part of store.Store — the harness type-asserts for it.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) Ping(ctx context.Context) error {
	var one int32
	return norm(s.pool.QueryRow(ctx, store.SQLPing).Scan(&one))
}

func (s *Store) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	// Native pgx carriers as scan targets. Forcing sql.NullString here would push
	// pgx onto the sql.Scanner fallback and hand it a handicap the stdlib variants
	// do not pay; the difference between the two carriers is part of what is
	// being measured.
	var (
		c     domain.Customer
		phone pgtype.Text
		last  pgtype.Timestamptz
		money int64
	)
	err := s.pool.QueryRow(ctx, store.SQLCustomerByID, id).Scan(
		&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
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
	rows, err := s.pool.Query(ctx, store.SQLOrdersByCustomer, customerID, limit, offset)
	if err != nil {
		return nil, norm(err)
	}
	defer rows.Close()

	// No presizing. sqlc's generated code does not presize either, so presizing
	// here would put a thumb on the scale for exactly the subtraction that is
	// supposed to isolate code generation.
	var out []domain.OrderSummary
	for rows.Next() {
		var (
			o                           domain.OrderSummary
			sub, disc, tax, ship, total int64
			cancelled                   pgtype.Timestamptz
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

func (s *Store) ProductByID(ctx context.Context, id int64) (domain.Product, error) {
	var (
		p          domain.Product
		list, cost int64
		deleted    pgtype.Timestamptz
	)
	err := s.pool.QueryRow(ctx, store.SQLProductByID, id).Scan(
		&p.ID, &p.VendorID, &p.CategoryID, &p.SKU, &p.Name, &p.Description,
		&p.Status, &p.CurrencyID, &list, &cost,
		&p.WeightGrams, &p.LengthMM, &p.WidthMM, &p.HeightMM,
		&p.Tags, &p.Attributes, &p.CreatedAt, &p.UpdatedAt, &deleted,
		&p.VendorName, &p.CategoryName)
	if err != nil {
		return domain.Product{}, norm(err)
	}
	p.ListPrice, p.Cost = domain.Money(list), domain.Money(cost)
	p.DeletedAt = domain.NullTime{V: deleted.Time, Valid: deleted.Valid}
	return p, nil
}

func (s *Store) CustomerProfile(ctx context.Context, id int64) (domain.CustomerProfile, error) {
	var (
		c                                             domain.CustomerProfile
		phone, line1, line2, city, region, post, ctry pgtype.Text
		last, deleted                                 pgtype.Timestamptz
		addrID                                        pgtype.Int8
	)
	err := s.pool.QueryRow(ctx, store.SQLCustomerProfile, id).Scan(
		&c.ID, &c.Email, &c.FirstName, &c.LastName, &phone, &c.Tier,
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

func (s *Store) OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error) {
	var (
		w                           domain.OrderWithItems
		sub, disc, tax, ship, total int64
		cancelled                   pgtype.Timestamptz
		payload                     []byte
	)
	err := s.pool.QueryRow(ctx, store.SQLOrderWithItems, orderID).Scan(
		&w.Order.ID, &w.Order.OrderNo, &w.Order.CustomerID, &w.Order.Status,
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
	rows, err := s.pool.Query(ctx, store.SQLVendorRevenue, since, limit)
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
	// An explicit transaction, because GORM opens one by default for every write.
	// Comparing a GORM insert against a non-transactional pgx insert would be
	// measuring GORM's default rather than GORM.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, norm(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	var id int64
	err = tx.QueryRow(ctx, store.SQLInsertOrder,
		o.CustomerID, o.BillingAddressID, o.ShippingAddressID, o.OrderNo,
		o.Status, o.PaymentStatus, o.CurrencyID,
		int64(o.Subtotal), int64(o.Discount), int64(o.Tax), int64(o.Shipping),
		int64(o.Total), int32(len(o.Items)), o.PlacedAt).Scan(&id)
	if err != nil {
		return 0, norm(err)
	}
	for _, it := range o.Items {
		if _, err := tx.Exec(ctx, store.SQLInsertOrderItem,
			id, it.VariantID, it.ProductID, it.Quantity,
			int64(it.UnitPrice), int64(it.Discount), int64(it.Tax),
			int64(it.LineTotal), it.ReturnStatus); err != nil {
			return 0, norm(err)
		}
	}
	return id, norm(tx.Commit(ctx))
}

// norm maps pgx's sentinel onto the shared one. Comparison is by errors.Is, never
// by string: the previous harness matched pgx's literal "no rows in result set",
// so GORM's "record not found" was treated as a genuine failure and an entire
// variant disappeared from the dataset.
func norm(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}
