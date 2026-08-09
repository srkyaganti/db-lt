-- Readability views. Nothing in the benchmark reads these.
--
-- Storing enums as SMALLINT costs one thing: `SELECT * FROM orders` in psql shows
-- you `status = 4` and you have to go looking. These views buy that back by
-- joining the reference tables, so the data is legible without putting text in
-- the fact tables and without any variant paying to decode it.
--
-- They exist because "use integers, they're faster" is only an honest
-- recommendation if you also show the ergonomic cost and how to pay it down. If a
-- suite ever reads one of these, that is a bug -- `make verify` asserts no
-- captured statement references a v_ relation.

CREATE VIEW v_enum_catalog AS
SELECT 'order_status'            AS enum_name, id, code, label FROM enum_order_status
UNION ALL SELECT 'payment_status',            id, code, label FROM enum_payment_status
UNION ALL SELECT 'payment_method',            id, code, label FROM enum_payment_method
UNION ALL SELECT 'shipment_status',           id, code, label FROM enum_shipment_status
UNION ALL SELECT 'product_status',            id, code, label FROM enum_product_status
UNION ALL SELECT 'customer_tier',             id, code, label FROM enum_customer_tier
UNION ALL SELECT 'address_type',              id, code, label FROM enum_address_type
UNION ALL SELECT 'discount_type',             id, code, label FROM enum_discount_type
UNION ALL SELECT 'inventory_movement_type',   id, code, label FROM enum_inventory_movement_type
UNION ALL SELECT 'return_status',             id, code, label FROM enum_return_status
UNION ALL SELECT 'review_moderation_status',  id, code, label FROM enum_review_moderation_status
UNION ALL SELECT 'currency',                  id, code, label FROM enum_currency;

COMMENT ON VIEW v_enum_catalog IS
    'Every enum member in one place. TestEnumsMatchDatabase compares this against '
    'testdata/golden/enum_catalog.json, so Go constants and database rows cannot drift.';

CREATE VIEW v_orders AS
SELECT o.id,
       o.order_no,
       o.customer_id,
       os.code  AS status,
       ps.code  AS payment_status,
       cur.code AS currency,
       -- Money is stored in minor units; the exponent lives on the currency, so
       -- the display conversion happens here rather than on the fact row.
       --
       -- `10::numeric ^ exponent`, not `power(10, exponent)`: power() returns
       -- double precision, which would make every money column in this view a
       -- float. Rendering money as a float in the one place built to keep money
       -- off floats would be a poor advertisement for the argument.
       (o.subtotal_minor::numeric / (10::numeric ^ cur.exponent)) AS subtotal,
       (o.discount_minor::numeric / (10::numeric ^ cur.exponent)) AS discount,
       (o.tax_minor::numeric      / (10::numeric ^ cur.exponent)) AS tax,
       (o.shipping_minor::numeric / (10::numeric ^ cur.exponent)) AS shipping,
       (o.total_minor::numeric    / (10::numeric ^ cur.exponent)) AS total,
       o.item_count,
       o.placed_at,
       o.cancelled_at
FROM orders o
JOIN enum_order_status   os  ON os.id  = o.status
JOIN enum_payment_status ps  ON ps.id  = o.payment_status
JOIN enum_currency       cur ON cur.id = o.currency_id;

CREATE VIEW v_order_items AS
SELECT oi.id,
       oi.order_id,
       oi.product_id,
       oi.variant_id,
       oi.quantity,
       rs.code AS return_status,
       (oi.unit_price_minor::numeric / (10::numeric ^ cur.exponent)) AS unit_price,
       (oi.line_total_minor::numeric / (10::numeric ^ cur.exponent)) AS line_total
FROM order_items oi
JOIN orders o            ON o.id   = oi.order_id
JOIN enum_currency cur   ON cur.id = o.currency_id
JOIN enum_return_status rs ON rs.id = oi.return_status;

CREATE VIEW v_products AS
SELECT p.id,
       p.sku,
       p.name,
       ps.code  AS status,
       cur.code AS currency,
       (p.list_price_minor::numeric / (10::numeric ^ cur.exponent)) AS list_price,
       (p.cost_minor::numeric       / (10::numeric ^ cur.exponent)) AS cost,
       p.weight_grams,
       p.tags,
       p.attributes,
       p.deleted_at
FROM products p
JOIN enum_product_status ps  ON ps.id  = p.status
JOIN enum_currency       cur ON cur.id = p.currency_id;

CREATE VIEW v_customers AS
SELECT c.id,
       c.email,
       c.first_name,
       c.last_name,
       ct.code  AS tier,
       cur.code AS currency,
       (c.lifetime_value_minor::numeric / (10::numeric ^ cur.exponent)) AS lifetime_value,
       c.marketing_opt_in,
       c.created_at,
       c.last_login_at,
       c.deleted_at
FROM customers c
JOIN enum_customer_tier ct  ON ct.id  = c.tier
JOIN enum_currency      cur ON cur.id = c.currency_id;

CREATE VIEW v_payments AS
SELECT pay.id,
       pay.order_id,
       pm.code  AS method,
       ps.code  AS status,
       cur.code AS currency,
       (pay.amount_minor::numeric / (10::numeric ^ cur.exponent)) AS amount,
       (pay.fee_minor::numeric    / (10::numeric ^ cur.exponent)) AS fee,
       pay.processor_ref,
       pay.authorized_at,
       pay.captured_at,
       pay.failure_code
FROM payments pay
JOIN enum_payment_method pm  ON pm.id  = pay.method
JOIN enum_payment_status ps  ON ps.id  = pay.status
JOIN enum_currency       cur ON cur.id = pay.currency_id;

CREATE VIEW v_shipments AS
SELECT s.id,
       s.order_id,
       s.warehouse_id,
       ss.code AS status,
       s.carrier,
       s.tracking_no,
       s.weight_grams,
       (s.cost_minor::numeric / (10::numeric ^ cur.exponent)) AS cost,
       s.tracking_events,
       s.shipped_at,
       s.delivered_at
FROM shipments s
JOIN enum_shipment_status ss  ON ss.id  = s.status
JOIN enum_currency        cur ON cur.id = s.currency_id;
