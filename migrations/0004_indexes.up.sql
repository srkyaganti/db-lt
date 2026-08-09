-- Every index here has a named suite that needs it. There are no others.
--
-- The list of indexes deliberately NOT created is in docs/DATATYPES.md and is as
-- important as this file: several obvious indexes are omitted because they would
-- move work to the server and delete the measurement. A GIN index on
-- products.attributes, for instance, would let PostgreSQL filter JSONB
-- server-side, so the JSONB would rarely be fetched and never decoded in Go --
-- and JSONB decode cost in the driver is the entire reason that column exists.

-- ---------- unique / identity ----------
CREATE UNIQUE INDEX ux_customers_email      ON customers (lower(email));
CREATE UNIQUE INDEX ux_products_sku         ON products (sku);
CREATE UNIQUE INDEX ux_variants_sku         ON product_variants (sku);
CREATE UNIQUE INDEX ux_orders_order_no      ON orders (order_no);
CREATE UNIQUE INDEX ux_coupons_code         ON coupons (code);
CREATE UNIQUE INDEX ux_inventory_variant_wh ON inventory (variant_id, warehouse_id);
CREATE UNIQUE INDEX ux_categories_slug      ON categories (slug);
CREATE UNIQUE INDEX ux_warehouses_code      ON warehouses (code);

-- ---------- foreign-key / join paths ----------
CREATE INDEX ix_addresses_customer  ON addresses (customer_id);
CREATE INDEX ix_variants_product    ON product_variants (product_id, position);
CREATE INDEX ix_order_items_order   ON order_items (order_id);   -- the hottest join in the workload
CREATE INDEX ix_order_items_product ON order_items (product_id);
CREATE INDEX ix_payments_order      ON payments (order_id);
CREATE INDEX ix_shipments_order     ON shipments (order_id);
CREATE INDEX ix_reviews_product     ON reviews (product_id, created_at DESC);

-- Not for a suite. For referential integrity maintenance.
--
-- reviews.order_item_id is a foreign key, and PostgreSQL does not index the
-- REFERENCING side automatically -- only the referenced one. Without this, every
-- DELETE from order_items must scan the whole of reviews to prove no row points at
-- the deleted id. That turned the write suite's per-window cleanup from
-- milliseconds into minutes once reviews reached 600k rows, and it stalled a cloud
-- run before it was found.
--
-- This is the single most common index omission in production PostgreSQL schemas
-- and it is invisible until something deletes a parent row.
CREATE INDEX ix_reviews_order_item  ON reviews (order_item_id);

-- ---------- soft-delete aware ----------
--
-- These are partial on `deleted_at IS NULL`, which is a predicate on a column
-- whose meaning does not depend on the seed distribution. GORM appends exactly
-- this predicate for a model with gorm.DeletedAt, and the non-GORM variants
-- append it by hand, so all seven hit the same index. If they did not, the
-- comparison would be measuring plan choice rather than library overhead.
CREATE INDEX ix_products_category ON products (category_id, id) WHERE deleted_at IS NULL;
CREATE INDEX ix_products_vendor   ON products (vendor_id, id)   WHERE deleted_at IS NULL;
CREATE INDEX ix_customers_tier    ON customers (tier, created_at DESC) WHERE deleted_at IS NULL;

-- ---------- ordered scans ----------
CREATE INDEX ix_orders_customer_placed ON orders (customer_id, placed_at DESC);
CREATE INDEX ix_orders_status_placed   ON orders (status, placed_at DESC);
CREATE INDEX ix_moves_variant_time     ON inventory_movements (variant_id, occurred_at DESC);
CREATE INDEX ix_moves_occurred         ON inventory_movements (occurred_at);

-- Full, not partial. A `WHERE on_hand < 25` partial index would be a threshold
-- chosen to match the seed distribution, which is the "hardcoded magic size
-- matched to seed data" anti-pattern: change the seed and the index silently
-- stops covering the query, with no error and a quietly different plan. The
-- low-stock suite passes its threshold as a parameter derived from the data, and
-- a full composite index serves it at every threshold.
CREATE INDEX ix_inventory_warehouse_onhand ON inventory (warehouse_id, on_hand);

-- ---------- search ----------
CREATE INDEX ix_products_name_trgm ON products USING gin (name gin_trgm_ops);
