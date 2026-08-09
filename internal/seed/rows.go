package seed

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// Row generators. Each returns a pgx.CopyFromSource-compatible slice of []any in
// the column order declared alongside it.
//
// Binary COPY, not INSERT. At full scale this is 147M rows; a per-row INSERT round
// trip would take days, and a multi-row INSERT still pays parse and plan per batch.
// CopyFrom streams the binary protocol and is the only realistic option — it is
// also why ids are supplied explicitly and the identity sequences are reset
// afterwards.

type Table struct {
	Name    string
	Columns []string
	Rows    func(p Plan, seed uint64, emit func([]any) error) error
	Count   func(p Plan) int
}

// Tables is the load order. Parents before children: the enum reference tables are
// already present from migration 0002, and the non-enum foreign keys are added
// after COPY by migration 0005, but load order still matters for the FK validation
// pass that follows.
func Tables() []Table {
	return []Table{
		{"categories", catCols, genCategories, func(p Plan) int { return p.Categories }},
		{"vendors", vendorCols, genVendors, func(p Plan) int { return p.Vendors }},
		{"warehouses", warehouseCols, genWarehouses, func(p Plan) int { return p.Warehouses }},
		{"customers", customerCols, genCustomers, func(p Plan) int { return p.Customers }},
		{"addresses", addressCols, genAddresses, func(p Plan) int { return p.Addresses }},
		{"coupons", couponCols, genCoupons, func(p Plan) int { return p.Coupons }},
		{"products", productCols, genProducts, func(p Plan) int { return p.Products }},
		{"product_variants", variantCols, genVariants, func(p Plan) int { return p.ProductVariants }},
		{"inventory", inventoryCols, genInventory, func(p Plan) int { return p.Inventory }},
		{"orders", orderCols, genOrders, func(p Plan) int { return p.Orders }},
		{"order_items", orderItemCols, genOrderItems, func(p Plan) int { return p.OrderItems }},
		{"payments", paymentCols, genPayments, func(p Plan) int { return p.Payments }},
		{"shipments", shipmentCols, genShipments, func(p Plan) int { return p.Shipments }},
		{"inventory_movements", movementCols, genMovements, func(p Plan) int { return p.Movements }},
		{"reviews", reviewCols, genReviews, func(p Plan) int { return p.Reviews }},
	}
}

// ---------------------------------------------------------------------------

var catCols = []string{"id", "parent_id", "slug", "name", "depth", "path", "created_at"}

func genCategories(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamCategories)
	roots := p.Categories / 200
	if roots < 1 {
		roots = 1
	}
	for i := 1; i <= p.Categories; i++ {
		var parent any
		depth, path := int16(0), fmt.Sprintf("/%d", i)
		if i > roots {
			pid := int64(1 + r.IntN(roots))
			parent = pid
			depth = 1
			path = fmt.Sprintf("/%d/%d", pid, i)
		}
		name := fmt.Sprintf("%s %s", pick(r, adjectives), pick(r, nouns))
		if err := emit([]any{
			int64(i), parent, fmt.Sprintf("cat-%06d", i), name, depth, path,
			ts(i, p.Categories, r),
		}); err != nil {
			return err
		}
	}
	return nil
}

var vendorCols = []string{"id", "slug", "name", "contact_email", "contact_phone",
	"rating_centi", "currency_id", "onboarded_at"}

func genVendors(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamVendors)
	for i := 1; i <= p.Vendors; i++ {
		var phone any
		if r.IntN(100) >= 18 {
			phone = fmt.Sprintf("+91-%010d", r.IntN(1_000_000_000))
		}
		if err := emit([]any{
			int64(i), fmt.Sprintf("vendor-%06d", i),
			fmt.Sprintf("%s %s Supply", pick(r, adjectives), pick(r, nouns)),
			fmt.Sprintf("ops+%06d@vendor.example", i),
			phone,
			int16(150 + r.IntN(351)),
			weightedEnum(r, currencyW),
			ts(i, p.Vendors, r),
		}); err != nil {
			return err
		}
	}
	return nil
}

var warehouseCols = []string{"id", "code", "name", "country", "region", "created_at"}

func genWarehouses(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamWarehouses)
	for i := 1; i <= p.Warehouses; i++ {
		if err := emit([]any{
			int64(i), fmt.Sprintf("WH-%03d", i),
			fmt.Sprintf("%s Distribution Centre", cities[(i-1)%len(cities)]),
			countries[(i-1)%len(countries)], regions[(i-1)%len(regions)],
			ts(i, p.Warehouses, r),
		}); err != nil {
			return err
		}
	}
	return nil
}

