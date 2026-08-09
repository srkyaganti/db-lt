# infra

Terraform for the cloud tier. Nothing here is needed to run db-lt locally — `make up`
starts PostgreSQL in Docker and the whole benchmark runs for free.

## What it provisions

One EC2 client and one RDS instance, in the **same availability zone**, both on Intel
Sapphire Rapids so the cross-tier comparison is not also a microarchitecture
comparison.

| | |
|---|---|
| Client | `r7i.4xlarge` — 16 vCPU, 128 GiB, `us-east-1a` |
| Database | `db.m7i.2xlarge` — 8 vCPU, 32 GiB, PostgreSQL 17.10 pinned |
| Storage | 400 GiB gp3, 12,000 IOPS, 500 MiB/s |
| Cost | **$1.77/hr** combined, verified against the AWS Pricing API on 2026-08-09 |

## Why these instances

**The client is memory-optimised, not compute-optimised.** Tier L only isolates
*driver CPU* if the whole dataset is cache-resident and the client never shares a
core with PostgreSQL. At ~29 GB that needs ≥48 GiB and eight physical cores to
partition — a `c7i.2xlarge` has 16 GiB and would have turned Tier L into a disk
benchmark.

**The database is Intel, not Graviton**, despite Graviton being four cents an hour
cheaper. The headline result is a comparison *between the two tiers*, and running
Tier L's container on Sapphire Rapids against a Graviton RDS would put an ISA
difference inside the number that is supposed to isolate the network.

**Not Aurora, and not Serverless.** Aurora's storage engine is not community
PostgreSQL, so results would not compare to anyone's local Docker run. Serverless v2
autoscales ACUs, which means the machine under test changes mid-run — the same defect
as a burstable instance, which the methodology already forbids.

## The cross-tier control

"Where the two tiers disagree, the disagreement is the finding" is only honest if the
network is genuinely the *only* difference. So the Tier L container is constrained to
match the RDS instance rather than being given the whole host:

- cpuset-pinned to 4 physical cores; the benchmark client gets the other 4
- memory-limited to 32 GiB, matching `db.m7i.2xlarge`
- `shared_buffers` and the other tuned GUCs set identically on both sides

`docs/TIERS.md` enumerates what still cannot be matched — RDS-managed parameters, the
storage stack, the ICU build, background workers — and states which direction each one
biases the result.

## Cost control

Three independent guards, because the failure mode that actually happens is a
forgotten instance rather than an expensive one:

1. `auto_shutdown_minutes` arms `shutdown -h +N` in user-data. **N is computed from
   the planned cell count**, not fixed at 90 — the methodology mandates the guard
   without contemplating a run longer than it, and a 90-minute default would kill the
   box a fifth of the way through the matrix.
2. `make down` runs `terraform destroy` and then verifies nothing is still billing.
3. No spot instances. An interruption mid-run does not cost money, it costs the run,
   and it truncates the sample silently.

## Status

Not yet applied. The local tier is complete and produces real numbers; the cloud tier
is written but has never been provisioned, and nothing in `results/` came from it.
That distinction is deliberate — this file describes what the code does, not what has
been measured.
