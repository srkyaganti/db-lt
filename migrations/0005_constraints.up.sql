-- Non-enum foreign keys, applied after COPY.
--
-- The split from 0003 is load-bearing for seed time, not for correctness. Adding
-- these NOT VALID first makes the ALTER a catalogue-only operation, and the
-- seeder then runs the VALIDATE passes in parallel afterwards. Creating them in
-- 0003 instead would make binary COPY of 147M rows pay a per-row index probe for
-- every FK as it loads, which roughly doubles the load phase.
--
-- Enum foreign keys are NOT here -- they are inline in 0003 -- because their
-- referenced tables have at most eight rows and are permanently in
-- shared_buffers, so the probe is free and the constraint is worth having active
-- during the load.
--
-- Every constraint below is validated before any benchmark runs. `make verify`
-- refuses to proceed if pg_constraint.convalidated is false for any of them; an
-- unvalidated FK would mean the planner cannot use it for join elimination, which
-- would change plans between a fresh load and a restored snapshot.

ALTER TABLE addresses           ADD CONSTRAINT fk_addresses_customer         FOREIGN KEY (customer_id)          REFERENCES customers(id)        NOT VALID;
ALTER TABLE products            ADD CONSTRAINT fk_products_vendor            FOREIGN KEY (vendor_id)            REFERENCES vendors(id)          NOT VALID;
ALTER TABLE products            ADD CONSTRAINT fk_products_category          FOREIGN KEY (category_id)          REFERENCES categories(id)       NOT VALID;
ALTER TABLE product_variants    ADD CONSTRAINT fk_variants_product           FOREIGN KEY (product_id)           REFERENCES products(id)         NOT VALID;
ALTER TABLE inventory           ADD CONSTRAINT fk_inventory_variant          FOREIGN KEY (variant_id)           REFERENCES product_variants(id) NOT VALID;
ALTER TABLE inventory           ADD CONSTRAINT fk_inventory_warehouse        FOREIGN KEY (warehouse_id)         REFERENCES warehouses(id)       NOT VALID;
ALTER TABLE inventory_movements ADD CONSTRAINT fk_moves_variant              FOREIGN KEY (variant_id)           REFERENCES product_variants(id) NOT VALID;
ALTER TABLE inventory_movements ADD CONSTRAINT fk_moves_warehouse            FOREIGN KEY (warehouse_id)         REFERENCES warehouses(id)       NOT VALID;
ALTER TABLE inventory_movements ADD CONSTRAINT fk_moves_order                FOREIGN KEY (order_id)             REFERENCES orders(id)           NOT VALID;
ALTER TABLE orders              ADD CONSTRAINT fk_orders_customer            FOREIGN KEY (customer_id)          REFERENCES customers(id)        NOT VALID;
ALTER TABLE orders              ADD CONSTRAINT fk_orders_billing_address     FOREIGN KEY (billing_address_id)   REFERENCES addresses(id)        NOT VALID;
ALTER TABLE orders              ADD CONSTRAINT fk_orders_shipping_address    FOREIGN KEY (shipping_address_id)  REFERENCES addresses(id)        NOT VALID;
ALTER TABLE orders              ADD CONSTRAINT fk_orders_coupon              FOREIGN KEY (coupon_id)            REFERENCES coupons(id)          NOT VALID;
ALTER TABLE order_items         ADD CONSTRAINT fk_order_items_order          FOREIGN KEY (order_id)             REFERENCES orders(id)           NOT VALID;
ALTER TABLE order_items         ADD CONSTRAINT fk_order_items_variant        FOREIGN KEY (variant_id)           REFERENCES product_variants(id) NOT VALID;
ALTER TABLE order_items         ADD CONSTRAINT fk_order_items_product        FOREIGN KEY (product_id)           REFERENCES products(id)         NOT VALID;
ALTER TABLE payments            ADD CONSTRAINT fk_payments_order             FOREIGN KEY (order_id)             REFERENCES orders(id)           NOT VALID;
ALTER TABLE shipments           ADD CONSTRAINT fk_shipments_order            FOREIGN KEY (order_id)             REFERENCES orders(id)           NOT VALID;
ALTER TABLE shipments           ADD CONSTRAINT fk_shipments_warehouse        FOREIGN KEY (warehouse_id)         REFERENCES warehouses(id)       NOT VALID;
ALTER TABLE reviews             ADD CONSTRAINT fk_reviews_product            FOREIGN KEY (product_id)           REFERENCES products(id)         NOT VALID;
ALTER TABLE reviews             ADD CONSTRAINT fk_reviews_customer           FOREIGN KEY (customer_id)          REFERENCES customers(id)        NOT VALID;
ALTER TABLE reviews             ADD CONSTRAINT fk_reviews_order_item         FOREIGN KEY (order_item_id)        REFERENCES order_items(id)      NOT VALID;
