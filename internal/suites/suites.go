// Package suites is the workload registry.
//
// Every suite states what it measures and whether the SQL differs between
// variants. That second field is not documentation — the report generator reads it
// and refuses to attribute a delta to query building when both sides ran identical
// statements. The framing failure it prevents is the one that got the previous
// harness's results dismissed: five of six "complex" suites ran byte-identical SQL
// on both sides, so they measured row scanning while being labelled ORM overhead.
//
// Budget is absorbed by lowering rates and repetition counts, never by dropping a
// suite. Dropping the suites where the ORM does well produces an honest-looking,
// biased result set — which is why A1 (server-CPU-dominated, where the library
// barely matters) is here and stays here.
package suites

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/keys"
	"github.com/srkyaganti/db-lt/internal/store"
)

// Suite is one measured operation.
type Suite struct {
	ID   string
	Name string
	// Measures is rendered verbatim in the report so no chart appears without a
	// statement of what it is a chart of.
	Measures string
	// SQLIdentical reports whether every variant runs byte-identical statements
	// for this suite. When true, the report marks any delta as scan-layer only.
	SQLIdentical bool
	// Mutating suites change state, so they need isolation between windows and
	// cannot share a database with a read window.
	Mutating bool
	// DefaultRate is the offered rate in operations per second.
	DefaultRate float64
	// Window is the measured duration.
	Window time.Duration
	// Workers overrides the pool spec's default in-flight count. Zero means use
	// the spec. The mixed suite sets it, because "how does this behave with 500
	// requests in flight over 16 connections" is the question it exists to answer.
	Workers int

	// Op builds the measured closure for one window. `win` is unique to that
	// window across the whole session, which write suites need: order_no is
	// UNIQUE, so a nonce shared between two variants makes the second one fail
	// every insert with a constraint violation that reads as a driver error.
	Op func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error

	// Cleanup undoes a mutating window. Without it, rows accumulate across
	// repetitions and the tables grow monotonically, so a variant that happens to
	// run last measures a larger table and a deeper B-tree than the one that ran
	// first — ordering confounded with the result.
	//
	// It takes a WATERMARK — the maximum orders.id before the window opened — not
	// the window token. Deleting by `order_no LIKE 'token%'` reads naturally and
	// cannot use ux_orders_order_no under a non-C collation, so it sequentially
	// scans the whole table. That was invisible at 24k rows and stalled the first
	// cloud run at 1.2M, twice per window. `id > watermark` is an index scan on the
	// primary key.
	//
	// Correct because windows within a process are strictly sequential. A second
	// concurrent writer would break it, which is why dblt-bench is one process per
	// session and the watermark is captured immediately before the window.
	Cleanup func(ctx context.Context, dsn string, sinceOrderID int64) error
}