var customerCols = []string{"id", "email", "first_name", "last_name", "phone", "tier",
	"lifetime_value_minor", "currency_id", "marketing_opt_in", "created_at", "updated_at",
	"last_login_at", "deleted_at"}

func genCustomers(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamCustomers)
	for i := 1; i <= p.Customers; i++ {
		created := ts(i, p.Customers, r)
		// Null fractions are fixed by construction, not left to chance: the
		// nullable-heavy suite's whole purpose is to compare a known mix of
		// present and absent values across three type families.
		var phone, lastLogin, deleted any
		if r.IntN(100) >= 22 {
			phone = fmt.Sprintf("+91-%010d", r.IntN(1_000_000_000))
		}
		if r.IntN(100) >= 31 {
			lastLogin = created.Add(time.Duration(r.IntN(60*24)) * time.Hour)
		}
		// Soft-deleted rows exist, but never inside the hot key range.
		//
		// Every read predicate includes `deleted_at IS NULL`, so a soft-deleted row
		// in the hot set turns roughly one operation in fifty into a not-found —
		// which is a *different amount of work* from a successful read. Variants
		// would then be timed on subtly different workloads, and a variant that
		// happened to draw more misses would look faster. Confining deletions to
		// the cold tail keeps the soft-delete predicate in every query plan (which
		// is the point of having it) while keeping the measured operation uniform.
		if i < hotFloor(p.Customers) && r.IntN(100) < 2 {
			deleted = created.Add(90 * 24 * time.Hour)
		}
		if err := emit([]any{
			int64(i), fmt.Sprintf("customer%08d@example.invalid", i),
			pick(r, firstNames), pick(r, lastNames), phone,
			weightedEnum(r, customerTierW),
			int64(r.IntN(5_000_00)),
			weightedEnum(r, currencyW),
			r.IntN(100) < 41,
			created, created, lastLogin, deleted,
		}); err != nil {
			return err
		}
	}
	return nil
}

var addressCols = []string{"id", "customer_id", "address_type", "line1", "line2",
	"city", "region", "postal_code", "country", "is_default", "created_at"}

func genAddresses(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamAddresses)
	for i := 1; i <= p.Addresses; i++ {
		// Deterministic assignment rather than random, so every customer is
		// guaranteed at least one address. orders.billing_address_id points at
		// addresses, and a customer with none would make that FK unsatisfiable.
		cust := int64((i-1)%p.Customers) + 1
		var line2 any
		if r.IntN(100) >= 55 {
			line2 = fmt.Sprintf("Unit %d", 1+r.IntN(400))
		}
		ci := r.IntN(len(cities))
		if err := emit([]any{
			int64(i), cust, weightedEnum(r, addressTypeW),
			fmt.Sprintf("%d %s Road", 1+r.IntN(999), pick(r, nouns)),
			line2, cities[ci], regions[ci%len(regions)],
			fmt.Sprintf("%06d", 100000+r.IntN(800000)),
			countries[ci%len(countries)],
			i <= p.Customers,
			ts(i, p.Addresses, r),
		}); err != nil {
			return err
		}
	}
	return nil
}

var couponCols = []string{"id", "code", "discount_type", "amount_minor", "percent_bp",
	"currency_id", "max_redemptions", "redemptions", "valid_from", "valid_until"}

func genCoupons(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamCoupons)
	for i := 1; i <= p.Coupons; i++ {
		dt := weightedEnum(r, discountTypeW)
		// ck_coupons_one_amount requires exactly one of the two to be non-null.
		var amount, pct any
		if dt == 2 {
			amount = int64(100 + r.IntN(20_000))
		} else {
			pct = int32(500 + r.IntN(3_000))
		}
		from := ts(i, p.Coupons, r)
		var until any
		if r.IntN(100) >= 30 {
			until = from.Add(time.Duration(30+r.IntN(300)) * 24 * time.Hour)
		}
		maxRed := int32(100 + r.IntN(10_000))
		if err := emit([]any{
			int64(i), fmt.Sprintf("SAVE%07d", i), dt, amount, pct,
			weightedEnum(r, currencyW), maxRed, int32(r.IntN(int(maxRed))),
			from, until,
		}); err != nil {
			return err
		}
	}
	return nil
}

var productCols = []string{"id", "vendor_id", "category_id", "sku", "name", "description",
	"status", "currency_id", "list_price_minor", "cost_minor", "weight_grams",
	"length_mm", "width_mm", "height_mm", "tags", "attributes",
	"created_at", "updated_at", "deleted_at"}

