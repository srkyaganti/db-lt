// Package store defines the one interface every variant implements.
//
// The fairness guarantee is not "conversions are hoisted out of the timed
// window". It is that the domain types below are the natural landing type for all
// seven drivers, so there is no conversion for anyone to hoist. Every parameter is
// an int64, a string, a time.Time or a typed int16 enum; every return value is a
// domain struct built from a composite literal after scanning into that variant's
// own native carriers.
//
// Where a per-driver conversion is genuinely unavoidable — PostgreSQL arrays, and
// NUMERIC — the cost is quarantined into a named suite whose finding *is* that
// conversion, and it is excluded from every subtraction by name.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
)

// ErrNotFound is the one "no rows" every variant must return.
//
// Each library spells this differently — pgx returns pgx.ErrNoRows, database/sql
// returns sql.ErrNoRows, GORM returns gorm.ErrRecordNotFound. The previous harness
// compared error *strings* literally against pgx's "no rows in result set", so
// GORM's "record not found" was treated as a real failure; the suite then hit its
// error path, skipped writing a result file, and an entire variant vanished from
// the dataset looking untested. Every variant maps to this sentinel and the
// harness compares with errors.Is.
var ErrNotFound = errors.New("store: not found")

// Store is implemented by all seven variants plus the two controls.
//
// The methods are deliberately concrete rather than a generic query interface: a
// generic Query(sql, args...) would make every variant execute the same statement
// text, which is exactly the framing failure that turns an ORM benchmark into a
// row-scanning benchmark. Where two variants genuinely do run identical SQL, the
// report says so per suite rather than leaving the reader to assume otherwise.
type Store interface {
	Name() string

	// Ping is the minimum-payload round trip. R1 minus Z1 separates "one round
	// trip" from "one round trip that returns something", which is what makes the
	// per-row costs interpretable.
	Ping(ctx context.Context) error

	// CustomerByID is the point read: one narrow row, nine columns.
	CustomerByID(ctx context.Context, id int64) (domain.Customer, error)

	// OrdersByCustomer is the paged list: twenty rows, ordered, so per-row scan
	// cost is amortised over a realistic page.
	OrdersByCustomer(ctx context.Context, customerID int64, limit, offset int32) ([]domain.OrderSummary, error)

	// ProductByID is the wide row: forty columns including a TEXT[] and a JSONB.
	// Subtracting the point read from this gives cost-per-column, which is the
	// number that generalises past this schema.
	ProductByID(ctx context.Context, id int64) (domain.Product, error)

	// CustomerProfile is the nullable-heavy read: twelve of sixteen columns
	// nullable, half NULL by construction, across three type families.
	CustomerProfile(ctx context.Context, id int64) (domain.CustomerProfile, error)

	// OrderWithItems is the headline. The generated-SQL variants fetch order,
	// customer and items in one statement through a LATERAL join; GORM's builder
	// fetches it in four through Preload. Whether that difference survives a real
	// network is the finding the post is built on.
	OrderWithItems(ctx context.Context, orderID int64) (domain.OrderWithItems, error)

	// VendorRevenue is server-CPU-dominated. It is here to show the story
	// inverting: when the server does the work, client overhead is a small
	// fraction and the library choice stops mattering. Including only the suites
	// where the ORM looks bad produces an honest-looking, biased result set.
	VendorRevenue(ctx context.Context, since time.Time, limit int32) ([]domain.VendorRevenue, error)

	// PlaceOrder is the write path: one explicit transaction, one order plus its
	// items. GORM wraps every write in a transaction by default
	// (SkipDefaultTransaction=false), so comparing it against a non-transactional
	// pgx insert would not be apples to apples — every variant opens an explicit
	// transaction here.
	PlaceOrder(ctx context.Context, o domain.NewOrder) (int64, error)

	Close() error
}

// Factory constructs a variant against a DSN. Registered in internal/variants so
// cmd/dblt-bench can select one by name without importing every implementation
// into every binary.
type Factory func(ctx context.Context, dsn string) (Store, error)