// All returns the registry in a fixed order. cmd/dblt-verify diffs this against
// docs/PREREGISTRATION.md so a suite cannot be added or removed after seeing data.
func All() []Suite {
	return []Suite{
		{
			ID: "Z1", Name: "ping",
			Measures:     "per-call library overhead at minimum payload; R1 minus Z1 separates one round trip from one round trip that returns something",
			SQLIdentical: true,
			DefaultRate:  4000, Window: 10 * time.Second,
			Op: func(s store.Store, _ *keys.Set, _ string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, _ *rand.Rand) error { return s.Ping(ctx) }
			},
		},
		{
			ID: "R1", Name: "point_read",
			Measures:     "minimal per-operation cost: one round trip, one narrow nine-column row",
			SQLIdentical: false, // gorm-builder adds ORDER BY pk, LIMIT 1 and its own soft-delete predicate
			DefaultRate:  3000, Window: 10 * time.Second,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, r *rand.Rand) error {
					_, err := s.CustomerByID(ctx, k.Customer(r))
					return err
				}
			},
		},
		{
			ID: "R2", Name: "list_page",
			Measures:     "per-row scan cost amortised over a realistic twenty-row page",
			SQLIdentical: false,
			DefaultRate:  1500, Window: 10 * time.Second,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, r *rand.Rand) error {
					_, err := s.OrdersByCustomer(ctx, k.Customer(r), 20, 0)
					return err
				}
			},
		},
		{
			ID: "R3", Name: "wide_row",
			Measures:     "per-column scan cost, plus TEXT[] and JSONB decode; R3 minus R1 gives cost-per-column, the number that generalises",
			SQLIdentical: true,
			DefaultRate:  1200, Window: 10 * time.Second,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, r *rand.Rand) error {
					_, err := s.ProductByID(ctx, k.Product(r))
					return err
				}
			},
		},
		{
			ID: "R4", Name: "nullable_heavy",
			Measures:     "NULL-handling paths across three type families at both high and low null fractions",
			SQLIdentical: true,
			DefaultRate:  1500, Window: 10 * time.Second,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, r *rand.Rand) error {
					_, err := s.CustomerProfile(ctx, k.Customer(r))
					return err
				}
			},
		},
		{
			ID: "R6", Name: "nested_one_to_many",
			Measures:     "THE HEADLINE: order + customer + items. One LATERAL statement for the generated-SQL variants, four Preload statements for gorm-builder",
			SQLIdentical: false,
			DefaultRate:  800, Window: 14 * time.Second,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, r *rand.Rand) error {
					_, err := s.OrderWithItems(ctx, k.Order(r))
					return err
				}
			},
		},
		{
			ID: "A1", Name: "agg_vendor_revenue",
			Measures: "server-CPU-dominated work; client overhead as a fraction. Included " +
				"precisely because the library barely matters here — a benchmark containing " +
				"only the cases where the ORM looks bad is a biased result set",
			SQLIdentical: true,
			// 5 ops/s over 8 workers, not 60 over 64.
			//
			// The query costs ~300 ms of server time. Offered at 60/s it exceeded the
			// server's capacity by an order of magnitude, so every window reported
			// kept_up=false and a p50 of 7-9 SECONDS. That number was queueing delay,
			// not the library, and it is the same for every variant — the suite was
			// measuring the length of its own backlog.
			//
			// An offered rate above capacity does not measure the system harder; it
			// measures the queue. And 60 dashboard queries a second is not a workload
			// anyone runs.
			DefaultRate: 5, Window: 14 * time.Second, Workers: 8,
			Op: func(s store.Store, _ *keys.Set, _ string) func(context.Context, *rand.Rand) error {
				return func(ctx context.Context, _ *rand.Rand) error {
					_, err := s.VendorRevenue(ctx, keys.RecentWindowStart, 25)
					return err
				}
			},
		},
		{
			ID: "W1", Name: "write_order",
			Measures:     "one explicit transaction, one order plus three items. Every variant opens a transaction because GORM opens one by default",
			SQLIdentical: false,
			Mutating:     true,
			DefaultRate:  400, Window: 15 * time.Second,
			Cleanup: cleanupOrders,
			Op: func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
				var seq atomicSeq
				return func(ctx context.Context, r *rand.Rand) error {
					n := seq.next()
					o := domain.NewOrder{
						CustomerID:        k.Customer(r),
						BillingAddressID:  k.Address(r),
						ShippingAddressID: k.Address(r),
						// Unique per operation and per process: ux_orders_order_no
						// would otherwise make the second repetition fail with a
						// unique violation that looks like a driver error.
						OrderNo:       fmt.Sprintf("%s-%09d", win, n),
						Status:        domain.OrderStatusPending,
						PaymentStatus: domain.PaymentStatusPending,
						CurrencyID:    domain.CurrencyUSD,
						Subtotal:      120000, Tax: 21600, Shipping: 4900, Total: 146500,
						PlacedAt: keys.FixedNow,
						Items:    make([]domain.NewOrderItem, 3),
					}
					for i := range o.Items {
						o.Items[i] = domain.NewOrderItem{
							VariantID: k.Variant(r), ProductID: k.ProductOfVariant(r),
							Quantity: 1, UnitPrice: 40000, LineTotal: 40000,
							ReturnStatus: domain.ReturnStatusNone,
						}
					}
					_, err := s.PlaceOrder(ctx, o)
					return err
				}
			},
		},
	}
}

// WithMixes returns the isolating suites plus one mixed suite per worker count.
//
// The mixed suites are not in All(): All() is the fixed registry that
// docs/PREREGISTRATION.md pins, and the mixed configuration is a parameter chosen
// per run. Keeping them separate means adding a worker count to a run cannot be
// mistaken for adding a suite after seeing data.
func WithMixes(base []Suite, workerCounts []int, readPercent int, rate float64, window time.Duration) []Suite {
	out := append([]Suite{}, base...)
	for _, w := range workerCounts {
		out = append(out, Mixed(MixConfig{
			ReadPercent: readPercent, Workers: w, Rate: rate, Window: window,
		}))
	}
	return out
}

// ByID looks a suite up, for -suite selection.
func ByID(id string) (Suite, bool) {
	for _, s := range All() {
		if s.ID == id {
			return s, true
		}
	}
	return Suite{}, false
}

// cleanupOrders removes everything a write window inserted, identified by the
// window token embedded in order_no.
//
// Deleting by token rather than by "id > watermark" is deliberate: concurrent
// windows would make a watermark ambiguous, and a cleanup that removes another
// window's rows is worse than no cleanup at all.
func cleanupOrders(ctx context.Context, dsn string, since int64) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	// Children first: order_items has a foreign key to orders.
	if _, err := conn.Exec(ctx,
		`DELETE FROM order_items WHERE order_id > $1`, since); err != nil {
		return fmt.Errorf("cleanup order_items: %w", err)
	}
	if _, err := conn.Exec(ctx, `DELETE FROM orders WHERE id > $1`, since); err != nil {
		return fmt.Errorf("cleanup orders: %w", err)
	}
	return nil
}

// Watermark reads the current maximum orders.id, for Cleanup to delete above.
func Watermark(ctx context.Context, dsn string) (int64, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)
	var id int64
	err = conn.QueryRow(ctx, `SELECT coalesce(max(id), 0) FROM orders`).Scan(&id)
	return id, err
}

// atomicSeq gives the write suite a collision-free order number. Workers share
// it, so a plain increment would be a data race and would also produce duplicate
// order numbers under -race-free builds — ux_orders_order_no would then reject
// them, and a unique violation in a write suite reads as a driver error.
type atomicSeq struct{ n atomic.Int64 }

func (a *atomicSeq) next() int64 { return a.n.Add(1) }
