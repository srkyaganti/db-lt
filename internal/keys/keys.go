// Package keys is the frozen parameter set every suite draws from.
//
// Key selection is a measurement decision, not a detail. Drawn uniformly across
// the whole table, a point-lookup suite spends most of its time waiting on
// storage, and the I/O variance swamps every difference between libraries — you
// end up publishing a chart of your disk. Drawn from a small hot set that is
// resident in shared_buffers, the same suite measures what it claims to.
//
// So the hot set is defined once, committed, and identical on both tiers. Suites
// that intentionally read cold say so and are labelled cold-path in the report;
// their variance is the finding rather than a nuisance.
package keys

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"time"

	"github.com/srkyaganti/db-lt/internal/seed"
)

// FixedNow is the timestamp every write suite stamps on new rows.
//
// Not time.Now(). A wall-clock value inside a write makes the inserted data
// differ between runs, which breaks the seed fingerprint and therefore breaks the
// cross-tier comparison that the whole two-tier design rests on.
var FixedNow = seed.Epoch.Add(seed.Window)

// RecentWindowStart bounds the aggregate suite.
//
// Derived from the seed epoch and window rather than from the clock, so it selects
// the same proportion of the data at every scale and on every machine. The last
// 12% of the time span, matching the hot key fraction — the aggregate then costs
// roughly the same at scale 0.002 and at scale 1, instead of growing until it
// times out.
var RecentWindowStart = seed.Epoch.Add(time.Duration(float64(seed.Window) * (1 - seed.HotOrderFraction)))

// Set is the committed key ranges. Ranges rather than explicit id lists: at full
// scale an explicit list of the hot 12% of orders would be about 1.4M integers,
// and committing 11 MB of JSON to make a point about determinism is the wrong
// trade. The ranges are derived from the plan, so they are equally deterministic.
type Set struct {
	SchemaVersion int     `json:"schema_version"`
	Scale         float64 `json:"scale"`
	Seed          uint64  `json:"seed"`

	// Hot ranges, inclusive. The most recent slice of each table, which is what
	// a real workload touches and what fits in cache.
	CustomerLo, CustomerHi int64 `json:"-"`
	OrderLo, OrderHi       int64 `json:"-"`
	ProductLo, ProductHi   int64 `json:"-"`
	VariantLo, VariantHi   int64 `json:"-"`
	AddressLo, AddressHi   int64 `json:"-"`

	Ranges map[string][2]int64 `json:"ranges"`

	// VariantsPerProduct lets the write suite pick a (variant, product) pair that
	// actually corresponds. An independent draw would insert order_items whose
	// product_id is not the variant's parent, and the nested read would then
	// return rows that do not join — a data-integrity bug that looks like a
	// benchmark result.
	VariantsPerProduct int64 `json:"variants_per_product"`
}

// Build derives the hot set from the seed plan.
func Build(p seed.Plan, seedVal uint64) *Set {
	hot := func(n int) (int64, int64) {
		lo := int64(float64(n) * (1 - seed.HotOrderFraction))
		if lo < 1 {
			lo = 1
		}
		return lo, int64(n)
	}
	s := &Set{SchemaVersion: 1, Scale: p.Scale, Seed: seedVal}
	s.CustomerLo, s.CustomerHi = hot(p.Customers)
	s.OrderLo, s.OrderHi = hot(p.Orders)
	s.ProductLo, s.ProductHi = hot(p.Products)
	s.VariantLo, s.VariantHi = hot(p.ProductVariants)
	s.AddressLo, s.AddressHi = hot(p.Addresses)
	s.VariantsPerProduct = int64(p.ProductVariants / p.Products)
	if s.VariantsPerProduct < 1 {
		s.VariantsPerProduct = 1
	}
	s.Ranges = map[string][2]int64{
		"customers":        {s.CustomerLo, s.CustomerHi},
		"orders":           {s.OrderLo, s.OrderHi},
		"products":         {s.ProductLo, s.ProductHi},
		"product_variants": {s.VariantLo, s.VariantHi},
		"addresses":        {s.AddressLo, s.AddressHi},
	}
	return s
}

func (s *Set) WriteFile(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func Load(path string) (*Set, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Set
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	get := func(k string) (int64, int64, error) {
		v, ok := s.Ranges[k]
		if !ok || v[1] < v[0] || v[0] < 1 {
			return 0, 0, fmt.Errorf("key set %s: missing or invalid range for %q", path, k)
		}
		return v[0], v[1], nil
	}
	var e error
	if s.CustomerLo, s.CustomerHi, e = get("customers"); e != nil {
		return nil, e
	}
	if s.OrderLo, s.OrderHi, e = get("orders"); e != nil {
		return nil, e
	}
	if s.ProductLo, s.ProductHi, e = get("products"); e != nil {
		return nil, e
	}
	if s.VariantLo, s.VariantHi, e = get("product_variants"); e != nil {
		return nil, e
	}
	if s.AddressLo, s.AddressHi, e = get("addresses"); e != nil {
		return nil, e
	}
	return &s, nil
}

// Draws. Each takes the calling worker's own RNG — never a shared source.

func (s *Set) Customer(r *rand.Rand) int64 { return pickRange(r, s.CustomerLo, s.CustomerHi) }
func (s *Set) Order(r *rand.Rand) int64    { return pickRange(r, s.OrderLo, s.OrderHi) }
func (s *Set) Product(r *rand.Rand) int64  { return pickRange(r, s.ProductLo, s.ProductHi) }
func (s *Set) Variant(r *rand.Rand) int64  { return pickRange(r, s.VariantLo, s.VariantHi) }
func (s *Set) Address(r *rand.Rand) int64  { return pickRange(r, s.AddressLo, s.AddressHi) }

// ProductOfVariant returns a product guaranteed to be the parent of a variant in
// the same draw range, so the write suite inserts a consistent pair.
func (s *Set) ProductOfVariant(r *rand.Rand) int64 {
	v := s.Variant(r)
	p := (v-1)/s.VariantsPerProduct + 1
	if p < s.ProductLo {
		p = s.ProductLo
	}
	if p > s.ProductHi {
		p = s.ProductHi
	}
	return p
}

func pickRange(r *rand.Rand, lo, hi int64) int64 {
	if hi <= lo {
		return lo
	}
	return lo + r.Int64N(hi-lo+1)
}
