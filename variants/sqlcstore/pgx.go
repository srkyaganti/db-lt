// Package sqlcstore provides the two sqlc variants.
//
//	sqlc-pgxpool   sqlc's pgx/v5 output over pgxpool
//	sqlc-stdlib    sqlc's database/sql output over the same *sql.DB as every
//	               other stdlib variant
//
// Both are generated from ONE query file by settings that differ in exactly one
// field, `sql_package`. That is what makes `sqlc-stdlib − sqlc-pgxpool` isolate the
// database/sql layer: same SQL, same code generator, same overrides, same pool
// numbers. Two query files or two override sets would quietly reintroduce the
// confound.
//
// And because `sql/queries.sql` is emitted from the same constants `pgx-raw`
// executes, `sqlc-pgxpool − pgx-raw` isolates code generation rather than a
// difference in SQL.
package sqlcstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/srkyaganti/db-lt/internal/domain"
	gen "github.com/srkyaganti/db-lt/internal/gen/sqlcpgx"
	"github.com/srkyaganti/db-lt/internal/pool"
	"github.com/srkyaganti/db-lt/internal/store"
)

type PgxStore struct {
	pool *pgxpool.Pool
	q    *gen.Queries
}

func NewPgx(ctx context.Context, dsn string) (store.Store, error) {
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
	return &PgxStore{pool: p, q: gen.New(p)}, nil
}

func (s *PgxStore) Name() string { return "sqlc-pgxpool" }
func (s *PgxStore) Close() error { s.pool.Close(); return nil }

func (s *PgxStore) Ping(ctx context.Context) error {
	_, err := s.q.Ping(ctx)
	return normPgx(err)
}

func (s *PgxStore) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	r, err := s.q.CustomerByID(ctx, id)
	if err != nil {
		return domain.Customer{}, normPgx(err)
	}
	return domain.Customer{
		ID: r.ID, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		Phone:          domain.NullString{V: r.Phone.String, Valid: r.Phone.Valid},
		Tier:           r.Tier,
		LifetimeValue:  domain.Money(r.LifetimeValueMinor),
		CurrencyID:     r.CurrencyID,
		MarketingOptIn: r.MarketingOptIn,
		CreatedAt:      r.CreatedAt.Time,
		LastLoginAt:    domain.NullTime{V: r.LastLoginAt.Time, Valid: r.LastLoginAt.Valid},
	}, nil
}

func (s *PgxStore) OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error) {
	rows, err := s.q.OrdersByCustomer(ctx, gen.OrdersByCustomerParams{
		CustomerID: customerID, Limit: limit, Offset: offset,
	})
	if err != nil {
		return nil, normPgx(err)
	}
	out := make([]domain.OrderSummary, len(rows))
	for i, r := range rows {
		out[i] = domain.OrderSummary{
			ID: r.ID, OrderNo: r.OrderNo, CustomerID: r.CustomerID,
			Status: r.Status, PaymentStatus: r.PaymentStatus, CurrencyID: r.CurrencyID,
			Subtotal: domain.Money(r.SubtotalMinor), Discount: domain.Money(r.DiscountMinor),
			Tax: domain.Money(r.TaxMinor), Shipping: domain.Money(r.ShippingMinor),
			Total: domain.Money(r.TotalMinor), ItemCount: r.ItemCount,
			PlacedAt:    r.PlacedAt.Time,
			CancelledAt: domain.NullTime{V: r.CancelledAt.Time, Valid: r.CancelledAt.Valid},
		}
	}
	return out, nil
}

func (s *PgxStore) ProductByID(ctx context.Context, id int64) (domain.Product, error) {
	r, err := s.q.ProductByID(ctx, id)
	if err != nil {
		return domain.Product{}, normPgx(err)
	}
	return domain.Product{
		ID: r.ID, VendorID: r.VendorID, CategoryID: r.CategoryID,
		SKU: r.Sku, Name: r.Name, Description: r.Description,
		Status: r.Status, CurrencyID: r.CurrencyID,
		ListPrice: domain.Money(r.ListPriceMinor), Cost: domain.Money(r.CostMinor),
		WeightGrams: r.WeightGrams, LengthMM: r.LengthMm, WidthMM: r.WidthMm, HeightMM: r.HeightMm,
		Tags: r.Tags, Attributes: r.Attributes,
		CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
		DeletedAt:  domain.NullTime{V: r.DeletedAt.Time, Valid: r.DeletedAt.Valid},
		VendorName: r.VendorName, CategoryName: r.CategoryName,
	}, nil
}

