-- Extensions, applied before anything else.
--
-- None of these are diagnostic decoration; each one is load-bearing for a control
-- described in docs/METHODOLOGY.md.

-- pg_trgm backs the GIN index on products.name, which the product-search suite
-- needs. Without it that suite degrades to a sequential scan over 2M rows and
-- measures the server rather than the driver.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- pg_stat_statements is the SQL-equivalence gate. The report generator refuses to
-- emit a subtraction row for two variants whose captured statements differ, and
-- this is what the in-run counters are cross-checked against.
--
-- On RDS this also requires shared_preload_libraries in a custom parameter group
-- plus a reboot; infra/params handles that, and dblt-preflight fails the run if
-- the extension is missing rather than silently skipping the cross-check.
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- pg_prewarm makes the buffer cache state deterministic. Without it the first
-- variant in each repetition pays every page fault and the rest run warm, which
-- shows up as whichever variant happened to go first being slower -- an ordering
-- artifact indistinguishable from a real driver difference.
CREATE EXTENSION IF NOT EXISTS pg_prewarm;
