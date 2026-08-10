# Limitations

One list, no hedging. Each item ends with what it would take to remove.

1. **One PostgreSQL version, one minor.** 17.10 on both tiers. Nothing here says
   anything about 16 or 18. *Remove by:* re-running against another pinned minor; the
   harness takes the version from the environment already.

2. **One schema and one row distribution.** A generic e-commerce shape with the
   distributions in `internal/seed/gen.go`. Fan-out ratios, null fractions and enum
   skew all affect the result. *Remove by:* a second seed profile; the plan is already
   parameterised.

3. **The hot working set is cache-resident by construction.** Point-lookup suites draw
   from a frozen key set sized to fit `shared_buffers`. This is deliberate — otherwise
   storage variance swamps every library difference — but it means the numbers describe
   a warm system, not a cold one. *Remove by:* a cold-path suite family with its own
   labelling. One exists (`A1` is server-dominated); more would help.

4. **Read-heavy.** Seven read suites to one write suite. *Remove by:* the batch-write
   and upsert suites that are designed but not yet implemented.

5. **No connection churn.** The pool is pinned and prefilled, so nothing here measures
   what an autoscaling application tier does to a database. That is a real and common
   production cost. *Remove by:* a churn suite that deliberately cycles connections.

6. **No pgBouncer and no RDS Proxy.** Both change the picture substantially — a
   transaction-pooling proxy makes prepared statements behave differently, which is
   exactly one of the axes measured here.

7. **No cross-AZ or cross-region tier.** Tier C is same-AZ. A cross-region deployment
   would move the network floor by two orders of magnitude and would make every
   library difference irrelevant, which is a useful thing to be able to say precisely.

8. **UUID primary keys are not tested.** They would inflate every index by roughly
   1.8× and, more interestingly, pgx decodes `uuid` to `[16]byte` while most
   `database/sql` users reach for a package whose `Scanner` hex-parses a 36-character
   string. That asymmetry deserves its own measurement.

9. **`NUMERIC` is quarantined, not answered.** Money is `BIGINT` minor units precisely
   so that no variant pays a conversion tax another does not. The cost of using
   `NUMERIC` throughout is therefore *not* measured here.

10. **p99.9 is reported nowhere.** No window in any run so far has 20,000 samples, and
    the harness refuses rather than emitting a figure that is an artefact of one
    observation.

11. **Go 1.26 only, and `GOMAXPROCS` is whatever the host provides** unless pinned in
    `env.json`. A different runtime version changes scheduling and therefore the
    harness floor.

12. **No publishable cloud campaign yet.** A first walk exists (`results/aws-tierL`,
    `results/aws-tierC`) at scale 0.1 / 3 reps / dirty tree — all
    `publishable: false`. *Remove by:* scale 1, REPS≥10, clean tree, full windows.

13. **Memory pressure, GC, and client CPU cost are not in the sample files.** Latency
    and throughput alone cannot answer “will sqlc shrink my pod” or “who wins on a
    co-located box.” *Remove by:* the harness work in [`docs/NEXT.md`](NEXT.md).

14. **The mixed suite models one read shape and one write shape.** A real service
    has dozens, with a long tail of rare expensive ones. It also has no think time —
    a closed loop at zero think time is the harshest load pattern there is, and not
    what a browser-driven service looks like.

15. **The macOS development runs are not publishable and are marked so.** Docker on
    macOS puts a VM between the client and the server, which inflates the floor. See
    `docs/TIERS.md`.