func (s *PgxStore) CustomerProfile(ctx context.Context, id int64) (domain.CustomerProfile, error) {
	r, err := s.q.CustomerProfile(ctx, id)
	if err != nil {
		return domain.CustomerProfile{}, normPgx(err)
	}
	return domain.CustomerProfile{
		ID: r.ID, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		Phone:       domain.NullString{V: r.Phone.String, Valid: r.Phone.Valid},
		Tier:        r.Tier,
		CreatedAt:   r.CreatedAt.Time,
		LastLoginAt: domain.NullTime{V: r.LastLoginAt.Time, Valid: r.LastLoginAt.Valid},
		DeletedAt:   domain.NullTime{V: r.DeletedAt.Time, Valid: r.DeletedAt.Valid},
		AddressID:   domain.NullInt64{V: r.ID_2.Int64, Valid: r.ID_2.Valid},
		Line1:       domain.NullString{V: r.Line1.String, Valid: r.Line1.Valid},
		Line2:       domain.NullString{V: r.Line2.String, Valid: r.Line2.Valid},
		City:        domain.NullString{V: r.City.String, Valid: r.City.Valid},
		Region:      domain.NullString{V: r.Region.String, Valid: r.Region.Valid},
		PostalCode:  domain.NullString{V: r.PostalCode.String, Valid: r.PostalCode.Valid},
		Country:     domain.NullString{V: r.Country.String, Valid: r.Country.Valid},
	}, nil
}

func (s *PgxStore) OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error) {
	r, err := s.q.OrderWithItems(ctx, orderID)
	if err != nil {
		return domain.OrderWithItems{}, normPgx(err)
	}
	payload, err := payloadBytes(r.Payload)
	if err != nil {
		return domain.OrderWithItems{}, err
	}
	items, err := store.DecodeItems(payload)
	if err != nil {
		return domain.OrderWithItems{}, err
	}
	return domain.OrderWithItems{
		Order: domain.OrderSummary{
			ID: r.ID, OrderNo: r.OrderNo, CustomerID: r.CustomerID,
			Status: r.Status, PaymentStatus: r.PaymentStatus, CurrencyID: r.CurrencyID,
			Subtotal: domain.Money(r.SubtotalMinor), Discount: domain.Money(r.DiscountMinor),
			Tax: domain.Money(r.TaxMinor), Shipping: domain.Money(r.ShippingMinor),
			Total: domain.Money(r.TotalMinor), ItemCount: r.ItemCount,
			PlacedAt:    r.PlacedAt.Time,
			CancelledAt: domain.NullTime{V: r.CancelledAt.Time, Valid: r.CancelledAt.Valid},
		},
		Customer: domain.OrderCustomer{
			ID: r.ID_2, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		},
		Items: items,
	}, nil
}

// payloadBytes handles sqlc's one inference gap in this workload.
//
// sqlc cannot determine the type of a column produced by a LATERAL subquery, so it
// emits `interface{}` and the caller type-asserts. This is a genuine cost of using
// sqlc — an interface box per row plus a type switch — and it is left in rather
// than engineered away, because engineering it away would mean giving sqlc a
// hand-written escape hatch the other variants do not get.
//
// It is also the honest sqlc experience: this is exactly what a sqlc user writes
// when they hit an aggregate or a subquery the inferencer cannot see through.
func payloadBytes(v any) ([]byte, error) {
	switch p := v.(type) {
	case nil:
		return nil, nil
	case []byte:
		return p, nil
	case string:
		return []byte(p), nil
	default:
		return nil, fmt.Errorf("sqlc: LATERAL payload arrived as %T, expected []byte", v)
	}
}

func (s *PgxStore) VendorRevenue(ctx context.Context, since time.Time, limit int32) ([]domain.VendorRevenue, error) {
	rows, err := s.q.VendorRevenue(ctx, gen.VendorRevenueParams{PlacedAt: pgtype.Timestamptz{Time: since, Valid: true}, Limit: limit})
	if err != nil {
		return nil, normPgx(err)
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

func (s *PgxStore) PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, normPgx(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	q := s.q.WithTx(tx)
	id, err := q.InsertOrder(ctx, gen.InsertOrderParams{
		CustomerID: o.CustomerID, BillingAddressID: o.BillingAddressID,
		ShippingAddressID: o.ShippingAddressID, OrderNo: o.OrderNo,
		Status: o.Status, PaymentStatus: o.PaymentStatus, CurrencyID: o.CurrencyID,
		SubtotalMinor: int64(o.Subtotal), DiscountMinor: int64(o.Discount),
		TaxMinor: int64(o.Tax), ShippingMinor: int64(o.Shipping),
		TotalMinor: int64(o.Total), ItemCount: int32(len(o.Items)),
		PlacedAt: pgtype.Timestamptz{Time: o.PlacedAt, Valid: true},
	})
	if err != nil {
		return 0, normPgx(err)
	}
	for _, it := range o.Items {
		if err := q.InsertOrderItem(ctx, gen.InsertOrderItemParams{
			OrderID: id, VariantID: it.VariantID, ProductID: it.ProductID,
			Quantity: it.Quantity, UnitPriceMinor: int64(it.UnitPrice),
			DiscountMinor: int64(it.Discount), TaxMinor: int64(it.Tax),
			LineTotalMinor: int64(it.LineTotal), ReturnStatus: it.ReturnStatus,
		}); err != nil {
			return 0, normPgx(err)
		}
	}
	return id, normPgx(tx.Commit(ctx))
}

func normPgx(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}