func genProducts(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamProducts)
	for i := 1; i <= p.Products; i++ {
		created := ts(i, p.Products, r)
		list := int64(500 + r.IntN(500_000))

		nTags := 3 + r.IntN(4)
		tags := make([]string, nTags)
		for j := range tags {
			tags[j] = tagPool[(i+j*7)%len(tagPool)]
		}

		// ~230 bytes of JSONB. Built by hand rather than through encoding/json so
		// the bytes are byte-stable across Go versions; map iteration order would
		// otherwise change the checksum.
		attrs := fmt.Sprintf(
			`{"colour":"%s","material":"%s","origin":"%s","warranty_months":%d,`+
				`"certified":%t,"batch":"%s","grade":%d,"finish":"%s","rohs":%t,"lead_days":%d}`,
			pick(r, tagPool), pick(r, nouns), pick(r, countries), 6+r.IntN(54),
			r.IntN(2) == 0, fmt.Sprintf("B%08d", r.IntN(99_999_999)), 1+r.IntN(5),
			pick(r, adjectives), r.IntN(2) == 0, 1+r.IntN(60))

		var deleted any
		if i < hotFloor(p.Products) && r.IntN(100) < 2 {
			deleted = created.Add(120 * 24 * time.Hour)
		}
		if err := emit([]any{
			int64(i),
			int64(1 + r.IntN(p.Vendors)),
			int64(1 + r.IntN(p.Categories)),
			fmt.Sprintf("SKU-%08d", i),
			fmt.Sprintf("%s %s %s", pick(r, adjectives), pick(r, nouns), sizeSuffix(r)),
			prose(r, 360),
			weightedEnum(r, productStatusW),
			weightedEnum(r, currencyW),
			list, list * int64(40+r.IntN(35)) / 100,
			int32(50 + r.IntN(20_000)),
			int32(20 + r.IntN(600)), int32(20 + r.IntN(400)), int32(10 + r.IntN(300)),
			tags, []byte(attrs),
			created, created, deleted,
		}); err != nil {
			return err
		}
	}
	return nil
}

// hotFloor is the first id of the hot key range for a table of n rows. Kept in
// step with keys.Build by TestHotRangeHasNoSoftDeletes.
func hotFloor(n int) int {
	lo := int(float64(n) * (1 - HotOrderFraction))
	if lo < 1 {
		lo = 1
	}
	return lo
}

// sizeSuffix gives the product-search suite something with realistic selectivity
// to match against. The terms it searches for are drawn from this same fixed list,
// so the ILIKE hit rate is a property of the data rather than of luck.
func sizeSuffix(r *rand.Rand) string {
	return []string{"Pro", "Air", "Max", "Ultra", "Mini", "Lite", "Plus", "SE"}[r.IntN(8)]
}

var variantCols = []string{"id", "product_id", "sku", "option_label",
	"price_delta_minor", "weight_grams", "barcode", "position", "created_at"}

