# Design documents

These are the planning documents `db-lt` was built from, committed verbatim rather than
summarised. They are not tidy. They contain rejected alternatives, arithmetic that
turned out wrong, and an adversarial review that found 191 problems with the first
draft — including several that would have produced published numbers that were simply
false.

They are here because a benchmark repo asks the reader to trust a number, and the most
useful thing it can show is the reasoning that produced the number, including the parts
that were wrong first. If a design decision in the code looks arbitrary, the argument
for it is in here.

Where these documents and the code disagree, **the code is right and the document is
stale.** They are a record of a decision, not a specification the code is validated
against. The specification is `docs/METHODOLOGY.md`.

| File | Covers |
|---|---|
| `00-build-plan-part1.md` | Merged build plan §0–§11 — repo layout, schema, seeding, the seven variants, the decomposition argument, workload suites, pool pinning, statement counting, the correctness gate, the harness, continuous capture |
| `00-build-plan-part2.md` | Merged build plan §12–§22 — the GC × rate × memory matrix and its wall-clock arithmetic, the instrumented pass, the results schema, Terraform for both tiers, the Makefile, the run lifecycle, the report generator and charts, README/docs/CI, the ranked risk register, build order, open questions |
| `01-schema.md` | Full DDL, the datatype rationale table, the twelve integer enums, indexes, row volumes, the seed generator |
| `02-variants-workload.md` | The shared interface, the seven implementations, the subtraction table, pool pinning, the workload suites, the statement counter, the correctness gate |
| `03-harness.md` | The runner, the timing boundary, statistics and the A/A noise floor, continuous capture, profiling |
| `04-infra.md` | Terraform, both tiers, secrets, cost, the run lifecycle |
| `05-reporting-ci.md` | The report generator, chart specifications, README, CI |
| `06-adversarial.md` | The threat model — `BENCHMARK-STANDARD.md` §14 item by item, the failure modes §14 does not cover, and the ranked list of what is most likely to sink the result |

## How they were produced

Six subsystem designs were written in parallel, each one then handed to a separate
reviewer whose only instruction was to refute it. The reviewers returned 191 issues,
of which a substantial number were classified *invalidating* — meaning the design as
written would have produced a wrong number rather than a slow one. A few examples that
survived into the final design as controls:

- Statement counting is asymmetric instrumentation. A pgx `QueryTracer` and a GORM
  callback are not the same instrument, and their overhead scales with
  statements-per-operation — so leaving them enabled during the clean timing pass taxes
  a 4-statement path four times as hard as a 1-statement path. They run in the
  instrumented pass only.
- Setting worker count equal to pool size makes pool contention structurally
  impossible, which would have made the repo's central thesis unmeasurable.
- PostgreSQL switches from a custom to a generic plan after the fifth execution of a
  prepared statement, *per connection*. A short warm-up leaves the pool half-switched
  and produces bimodal latency that looks exactly like driver overhead.
- `shutdown -h +90`, mandated by the benchmark standard as a runaway-cost guard, would
  have killed the instance roughly a fifth of the way through the planned matrix.

The full list is in `06-adversarial.md`.
