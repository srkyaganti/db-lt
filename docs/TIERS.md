# Tiers

Two rigs. Every measurement is taken on both, and where they disagree that
disagreement is a finding rather than a footnote.

| | Tier L | Tier C |
|---|---|---|
| Purpose | isolate driver CPU | a realistic network |
| Server | PostgreSQL 17.10 in Docker, same host, loopback | RDS PostgreSQL 17.10, same availability zone |
| Client | the benchmark binary | the same binary, same instance type |
| Status | **complete; all results so far are from here** | written, never applied |

## The control

"The only difference is the network" is a claim, and claims in this repository get
constructed rather than asserted. So the Tier L container is constrained to match the
RDS instance rather than being given the whole host:

- cpuset-pinned to 4 physical cores, with the client on the other 4
- memory-limited to 32 GiB, matching `db.m7i.2xlarge`
- identical `shared_buffers` and identical pinned GUCs on both sides
- the same PostgreSQL **minor** version, pinned by digest locally and by
  `engine_version` on RDS
- both on Intel Sapphire Rapids

Without the cpuset split the client and the server contend for the same cores and
"driver CPU" becomes a measurement of scheduler luck. `dblt-preflight` verifies the
cgroup limits actually took effect rather than assuming they did — `systemd-run` with
`AllowedCPUs` silently does nothing if the cpuset controller is not delegated in the
parent slice.

## What still cannot be matched

Listed with the direction each one biases the comparison, because an unenumerated
difference is indistinguishable from the effect being measured.

| Unmatched | Effect on the cross-tier delta |
|---|---|
| RDS-managed parameters that cannot be overridden | Small and unknown. `pg_settings` from both tiers is committed as `pg_settings_diff.txt` so a reader can audit it |
| Storage stack — local NVMe versus EBS gp3 | Inflates Tier C on any suite that misses the buffer cache. The hot key set is sized to stay resident on both, and cold-path suites are labelled |
| RDS background work — its own monitoring agents and maintenance | Inflates Tier C slightly and irregularly. Enhanced Monitoring is enabled only for the instrumented pass |
| glibc/ICU collation build | Only affects text ordering. No suite in the registry orders by a text column, which is why `ORDER BY` clauses use `(timestamp, id)` |
| Virtualisation — a container on the metal versus a managed instance | Unknown direction. This is the residual the tier comparison cannot remove, and it is why the headline is stated as a *bound* on resolvable ORM overhead rather than as an exact network cost |

## A note on Tier L under Docker Desktop

On macOS, Docker runs inside a virtual machine, so "loopback" is not loopback: the
`nop` control on this laptop measures a harness floor of ~56 µs on the point-read
suite against a total of ~147 µs, and the remaining ~90 µs includes a VM network hop
that a Linux host would not pay.

That is why Tier L's published numbers must come from the Linux benchmark host, where
the container shares the kernel. A macOS run is useful for development and is marked
not publishable — which the result file records automatically, since `scale != 1`
already disqualifies it.