func genVariants(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamVariants)
	perProduct := p.ProductVariants / p.Products
	if perProduct < 1 {
		perProduct = 1
	}
	id := int64(0)
	for prod := 1; prod <= p.Products && int(id) < p.ProductVariants; prod++ {
		for k := 0; k < perProduct && int(id) < p.ProductVariants; k++ {
			id++
			var barcode any
			if r.IntN(100) >= 18 {
				barcode = fmt.Sprintf("%013d", r.Int64N(9_999_999_999_999))
			}
			if err := emit([]any{
				id, int64(prod),
				fmt.Sprintf("SKU-%08d-%02d", prod, k),
				optionLabels[k%len(optionLabels)],
				int64(r.IntN(5_000)) - 1_000,
				int32(50 + r.IntN(20_000)),
				barcode, int16(k),
				ts(int(id), p.ProductVariants, r),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

var inventoryCols = []string{"id", "variant_id", "warehouse_id", "on_hand", "reserved",
	"reorder_point", "updated_at"}

func genInventory(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamInventory)
	// ux_inventory_variant_wh is unique on (variant_id, warehouse_id), so the pair
	// is walked deterministically rather than drawn — a random draw would collide
	// and the COPY would fail partway through with a unique violation.
	perVariant := p.Inventory / p.ProductVariants
	if perVariant < 1 {
		perVariant = 1
	}
	id := int64(0)
	for v := 1; v <= p.ProductVariants && int(id) < p.Inventory; v++ {
		for k := 0; k < perVariant && int(id) < p.Inventory; k++ {
			id++
			wh := int64((v+k)%p.Warehouses) + 1
			onHand := int32(r.IntN(500))
			if err := emit([]any{
				id, int64(v), wh, onHand, int32(r.IntN(int(onHand) + 1)),
				int32(10 + r.IntN(90)), ts(int(id), p.Inventory, r),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

var orderCols = []string{"id", "customer_id", "billing_address_id", "shipping_address_id",
	"coupon_id", "order_no", "status", "payment_status", "currency_id",
	"subtotal_minor", "discount_minor", "tax_minor", "shipping_minor", "total_minor",
	"item_count", "placed_at", "updated_at", "cancelled_at", "note"}

func genOrders(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamOrders)
	itemsPerOrder := p.OrderItems / p.Orders
	if itemsPerOrder < 1 {
		itemsPerOrder = 1
	}
	for i := 1; i <= p.Orders; i++ {
		placed := ts(i, p.Orders, r)

		// Orders in the hot range reference customers in the hot range.
		//
		// Not cosmetic. Soft-deleted customers exist in the cold tail, and GORM's
		// gorm.DeletedAt field makes Preload("Customer") append `deleted_at IS
		// NULL` — so a hot order pointing at a deleted customer returns a populated
		// customer through the LATERAL query and an empty one through Preload. The
		// two are both correct for their own semantics, and comparing them would
		// mean the correctness gate is comparing soft-delete conventions rather
		// than library behaviour.
		//
		// It is also realistic: recent orders come from active accounts.
		var cust int64
		if i >= hotFloor(p.Orders) {
			lo := int64(hotFloor(p.Customers))
			cust = lo + int64(r.IntN(p.Customers-int(lo)+1))
		} else {
			cust = int64(1 + r.IntN(p.Customers))
		}
		addr := int64(1 + r.IntN(p.Addresses))

		var coupon any
		if r.IntN(100) >= 82 {
			coupon = int64(1 + r.IntN(p.Coupons))
		}
		status := weightedEnum(r, orderStatusW)
		var cancelled any
		if status == 6 {
			cancelled = placed.Add(time.Duration(1+r.IntN(72)) * time.Hour)
		}
		var note any
		if r.IntN(100) >= 88 {
			note = prose(r, 40)
		}

		subtotal := int64(1_000 + r.IntN(400_000))
		discount := int64(0)
		if coupon != nil {
			discount = subtotal * int64(5+r.IntN(20)) / 100
		}
		tax := (subtotal - discount) * 18 / 100
		shipping := int64(0)
		if subtotal < 100_000 {
			shipping = 4_900
		}

		if err := emit([]any{
			int64(i), cust, addr, addr, coupon,
			fmt.Sprintf("ORD-%010d", i),
			status, weightedEnum(r, paymentStatusW), weightedEnum(r, currencyW),
			subtotal, discount, tax, shipping, subtotal - discount + tax + shipping,
			int32(itemsPerOrder), placed, placed, cancelled, note,
		}); err != nil {
			return err
		}
	}
	return nil
}

var orderItemCols = []string{"id", "order_id", "variant_id", "product_id", "quantity",
	"unit_price_minor", "discount_minor", "tax_minor", "line_total_minor", "return_status"}

func genOrderItems(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamOrderItems)
	perOrder := p.OrderItems / p.Orders
	if perOrder < 1 {
		perOrder = 1
	}
	perProduct := p.ProductVariants / p.Products
	if perProduct < 1 {
		perProduct = 1
	}
	id := int64(0)
	for o := 1; o <= p.Orders && int(id) < p.OrderItems; o++ {
		for k := 0; k < perOrder && int(id) < p.OrderItems; k++ {
			id++
			variant := int64(1 + r.IntN(p.ProductVariants))
			// product_id must be the variant's actual parent, not an independent
			// draw: the nested read joins through both, and an inconsistent pair
			// would make the join return rows that do not correspond.
			product := (variant-1)/int64(perProduct) + 1
			if product > int64(p.Products) {
				product = int64(p.Products)
			}
			qty := int32(1 + r.IntN(5))
			unit := int64(500 + r.IntN(200_000))
			disc := int64(0)
			if r.IntN(100) < 18 {
				disc = unit * int64(5+r.IntN(15)) / 100
			}
			line := (unit - disc) * int64(qty)
			if err := emit([]any{
				id, int64(o), variant, product, qty, unit, disc,
				line * 18 / 100, line, weightedEnum(r, returnStatusW),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

var paymentCols = []string{"id", "order_id", "method", "status", "currency_id",
	"amount_minor", "fee_minor", "processor_ref", "authorized_at", "captured_at",
	"failure_code", "created_at"}

func genPayments(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamPayments)
	for i := 1; i <= p.Payments; i++ {
		order := int64((i-1)%p.Orders) + 1
		created := ts(i, p.Payments, r)
		status := weightedEnum(r, paymentStatusW)
		var auth, captured, failure any
		if r.IntN(100) >= 6 {
			auth = created.Add(time.Duration(r.IntN(600)) * time.Second)
		}
		if r.IntN(100) >= 11 {
			captured = created.Add(time.Duration(600+r.IntN(3600)) * time.Second)
		}
		if r.IntN(100) < 4 {
			failure = []string{"card_declined", "insufficient_funds", "expired_card", "do_not_honour"}[r.IntN(4)]
		}
		amount := int64(1_000 + r.IntN(500_000))
		if err := emit([]any{
			int64(i), order, weightedEnum(r, paymentMethodW), status,
			weightedEnum(r, currencyW), amount, amount * 29 / 1000,
			fmt.Sprintf("pi_%016x", r.Uint64()),
			auth, captured, failure, created,
		}); err != nil {
			return err
		}
	}
	return nil
}

var shipmentCols = []string{"id", "order_id", "warehouse_id", "status", "carrier",
	"tracking_no", "weight_grams", "cost_minor", "currency_id", "tracking_events",
	"shipped_at", "delivered_at", "created_at"}

func genShipments(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamShipments)
	for i := 1; i <= p.Shipments; i++ {
		order := int64((i-1)%p.Orders) + 1
		created := ts(i, p.Shipments, r)
		var tracking, shipped, delivered any
		if r.IntN(100) >= 9 {
			tracking = fmt.Sprintf("%s%012d", pick(r, carriers)[:2], r.Int64N(999_999_999_999))
		}
		if r.IntN(100) >= 14 {
			shipped = created.Add(time.Duration(2+r.IntN(48)) * time.Hour)
		}
		if r.IntN(100) >= 26 {
			delivered = created.Add(time.Duration(48+r.IntN(120)) * time.Hour)
		}
		// ~240 bytes: a three-element array of objects, the larger JSONB probe.
		ev := fmt.Sprintf(
			`[{"at":"%s","code":"picked_up","hub":"%s"},`+
				`{"at":"%s","code":"in_transit","hub":"%s"},`+
				`{"at":"%s","code":"out_for_delivery","hub":"%s"}]`,
			created.Format(time.RFC3339), pick(r, cities),
			created.Add(24*time.Hour).Format(time.RFC3339), pick(r, cities),
			created.Add(48*time.Hour).Format(time.RFC3339), pick(r, cities))
		if err := emit([]any{
			int64(i), order, int64(1 + r.IntN(p.Warehouses)),
			weightedEnum(r, shipmentStatusW), pick(r, carriers), tracking,
			int32(100 + r.IntN(30_000)), int64(4_900 + r.IntN(20_000)),
			weightedEnum(r, currencyW), []byte(ev),
			shipped, delivered, created,
		}); err != nil {
			return err
		}
	}
	return nil
}

var movementCols = []string{"id", "variant_id", "warehouse_id", "movement_type",
	"delta", "order_id", "occurred_at"}

func genMovements(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamMovements)
	for i := 1; i <= p.Movements; i++ {
		var order any
		if r.IntN(100) >= 40 {
			order = int64(1 + r.IntN(p.Orders))
		}
		mt := weightedEnum(r, movementTypeW)
		delta := int32(1 + r.IntN(50))
		if mt == 2 || mt == 6 {
			delta = -delta
		}
		if err := emit([]any{
			int64(i), int64(1 + r.IntN(p.ProductVariants)),
			int64(1 + r.IntN(p.Warehouses)), mt, delta, order,
			ts(i, p.Movements, r),
		}); err != nil {
			return err
		}
	}
	return nil
}

var reviewCols = []string{"id", "product_id", "customer_id", "order_item_id", "rating",
	"moderation_status", "title", "body", "helpful_votes", "created_at"}

func genReviews(p Plan, seed uint64, emit func([]any) error) error {
	r := newRNG(seed, streamReviews)
	for i := 1; i <= p.Reviews; i++ {
		var item any
		if r.IntN(100) >= 35 {
			item = int64(1 + r.IntN(p.OrderItems))
		}
		if err := emit([]any{
			int64(i), int64(1 + r.IntN(p.Products)), int64(1 + r.IntN(p.Customers)),
			item, int16(1 + r.IntN(5)), weightedEnum(r, moderationW),
			fmt.Sprintf("%s %s", pick(r, adjectives), pick(r, nouns)),
			prose(r, 360), int32(r.IntN(400)),
			ts(i, p.Reviews, r),
		}); err != nil {
			return err
		}
	}
	return nil
}
