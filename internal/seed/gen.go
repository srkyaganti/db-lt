package seed

import (
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
)

// Stream identifiers. Each table's generator gets its own PCG stream, so tables
// can be produced concurrently without sharing a source — and so adding a table
// does not shift the values every later table produces, which would silently
// invalidate a comparison against an earlier run.
const (
	streamCategories = iota + 1
	streamVendors
	streamWarehouses
	streamCustomers
	streamAddresses
	streamCoupons
	streamProducts
	streamVariants
	streamInventory
	streamMovements
	streamOrders
	streamOrderItems
	streamPayments
	streamShipments
	streamReviews
)

// newRNG returns the generator for one stream. rand/v2's PCG is used rather than
// the legacy top-level functions for two reasons: it is explicitly seedable with
// two words, and there is no shared global to accidentally reach for.
func newRNG(seed uint64, stream uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, stream))
}

// ts spreads a row's timestamp deterministically across the window. Derived from
// the row index rather than drawn randomly, so ids and time are correlated the way
// they are in a real table — which matters because the hot key set is defined as
// "the most recent N%", and that phrase is meaningless if time is uncorrelated
// with id.
func ts(idx, total int, jitter *rand.Rand) time.Time {
	if total <= 1 {
		return Epoch
	}
	frac := float64(idx) / float64(total-1)
	base := Epoch.Add(time.Duration(frac * float64(Window)))
	// A few minutes of jitter so timestamps are not perfectly uniform, but never
	// enough to reorder rows relative to their ids.
	return base.Add(time.Duration(jitter.IntN(240)) * time.Second)
}

// Deterministic corpora. Small, embedded, and fixed — a wordlist that changes
// between runs changes every generated string and therefore every checksum.
var (
	firstNames = []string{
		"Ada", "Grace", "Alan", "Edsger", "Barbara", "Donald", "Ken", "Dennis",
		"Margaret", "Katherine", "Linus", "Rob", "Anita", "Radia", "Leslie", "Frances",
	}
	lastNames = []string{
		"Lovelace", "Hopper", "Turing", "Dijkstra", "Liskov", "Knuth", "Thompson",
		"Ritchie", "Hamilton", "Johnson", "Torvalds", "Pike", "Borg", "Perlman",
		"Lamport", "Allen",
	}
	cities = []string{
		"Hyderabad", "Bengaluru", "Chennai", "Pune", "Mumbai", "Delhi",
		"Amsterdam", "Dublin", "Lisbon", "Berlin", "Toronto", "Austin",
	}
	countries  = []string{"IN", "NL", "IE", "PT", "DE", "CA", "US", "GB", "JP", "AU"}
	regions    = []string{"TS", "KA", "TN", "MH", "DL", "NH", "LN", "ON", "TX", "CA"}
	carriers   = []string{"Bluedart", "DHL", "FedEx", "UPS", "IndiaPost", "Aramex"}
	adjectives = []string{
		"Compact", "Rugged", "Silent", "Modular", "Precision", "Adaptive",
		"Thermal", "Wireless", "Portable", "Industrial", "Ultralight", "Reinforced",
	}
	nouns = []string{
		"Router", "Sensor", "Bracket", "Enclosure", "Actuator", "Regulator",
		"Adapter", "Manifold", "Coupler", "Bearing", "Cartridge", "Transducer",
	}
	tagPool = []string{
		"sale", "new", "refurbished", "bulk", "fragile", "hazmat", "oversized",
		"clearance", "preorder", "bestseller", "eco", "warranty",
	}
	optionLabels = []string{
		"Black / S", "Black / M", "Black / L", "Blue / S", "Blue / M", "Blue / L",
		"Grey / M", "Grey / L", "Red / M", "White / L",
	}
	// A fixed 380-byte-ish paragraph body, kept deliberately under the 2 KB TOAST
	// threshold. See docs/DATATYPES.md: a TOASTed value costs a second server-side
	// heap access plus decompression, which is real, large, and entirely orthogonal
	// to the Go driver under test.
	loremWords = []string{
		"assembly", "tolerance", "bracket", "housing", "aligned", "torque", "fitted",
		"anodised", "gasket", "clearance", "spindle", "bushing", "tempered", "seal",
		"machined", "flange", "chamfer", "retainer", "thread", "shim", "collar",
		"ferrule", "washer", "detent", "bearing", "pivot", "spacer", "grommet",
	}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

// prose builds a body of roughly n bytes from the fixed word list.
func prose(r *rand.Rand, n int) string {
	buf := make([]byte, 0, n+12)
	for len(buf) < n {
		if len(buf) > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, pick(r, loremWords)...)
	}
	buf[0] -= 32 // capitalise
	return string(append(buf, '.'))
}

