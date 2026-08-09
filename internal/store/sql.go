package store

// The canonical statements.
//
// These are shared by pgx-raw, sqlx-stdlib and gorm-raw so that those three differ
// only in how a row becomes a struct — the SQL is byte-identical, which is what
// makes `sqlx-stdlib − sqlc-stdlib` mean "reflection scan versus generated scan"
// and nothing else.
//
// gorm-builder does NOT use these: it builds its own SQL, which is the point of
// that variant. gorm-raw[builder-sql] replays GORM's captured statements through
// the raw path, which separates "GORM's Go code is slow" from "GORM chose four
// round trips".
//
// Every projection is an explicit column list. `SELECT *` would let GORM decode a
// different number of columns from everyone else — a real difference in bytes on
// the wire that would be attributed to the ORM's scanner.

const (
	// Z1: minimum payload. Not `SELECT 1` as a literal-only statement — it scans
	// into an int32 through each variant's normal read path, so it measures the
	// library's per-call overhead rather than the protocol's.
	SQLPing = `SELECT 1`

	// R1: point read, nine columns, one narrow row.
	SQLCustomerByID = `
SELECT id, email, first_name, last_name, phone, tier,
       lifetime_value_minor, currency_id, marketing_opt_in, created_at, last_login_at
FROM customers
WHERE id = $1 AND deleted_at IS NULL`

	// R2: paged list. ORDER BY (placed_at DESC, id DESC) rather than placed_at
	// alone — a tie on the timestamp would make row order nondeterministic, and
	// the correctness gate compares byte-identical output.
	SQLOrdersByCustomer = `
SELECT id, order_no, customer_id, status, payment_status, currency_id,
       subtotal_minor, discount_minor, tax_minor, shipping_minor, total_minor,
       item_count, placed_at, cancelled_at
FROM orders
WHERE customer_id = $1
ORDER BY placed_at DESC, id DESC
LIMIT $2 OFFSET $3`

	// R3: wide row. Joins vendor and category names so the projection reaches
	// forty columns' worth of decode work, including the array and JSONB probes.
	SQLProductByID = `
SELECT p.id, p.vendor_id, p.category_id, p.sku, p.name, p.description,
       p.status, p.currency_id, p.list_price_minor, p.cost_minor,
       p.weight_grams, p.length_mm, p.width_mm, p.height_mm,
       p.tags, p.attributes, p.created_at, p.updated_at, p.deleted_at,
       v.name AS vendor_name, c.name AS category_name
FROM products p
JOIN vendors v ON v.id = p.vendor_id
JOIN categories c ON c.id = p.category_id
WHERE p.id = $1 AND p.deleted_at IS NULL`

	// R4: nullable-heavy. LEFT JOIN so the address columns are genuinely absent
	// for some customers rather than merely empty.
	SQLCustomerProfile = `
SELECT c.id, c.email, c.first_name, c.last_name, c.phone, c.tier,
       c.created_at, c.last_login_at, c.deleted_at,
       a.id, a.line1, a.line2, a.city, a.region, a.postal_code, a.country
FROM customers c
LEFT JOIN addresses a ON a.customer_id = c.id AND a.is_default
WHERE c.id = $1`

	// R6: the headline. One statement — order, customer and items — via a LATERAL
	// join returning the items as an aggregated array.
	//
	// jsonb_agg with an explicit ORDER BY inside: without it, item order depends on
	// the scan and the golden fixture becomes nondeterministic. The ordering is
	// part of the contract, not a detail.
	//
	// The `::text` cast is load-bearing and was added after the correctness gate
	// caught what happens without it. sqlc cannot infer the type of a LATERAL
	// subquery column, so it emits `interface{}` — and pgx, handed an `interface{}`
	// destination for a jsonb value, unmarshals it *itself* into
	// []interface{}/map[string]interface{}. That is the slowest representation
	// available and it is a completely different decode path from the []byte every
	// other variant receives, so R6 would have been measuring pgx's generic JSON
	// decoder rather than round trips.
	//
	// Casting to text makes sqlc infer `string` and every variant receive the same
	// bytes. It is also simply what a sqlc user writes on hitting this.
	SQLOrderWithItems = `
SELECT o.id, o.order_no, o.customer_id, o.status, o.payment_status, o.currency_id,
       o.subtotal_minor, o.discount_minor, o.tax_minor, o.shipping_minor,
       o.total_minor, o.item_count, o.placed_at, o.cancelled_at,
       c.id, c.email, c.first_name, c.last_name,
       items.payload
FROM orders o
JOIN customers c ON c.id = o.customer_id
LEFT JOIN LATERAL (
    SELECT coalesce(jsonb_agg(jsonb_build_object(
               'id', oi.id,
               'order_id', oi.order_id,
               'product_id', oi.product_id,
               'variant_id', oi.variant_id,
               'product_name', p.name,
               'quantity', oi.quantity,
               'unit_price_minor', oi.unit_price_minor,
               'discount_minor', oi.discount_minor,
               'tax_minor', oi.tax_minor,
               'line_total_minor', oi.line_total_minor,
               'return_status', oi.return_status
           ) ORDER BY oi.id), '[]'::jsonb)::text AS payload
    FROM order_items oi
    JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
) items ON true
WHERE o.id = $1`

	// R6 as GORM's builder would decompose it: the same data in four statements.
	// gorm-raw[builder-sql] replays exactly these.
	SQLOrderRoot = `
SELECT id, order_no, customer_id, status, payment_status, currency_id,
       subtotal_minor, discount_minor, tax_minor, shipping_minor, total_minor,
       item_count, placed_at, cancelled_at
FROM orders WHERE id = $1 ORDER BY id LIMIT 1`

	SQLOrderCustomer = `
SELECT id, email, first_name, last_name FROM customers WHERE id = $1`

	SQLOrderItems = `
SELECT id, order_id, product_id, variant_id, quantity, unit_price_minor,
       discount_minor, tax_minor, line_total_minor, return_status
FROM order_items WHERE order_id = $1 ORDER BY id`

	SQLItemProducts = `
SELECT id, name FROM products WHERE id = ANY($1) ORDER BY id`

	// A1: server-CPU-dominated aggregate, bounded to a window of recent orders.
	//
	// The bound is not decoration. Unbounded, this aggregates every order_item in
	// the database — 36M rows at full scale — which took 7.8 seconds per call at
	// one tenth of that and made the suite time out on every operation in the first
	// cloud run. A suite that cannot complete measures nothing.
	//
	// It is bounded by placed_at rather than by LIMIT because a LIMIT applies after
	// the aggregation and would not reduce the work at all. A recent-window report
	// is also the realistic shape: nobody re-aggregates all history on every
	// request.
	//
	// $1 is the cut-off timestamp, $2 the row limit. The cut-off is derived from
	// the seed epoch, so it selects the same proportion of the data at every scale
	// and the suite costs roughly the same everywhere.
	SQLVendorRevenue = `
SELECT v.id, v.name, v.currency_id,
       count(DISTINCT o.id)                                    AS orders,
       coalesce(sum(oi.quantity), 0)::bigint                   AS items_sold,
       coalesce(sum(oi.line_total_minor), 0)::bigint           AS revenue_minor
FROM vendors v
JOIN products p    ON p.vendor_id = v.id
JOIN order_items oi ON oi.product_id = p.id
JOIN orders o      ON o.id = oi.order_id
WHERE o.placed_at >= $1
GROUP BY v.id, v.name, v.currency_id
ORDER BY revenue_minor DESC, v.id
LIMIT $2`

	// W1: the write path.
	SQLInsertOrder = `
INSERT INTO orders (customer_id, billing_address_id, shipping_address_id, order_no,
                    status, payment_status, currency_id, subtotal_minor,
                    discount_minor, tax_minor, shipping_minor, total_minor,
                    item_count, placed_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$14)
RETURNING id`

	SQLInsertOrderItem = `
INSERT INTO order_items (order_id, variant_id, product_id, quantity,
                         unit_price_minor, discount_minor, tax_minor,
                         line_total_minor, return_status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`
)
