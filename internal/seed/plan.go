// Package seed builds the dataset. Deterministically: the same seed and scale
// produce byte-identical rows on any machine, which is what makes "both tiers hold
// the same data" a verified fact rather than an assumption.
//
// Two properties are load-bearing and easy to lose:
//
//  1. **No wall clock, anywhere.** Every timestamp is derived arithmetically from a
//     fixed epoch. The private harness this replaces called time.Now() in four
//     places, so re-seeding produced different data and any cross-run comparison
//     was quietly invalid.
//
//  2. **One *rand.Rand per generator goroutine, never shared.** math/rand's Rand is
//     not goroutine-safe; sharing one is a data race that also destroys seed
//     determinism, which is how the old harness's -seed flag stopped reproducing.
//     Each table stream gets rand.NewPCG(seed, streamID).
package seed

import (
	"fmt"
	"time"
)

// Epoch anchors every generated timestamp. Fixed, never time.Now().
var Epoch = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

// Window is the span timestamps are spread across.
const Window = 720 * 24 * time.Hour

// Plan is the row count for every table at a given scale. Nothing anywhere
// hardcodes a count: suites derive their parameters from the committed key set,
// and env.json records the plan that produced a run.
type Plan struct {
	Scale float64

	Categories      int
	Vendors         int
	Warehouses      int
	Customers       int
	Addresses       int
	Coupons         int
	Products        int
	ProductVariants int
	Inventory       int
	Movements       int
	Orders          int
	OrderItems      int
	Payments        int
	Shipments       int
	Reviews         int
}

// Full is the publishable dataset: about 147M rows and roughly 29 GB on disk.
//
// The size is chosen so the whole dataset does NOT fit in shared_buffers on the
// benchmark database instance — about 3.6x over. A dataset that fits entirely in
// cache measures a different system. At the same time the *hot* key set, which the
// point-lookup suites draw from, is deliberately small enough to be resident, so
// I/O variance does not swamp the driver signal. Suites that intentionally read
// cold are labelled cold-path in the report and their variance is the finding.
var Full = Plan{
	Scale:           1,
	Categories:      2_000,
	Vendors:         20_000,
	Warehouses:      24,
	Customers:       3_000_000,
	Addresses:       4_500_000,
	Coupons:         50_000,
	Products:        2_000_000,
	ProductVariants: 6_000_000,
	Inventory:       12_000_000,
	Movements:       40_000_000,
	Orders:          12_000_000,
	OrderItems:      36_000_000,
	Payments:        12_600_000,
	Shipments:       11_000_000,
	Reviews:         6_000_000,
}

// At scales Full down. Ratios are preserved so a small run exercises the same join
// fan-outs — a scaled dataset where orders shrink but order_items do not would
// change the shape of the nested read, which is the suite that carries the post.
//
// Every table keeps a floor, because a dimension table with zero rows makes its
// foreign keys unsatisfiable and the failure looks like a seeder bug.
func At(scale float64) (Plan, error) {
	if scale <= 0 || scale > 1 {
		return Plan{}, fmt.Errorf("scale must be in (0, 1], got %g", scale)
	}
	f := Full
	p := Plan{
		Scale:      scale,
		Categories: scaleTo(f.Categories, scale, 64),
		Vendors:    scaleTo(f.Vendors, scale, 64),
		Warehouses: scaleTo(f.Warehouses, scale, 4),
		Customers:  scaleTo(f.Customers, scale, 256),
		Coupons:    scaleTo(f.Coupons, scale, 32),
		Products:   scaleTo(f.Products, scale, 256),
	}
	// Dependent tables are derived from their parent's *scaled* count so the
	// fan-out ratios hold exactly, rather than each being scaled independently
	// and drifting apart at small scales.
	p.Addresses = p.Customers * f.Addresses / f.Customers
	p.ProductVariants = p.Products * f.ProductVariants / f.Products
	p.Inventory = p.ProductVariants * 2
	p.Orders = p.Customers * f.Orders / f.Customers
	p.OrderItems = p.Orders * f.OrderItems / f.Orders
	p.Payments = p.Orders * f.Payments / f.Orders
	p.Shipments = p.Orders * f.Shipments / f.Orders
	p.Movements = p.OrderItems * f.Movements / f.OrderItems
	p.Reviews = p.Products * f.Reviews / f.Products
	return p, nil
}

func scaleTo(full int, scale float64, floor int) int {
	n := int(float64(full) * scale)
	if n < floor {
		n = floor
	}
	if n > full {
		n = full
	}
	return n
}

// TotalRows is reported in env.json and used by the budget projector.
func (p Plan) TotalRows() int {
	return p.Categories + p.Vendors + p.Warehouses + p.Customers + p.Addresses +
		p.Coupons + p.Products + p.ProductVariants + p.Inventory + p.Movements +
		p.Orders + p.OrderItems + p.Payments + p.Shipments + p.Reviews
}

// Publishable reports whether a run against this plan may be tagged and quoted.
// A smoke run cannot support a p99, and a result file that does not say so is how
// a 42-millisecond sample ends up in a blog post.
func (p Plan) Publishable() bool { return p.Scale == 1 }

// HotOrderFraction is the share of the most recent orders that point-lookup suites
// draw their parameters from. Uncontrolled key selection would make every suite an
// I/O-variance measurement rather than a driver measurement.
const HotOrderFraction = 0.12