// weightedEnum draws an enum member from a fixed distribution. Distributions are
// written down rather than uniform because a uniform status column would make the
// status-queue suite's index selectivity unrealistic, and selectivity drives plan
// choice.
func weightedEnum(r *rand.Rand, weights []int) int16 {
	total := 0
	for _, w := range weights {
		total += w
	}
	n := r.IntN(total)
	for i, w := range weights {
		if n < w {
			return int16(i)
		}
		n -= w
	}
	return int16(len(weights) - 1)
}

// Distributions. Index 0 (unspecified) always has weight 0 — it must never appear
// in generated data, because its whole purpose is to mean "nobody set this".
var (
	orderStatusW    = []int{0, 12, 22, 8, 14, 36, 5, 3}
	paymentStatusW  = []int{0, 10, 8, 70, 6, 4, 2}
	paymentMethodW  = []int{0, 52, 14, 20, 6, 5, 3}
	shipmentStatusW = []int{0, 8, 9, 18, 10, 54, 1}
	productStatusW  = []int{0, 6, 78, 12, 4}
	customerTierW   = []int{0, 62, 22, 12, 4}
	addressTypeW    = []int{0, 28, 46, 26}
	discountTypeW   = []int{0, 55, 35, 10}
	movementTypeW   = []int{0, 18, 58, 6, 8, 5, 5}
	returnStatusW   = []int{0, 92, 3, 2, 2, 1}
	moderationW     = []int{0, 7, 86, 5, 2}
	currencyW       = []int{0, 46, 18, 10, 6, 12, 4, 4}
)

// Assert at init that every distribution matches its enum's member count. A
// distribution that is one short silently makes the last member unreachable, and
// a distribution that is one long silently generates an out-of-range value that
// the foreign key then rejects with a confusing error at COPY time.
func init() {
	check := func(name string, w []int, n int) {
		if len(w) != n {
			panic(fmt.Sprintf("seed: %s distribution has %d weights but the enum has %d members",
				name, len(w), n))
		}
		if w[0] != 0 {
			panic(fmt.Sprintf("seed: %s gives weight %d to unspecified; it must be 0", name, w[0]))
		}
	}
	check("order_status", orderStatusW, len(domain.OrderStatusValues))
	check("payment_status", paymentStatusW, len(domain.PaymentStatusValues))
	check("payment_method", paymentMethodW, len(domain.PaymentMethodValues))
	check("shipment_status", shipmentStatusW, len(domain.ShipmentStatusValues))
	check("product_status", productStatusW, len(domain.ProductStatusValues))
	check("customer_tier", customerTierW, len(domain.CustomerTierValues))
	check("address_type", addressTypeW, len(domain.AddressTypeValues))
	check("discount_type", discountTypeW, len(domain.DiscountTypeValues))
	check("inventory_movement_type", movementTypeW, len(domain.InventoryMovementTypeValues))
	check("return_status", returnStatusW, len(domain.ReturnStatusValues))
	check("review_moderation_status", moderationW, len(domain.ReviewModerationStatusValues))
	check("currency", currencyW, len(domain.CurrencyValues))
}
