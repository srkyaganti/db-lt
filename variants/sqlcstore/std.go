// This file is the database/sql half of the sqlc pair. See pgx.go for why the two
// exist and what their difference isolates.
//
// It differs from pgx.go only where the generated types differ: sql.NullString
// where pgx has pgtype.Text, time.Time where pgx has pgtype.Timestamptz, and a
// database/sql transaction. Those are sqlc's own output for the two sql_package
// settings, not choices made here.
//
// ORIGINAL HEADER, retained for context:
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
	"database/sql"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
	gen "github.com/srkyaganti/db-lt/internal/gen/sqlcstd"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/variants/pgxstdlib"
)

type StdStore struct {
	db *sql.DB
	q  *gen.Queries
}

// NewStd opens through the SAME helper every other database/sql variant uses, so
// the pool, the prefill barrier and the session parameters are provably identical.
func NewStd(ctx context.Context, dsn string) (store.Store, error) {
	db, err := pgxstdlib.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &StdStore{db: db, q: gen.New(db)}, nil
}

func (s *StdStore) Name() string { return "sqlc-stdlib" }
func (s *StdStore) Close() error { return s.db.Close() }
func (s *StdStore) DB() *sql.DB  { return s.db }

func (s *StdStore) Ping(ctx context.Context) error {
	_, err := s.q.Ping(ctx)
	return normStd(err)
}

func (s *StdStore) CustomerByID(ctx context.Context, id int64) (domain.Customer, error) {
	r, err := s.q.CustomerByID(ctx, id)
	if err != nil {
		return domain.Customer{}, normStd(err)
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

func (s *StdStore) OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error) {
	rows, err := s.q.OrdersByCustomer(ctx, gen.OrdersByCustomerParams{
		CustomerID: customerID, Limit: limit, Offset: offset,
	})
	if err != nil {
		return nil, normStd(err)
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

func (s *StdStore) ProductByID(ctx context.Context, id int64) (domain.Product, error) {
	r, err := s.q.ProductByID(ctx, id)
	if err != nil {
		return domain.Product{}, normStd(err)
	}
	return domain.Product{
		ID: r.ID, VendorID: r.VendorID, CategoryID: r.CategoryID,
		SKU: r.Sku, Name: r.Name, Description: r.Description,
		Status: r.Status, CurrencyID: r.CurrencyID,
		ListPrice: domain.Money(r.ListPriceMinor), Cost: domain.Money(r.CostMinor),
		WeightGrams: r.WeightGrams, LengthMM: r.LengthMm, WidthMM: r.WidthMm, HeightMM: r.HeightMm,
		Tags: r.Tags, Attributes: r.Attributes,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		DeletedAt:  domain.NullTime{V: r.DeletedAt.Time, Valid: r.DeletedAt.Valid},
		VendorName: r.VendorName, CategoryName: r.CategoryName,
	}, nil
}

func (s *StdStore) CustomerProfile(ctx context.Context, id int64) (domain.CustomerProfile, error) {
	r, err := s.q.CustomerProfile(ctx, id)
	if err != nil {
		return domain.CustomerProfile{}, normStd(err)
	}
	return domain.CustomerProfile{
		ID: r.ID, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		Phone:       domain.NullString{V: r.Phone.String, Valid: r.Phone.Valid},
		Tier:        r.Tier,
		CreatedAt:   r.CreatedAt,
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

func (s *StdStore) OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error) {
	r, err := s.q.OrderWithItems(ctx, orderID)
	if err != nil {
		return domain.OrderWithItems{}, normStd(err)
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
			PlacedAt:    r.PlacedAt,
			CancelledAt: domain.NullTime{V: r.CancelledAt.Time, Valid: r.CancelledAt.Valid},
		},
		Customer: domain.OrderCustomer{
			ID: r.ID_2, Email: r.Email, FirstName: r.FirstName, LastName: r.LastName,
		},
		Items: items,
	}, nil
}

func (s *StdStore) VendorRevenue(ctx context.Context, since time.Time, limit int32) ([]domain.VendorRevenue, error) {
	rows, err := s.q.VendorRevenue(ctx, gen.VendorRevenueParams{PlacedAt: since, Limit: limit})
	if err != nil {
		return nil, normStd(err)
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

func (s *StdStore) PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, normStd(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful commit

	q := s.q.WithTx(tx)
	id, err := q.InsertOrder(ctx, gen.InsertOrderParams{
		CustomerID: o.CustomerID, BillingAddressID: o.BillingAddressID,
		ShippingAddressID: o.ShippingAddressID, OrderNo: o.OrderNo,
		Status: o.Status, PaymentStatus: o.PaymentStatus, CurrencyID: o.CurrencyID,
		SubtotalMinor: int64(o.Subtotal), DiscountMinor: int64(o.Discount),
		TaxMinor: int64(o.Tax), ShippingMinor: int64(o.Shipping),
		TotalMinor: int64(o.Total), ItemCount: int32(len(o.Items)),
		PlacedAt: o.PlacedAt,
	})
	if err != nil {
		return 0, normStd(err)
	}
	for _, it := range o.Items {
		if err := q.InsertOrderItem(ctx, gen.InsertOrderItemParams{
			OrderID: id, VariantID: it.VariantID, ProductID: it.ProductID,
			Quantity: it.Quantity, UnitPriceMinor: int64(it.UnitPrice),
			DiscountMinor: int64(it.Discount), TaxMinor: int64(it.Tax),
			LineTotalMinor: int64(it.LineTotal), ReturnStatus: it.ReturnStatus,
		}); err != nil {
			return 0, normStd(err)
		}
	}
	return id, normStd(tx.Commit())
}

// normStd reuses the shared mapping so "no rows" means the same sentinel in every
// database/sql variant.
func normStd(err error) error { return pgxstdlib.Norm(err) }
