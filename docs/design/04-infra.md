# db-lt — `infra/` and Operational Lifecycle

Design owner: infra subsystem. Everything below is a decision, not an option.

---

## A. Repo split — `bench-infra` vs vendored `infra/`

**Decision: vendored `infra/` in every repo. `bench-infra` is not created.** Shared identity is enforced by a byte-hash manifest, not by a Terraform module registry.

Three lines of justification:

1. **The reproducibility contract loses.** A `source = "github.com/srkyaganti/bench-infra//modules/...?ref=v0.3.0"` makes `terraform init` a network fetch against a second repo, and makes an HN reader open a second tab to read what provisioned the machine. The tagged `db-lt/2026-08-09-run1` tree must contain *everything* that produced the numbers.
2. **A module extracted from one consumer is a guess.** db-lt's topology (1 client + 1 RDS + 1 co-resident container) has almost no overlap with `nats-kafka-lt` (3 brokers + client + cluster placement group) or `orderbook-lt` (one box, no network). A shared module would be a union with dead variables — worse than two honest copies.
3. **Drift is the only real argument for a module, and it is cheaper to detect than to prevent.** `infra/modules/bench-host/` is byte-identical across repos and carries `MODULE.sha256`; `make infra-drift-check` recomputes it. Same hash = same provisioning, verified, with no versioned dependency.

Promotion path, written down so it isn't relitigated: extract `bench-infra` only when a **third** repo needs `bench-host` unchanged. Until then the manifest is the contract.

`infra/` is still structured as local modules, so the promotion is a `git mv`. The module surface:

### `infra/modules/bench-host` — inputs

| Variable | Type | Default | Notes |
|---|---|---|---|
| `name_prefix` | string | — | `db-lt` |
| `run_id` | string | — | tag only; never in a name that forces replacement |
| `instance_type` | string | — | `m7g.4xlarge` |
| `ami_id` | string | — | **pinned literal**, no `data "aws_ami"` |
| `cpu_options` | `object({core_count=number, threads_per_core=number})` | `null` | `null` on Graviton (see §B) |
| `az_id` | string | — | `use1-az4` — AZ **ID**, not name |
| `subnet_id` | string | — | public subnet in `az_id` |
| `vpc_id` | string | — | |
| `root_volume_gib` | number | `50` | gp3 |
| `data_volume_gib` | number | `200` | gp3, Postgres data dir |
| `data_volume_iops` | number | `12000` | matches the RDS baseline exactly |
| `data_volume_throughput` | number | `500` | MiB/s |
| `auto_shutdown_minutes` | number | `90` | armed in user-data |
| `client_cpus` | string | `"0-7"` | cgroup `AllowedCPUs` for the bench process |
| `pg_cpus` | string | `"8-15"` | cpuset for the Tier L container |
| `postgres_image_digest` | string | — | **platform** digest, not index digest |
| `go_toolchain_url` / `go_toolchain_sha256` | string | — | pinned tarball |
| `artifacts_bucket_name` | string | — | |
| `db_master_secret_arn` | string | `""` | granted read on the instance role |
| `extra_tags` | map(string) | `{}` | |

### `infra/modules/bench-host` — outputs

`instance_id`, `instance_arn`, `private_ip`, `public_ip`, `availability_zone`, `availability_zone_id`, `ami_id`, `instance_type`, `security_group_id`, `iam_role_arn`, `data_volume_id`, `data_volume_iops`, `data_volume_throughput`, `artifacts_bucket`, `user_data_sha256`.

### `infra/modules/bench-rds` — inputs

`name_prefix`, `engine_version` (`"17.6"`), `instance_class`, `az_name`, `db_subnet_ids` (≥2), `client_security_group_id`, `allocated_storage` (`400`), `iops` (`12000`), `storage_throughput` (`500`), `parameter_file` (path to `infra/params/postgres17.params`), `monitoring_interval` (`5`), `performance_insights_enabled` (`true`).

Outputs: `endpoint`, `port`, `identifier`, `availability_zone`, `engine_version_actual`, `parameter_group_name`, `master_user_secret_arn`, `resource_id`, `ca_cert_identifier`, `security_group_id`.

### Consuming block, `infra/main.tf`

```hcl
module "host" {
  source = "./modules/bench-host"

  name_prefix           = "db-lt"
  run_id                = var.run_id
  vpc_id                = aws_vpc.bench.id
  subnet_id             = aws_subnet.client.id
  az_id                 = var.az_id
  instance_type         = var.instance_type          # m7g.4xlarge
  ami_id                = var.ami_id                 # ami-0<pinned>
  cpu_options           = var.cpu_options            # null on Graviton
  auto_shutdown_minutes = 90
  client_cpus           = "0-7"
  pg_cpus               = "8-15"
  postgres_image_digest = var.postgres_image_digest
  go_toolchain_url      = var.go_toolchain_url
  go_toolchain_sha256   = var.go_toolchain_sha256
  artifacts_bucket_name = aws_s3_bucket.artifacts.bucket
  db_master_secret_arn  = var.rds_enabled ? module.rds[0].master_user_secret_arn : ""
}

module "rds" {
  count  = var.rds_enabled ? 1 : 0
  source = "./modules/bench-rds"

  name_prefix              = "db-lt"
  engine_version           = "17.6"
  instance_class           = "db.m7g.2xlarge"
  az_name                  = local.az_name
  db_subnet_ids            = [aws_subnet.db_a.id, aws_subnet.db_b.id]
  client_security_group_id = module.host.security_group_id
  parameter_file           = "${path.module}/params/postgres17.params"
}
```

---

## B. The Terraform

### File layout

```
infra/
  README.md
  versions.tf            terraform + provider version pins
  providers.tf           aws provider, profile = "personal", default_tags
  backend.tf             S3 backend, use_lockfile = true
  variables.tf
  locals.tf              AZ id -> AZ name resolution, param parsing
  network.tf             VPC, IGW, 3 subnets, route tables
  main.tf                module "host", module "rds"
  s3.tf                  artifacts bucket + policy
  guardrails.tf          budget, low-CPU terminate alarm
  outputs.tf
  bootstrap/             one-time: tfstate bucket (local state, gitignored)
    main.tf
  modules/
    bench-host/{main,variables,outputs}.tf  user-data.sh.tftpl  MODULE.sha256
    bench-rds/{main,variables,outputs}.tf
  params/
    postgres17.params        THE single source of truth (§D)
    unmatchable.txt          allowlist for the pg_settings diff gate
  envs/
    tier-l.tfvars            rds_enabled = false
    tier-c.tfvars            rds_enabled = true
    x86-control.tfvars       c7i.4xlarge + cpu_options, unpublished control only
  tierl/
    docker-compose.yml       digest-pinned Postgres 17 (§D)
    pg_hba.conf
  runs/
    <run-id>.tfvars          committed per published run (§6)
    <run-id>.outputs.json    terraform output -json, feeds env.json
```

### `versions.tf` / `providers.tf`

```hcl
terraform {
  required_version = ">= 1.11.0, < 2.0.0"     # 1.11 = S3 native lockfile GA, DynamoDB deprecated
  required_providers {
    aws    = { source = "hashicorp/aws",    version = "= 6.7.0" }
    random = { source = "hashicorp/random", version = "= 3.7.2" }
    tls    = { source = "hashicorp/tls",    version = "= 4.1.0" }
  }
}

provider "aws" {
  profile = "personal"
  region  = "us-east-1"
  default_tags { tags = { Project = "db-lt", ManagedBy = "terraform", Owner = "srkyaganti" } }
}
```

Exact `=` pins, not `~>`: a provider minor can change a resource default and silently change the machine between runs. `.terraform.lock.hcl` is committed. **Re-resolve these three version numbers on the implementation date and commit whatever `terraform init -upgrade` produces** — they are pinned, not divined.

`Project = "db-lt"` in `default_tags` is what makes the teardown verification in §F possible. `run_id` is deliberately **not** in `default_tags` (it would re-tag every resource on every apply).

Region **us-east-1**, unchanged: `m7g` and `db.m7g` are both GA there, it is the cheapest region for both, and every published AWS price a reader will check is quoted for it.

### `backend.tf` — S3 with native locking

```hcl
terraform {
  backend "s3" {
    bucket       = "db-lt-tfstate-<account-id>"
    key          = "db-lt/infra.tfstate"
    region       = "us-east-1"
    profile      = "personal"
    encrypt      = true
    use_lockfile = true          # S3 conditional-write lock; no DynamoDB table
  }
}
```

Why not DynamoDB: it is a second billable resource with a lifecycle `make down` cannot close (the table holds the lock for the destroy that would delete the table), it adds a row to every teardown-verification query, and Terraform 1.10+ replaced it with an S3 conditional-write `.tflock` object. Fewer resources is the whole point of a repo whose selling feature is "`make down` leaves nothing behind."

`infra/bootstrap/` creates the state bucket once with local state (gitignored): versioning on, SSE-S3 (`AES256`), public access block all-true, `force_destroy = false`, bucket policy denying `aws:SecureTransport = false`. The README also gives the two-command CLI equivalent so a reader is never blocked on running a bootstrap module. The state bucket is **not** destroyed by `make down`; `make nuke-state` exists and is documented as the last thing you ever run.

### `network.tf` — dedicated VPC, AZ pinned by ID

Dedicated VPC, not default. The default VPC's CIDRs, route tables and NACLs differ per account, so a reader reproducing gets a different network; six resources make the topology part of the artifact.

```hcl
data "aws_availability_zones" "all" { state = "available" }

locals {
  az_name = [
    for i, id in data.aws_availability_zones.all.zone_ids :
    data.aws_availability_zones.all.names[i] if id == var.az_id
  ][0]
  az_name_b = [ ... var.az_id_secondary ... ][0]
}
```

AZ pinned by **zone ID** (`use1-az4`), never by name: `us-east-1a` is randomised per account, so a name pin does not reproduce for anyone else.

| Resource | Value |
|---|---|
| `aws_vpc.bench` | `10.42.0.0/16`, `enable_dns_hostnames = true` (RDS endpoint resolution) |
| `aws_internet_gateway.bench` | egress for SSM, S3, package mirrors |
| `aws_subnet.client` | `10.42.1.0/24`, `az_name`, `map_public_ip_on_launch = true` |
| `aws_subnet.db_a` | `10.42.10.0/24`, `az_name`, private |
| `aws_subnet.db_b` | `10.42.11.0/24`, `az_name_b`, private, **holds nothing** — exists only because a DB subnet group requires ≥2 AZs |
| `aws_route_table.public` | `0.0.0.0/0 → igw`, associated to `client` only |
| `aws_route_table.private` | no default route; `db_a`/`db_b` |

**No NAT gateway and no VPC interface endpoints.** The client sits in a public subnet with an auto-assigned public IPv4 and **zero ingress rules**; SSM Agent reaches Systems Manager outbound. Three interface endpoints (`ssm`, `ssmmessages`, `ec2messages`) cost ~$0.033/h; a NAT gateway $0.045/h plus $0.045/GB. A public IPv4 costs $0.005/h. Cheapest, and strictly fewer moving parts.

The EC2 client and RDS are deliberately in **different subnets in the same AZ**. Same-subnet buys nothing — intra-AZ latency is a property of the AZ fabric, not the subnet — and a private subnet for the database is the configuration a reader will recognise as correct.

### Security groups

Use the singular `aws_vpc_security_group_{ingress,egress}_rule` resources, never inline blocks (inline and standalone rules fight each other, and singular rules give clean diffs and per-rule descriptions).

`sg_client`:
- ingress: **none**. There is no SSH port and no key pair (`key_name` omitted entirely — nothing to leak).
- egress: `tcp/443 → 0.0.0.0/0` (SSM, S3, go.dev, Docker Hub), `tcp/80 → 0.0.0.0/0` (AL2023 mirrors), `tcp/5432 → sg_rds` (referenced by security group ID).

`sg_rds`:
- ingress: `tcp/5432` from `sg_client` only, by `referenced_security_group_id`.
- egress: none.

Loopback traffic to the Tier L container never traverses a security group, so Tier L and Tier C differ in one more way than the SG suggests — noted on the unmatchable list in §D.

### The EC2 client instance

**Instance type: `m7g.4xlarge` — Graviton3, 16 vCPU, 64 GiB.** This is the load-bearing choice in the whole design:

- RDS is `db.m7g.2xlarge` = Graviton3, 8 vCPU, 32 GiB. Running the Tier L container pinned to 8 cores with `mem_limit: 32g` on an `m7g` host makes the **Tier L Postgres and the Tier C Postgres the same CPU microarchitecture, same core count, and same memory size**. On a `c7i` client the Tier L server would be Sapphire Rapids and the Tier C server Graviton3, and the tier delta would conflate ISA with network — which destroys the headline claim.
- Graviton3 has **no SMT at all**: one thread per core by construction. §5's "disable hyperthreading" is satisfied more completely than by `threads_per_core = 1` on x86, which leaves idle SMT hardware in play.
- Consequently `cpu_options` is **omitted** on Graviton (the EC2 API does not accept `ThreadsPerCore` for instance types without multithreading). It is expressed as a `dynamic` block so `envs/x86-control.tfvars` can still set `{core_count = 8, threads_per_core = 1}` on `c7i.4xlarge`. The x86 config exists as an **unpublished sanity control**, never as a published tier.
- SMT-off is therefore asserted at runtime in `make verify` (`lscpu` → `Thread(s) per core: 1`), not assumed from Terraform. `make bench` refuses if the assertion fails.

```hcl
resource "aws_instance" "client" {
  ami                                  = var.ami_id            # literal, pinned
  instance_type                        = var.instance_type
  subnet_id                            = var.subnet_id
  vpc_security_group_ids               = [aws_security_group.client.id]
  iam_instance_profile                 = aws_iam_instance_profile.client.name
  key_name                             = null
  associate_public_ip_address          = true
  ebs_optimized                        = true
  monitoring                           = false   # detailed CW monitoring buys nothing; §8 captures host metrics on-box
  instance_initiated_shutdown_behavior = "stop"  # shutdown -h keeps pgdata and the root volume
  disable_api_termination              = false   # make down must work
  user_data_replace_on_change          = true
  user_data                            = templatefile("${path.module}/user-data.sh.tftpl", { ... })

  dynamic "cpu_options" {
    for_each = var.cpu_options == null ? [] : [var.cpu_options]
    content { core_count = cpu_options.value.core_count
              threads_per_core = cpu_options.value.threads_per_core }
  }

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"      # IMDSv2 only
    http_put_response_hop_limit = 2               # container can read IMDS for env.json
    instance_metadata_tags      = "enabled"
  }

  root_block_device {
    volume_type = "gp3", volume_size = var.root_volume_gib
    iops = 3000, throughput = 125, encrypted = true, delete_on_termination = true
  }

  tags = merge(var.extra_tags, { Name = "${var.name_prefix}-client", RunId = var.run_id })
}

resource "aws_ebs_volume" "pgdata" {
  availability_zone = data.aws_subnet.client.availability_zone
  type = "gp3", size = var.data_volume_gib
  iops = var.data_volume_iops, throughput = var.data_volume_throughput
  encrypted = true
  tags = { Name = "${var.name_prefix}-pgdata" }
}

resource "aws_volume_attachment" "pgdata" {
  device_name  = "/dev/sdf"
  volume_id    = aws_ebs_volume.pgdata.id
  instance_id  = aws_instance.client.id
  force_detach = true         # destroy must never hang on a busy volume
}
```

The pgdata volume is a **separate resource, not a second `ebs_block_device`**, so it survives an instance stop (the 90-minute timer) and is deleted by `terraform destroy`. It is created empty and never restored from a snapshot, so there is no gp3 first-touch initialisation penalty — an easy way to accidentally measure lazy-loading instead of Postgres.

`12000 IOPS / 500 MiB/s` on the pgdata volume is not a round number: it is **exactly the IOPS and throughput included at no charge with a ≥400 GiB RDS gp3 volume**, so Tier L and Tier C sit on identically-provisioned storage.

**AMI pinning.** `var.ami_id` is a literal `ami-0…` for AL2023 `kernel-6.1` arm64. The README documents the one-time resolution command and explicitly forbids wiring it into Terraform:

```bash
aws ssm get-parameter --profile personal --region us-east-1 \
  --name /aws/service/ami-amazon-linux-latest/al2023-ami-kernel-6.1-arm64 \
  --query Parameter.Value --output text     # run BY HAND, paste into runs/<run-id>.tfvars
```

An SSM-parameter lookup inside Terraform is `data "aws_ami" { most_recent = true }` wearing a hat (§14.14).

### The cluster placement group question

**A cluster placement group does not apply here, and adding one would be theatre.** You cannot launch an RDS instance into a placement group — RDS placement is not exposed at all — and a placement group containing a single EC2 instance is a no-op. §6's placement-group rule was written for the broker benchmark, where you control both endpoints.

What actually reduces RTT and RTT *variance* to an RDS endpoint, in order of effect:

1. **Same AZ, pinned by zone ID, and verified after apply.** `make verify` compares `module.host.availability_zone` to `module.rds.availability_zone` and hard-fails on mismatch. A cross-AZ placement is a ~0.5–1.0 ms penalty that would swallow the entire finding.
2. **Single-AZ RDS** (already decided): no synchronous standby commit hop on writes.
3. **No RDS Proxy.** Stated explicitly in the docs: a proxy inserts a hop and a second pooler and is a different experiment.
4. **`net.ipv4.tcp_slow_start_after_idle = 0`** on the client. Without it, an idle pooled connection has its congestion window reset and the first request after a gap is slow — a pure artifact that shows up as a fat tail in Tier C only.
5. **Jumbo frames verified, not assumed.** Same-VPC paths support MTU 9001; `make verify` records `ip link show ens5` MTU in `env.json` and asserts 9001. A silent 1500 changes multi-row result-set latency.
6. **ENA allowance counters as a per-cell gate.** `ethtool -S ens5` exposes `bw_in_allowance_exceeded`, `bw_out_allowance_exceeded`, `pps_allowance_exceeded`, `conntrack_allowance_exceeded`. These are sampled before and after every cell; **any counter that moves invalidates the cell.** `m7g.4xlarge` has burst-credit network, and a throttled cell that goes unnoticed is the most plausible way this experiment produces a wrong number.
7. **Measure the RTT rather than assume it away.** `cmd/rttprobe` runs 100k `SELECT 1` round-trips plus 100k bare TCP connect/close against both tiers and writes `results/<run-id>/samples/rtt-{L,C}.json` with the full array. The published Tier L↔Tier C gap is then compared against a *separately measured* RTT distribution instead of being asserted. This is the substitute for the placement group: you cannot control the topology lottery with a managed service, so you measure and publish it every run.
8. Go sets `TCP_NODELAY` on TCP connections by default — stated in the methodology so nobody asks.

### The RDS instance

```hcl
resource "aws_db_instance" "bench" {
  identifier     = "${var.name_prefix}-bench"          # no run_id: would force replacement
  engine         = "postgres"
  engine_version = var.engine_version                  # "17.6" — MINOR pinned
  instance_class = var.instance_class                  # db.m7g.2xlarge

  auto_minor_version_upgrade  = false
  allow_major_version_upgrade = false
  apply_immediately           = true

  multi_az            = false
  availability_zone   = var.az_name
  publicly_accessible = false
  network_type        = "IPV4"
  db_subnet_group_name   = aws_db_subnet_group.bench.name
  vpc_security_group_ids = [aws_security_group.rds.id]
  ca_cert_identifier     = "rds-ca-rsa2048-g1"

  storage_type       = "gp3"
  allocated_storage  = 400          # <400 GiB pins gp3 at 3000/125 and forbids provisioning
  max_allocated_storage = 0         # storage autoscaling OFF: it resizes the machine mid-run
  iops               = 12000        # == included baseline at >=400 GiB, therefore $0
  storage_throughput = 500          # ditto
  storage_encrypted  = true

  parameter_group_name = aws_db_parameter_group.pg17.name

  manage_master_user_password = true          # see §C — password never enters state
  username = "dblt_master"
  db_name  = "bench"

  iam_database_authentication_enabled = true  # operator path only, NOT the benchmark path

  performance_insights_enabled          = true
  performance_insights_retention_period = 7   # free tier
  monitoring_interval  = 5                    # NOT 1 — see below
  monitoring_role_arn  = aws_iam_role.rds_monitoring.arn
  enabled_cloudwatch_logs_exports = []        # no in-band log shipping during a measured window

  backup_retention_period = 0
  skip_final_snapshot     = true
  copy_tags_to_snapshot   = false
  delete_automated_backups = true
  deletion_protection     = false

  maintenance_window = "sun:07:00-sun:07:30"  # far from any run window
  apply_immediately  = true
}
```

`monitoring_interval = 5` rather than `1`: 1-second Enhanced Monitoring is an agent sampling `/proc` on the database host **inside the measured window**. Five seconds is enough to prove the DB was not saturated and perturbs an order of magnitude less. This is §7 rule 5 applied to infrastructure. Performance Insights stays on for all passes and its <1% sampling overhead is declared and compared against the published A/A floor, rather than being toggled (toggling would mean the clean and instrumented passes ran on different servers).

`max_allocated_storage = 0` matters more than it looks: storage autoscaling changing the volume mid-run is the same defect as Aurora Serverless ACU scaling, which is why Serverless was already rejected.

`aws_db_subnet_group.bench` spans `db_a` and `db_b`; only `db_a` is ever used because `availability_zone` is pinned.

### The parameter group — and what must NOT be tuned

The group is generated from **one file**, `infra/params/postgres17.params`, which is also the source for the Tier L `postgresql.conf` (§D). Format is pipe-delimited so the two consumers get correct units and the *why* travels with the value:

```
# name | tierl_value | rds_value | apply | matchable | why
shared_buffers | 8GB | 1048576 | pending-reboot | yes | working set must be fully cached; identical on both tiers
```

```hcl
locals {
  param_rows = [for l in split("\n", file(var.parameter_file)) :
                split("|", l) if trimspace(l) != "" && !startswith(trimspace(l), "#")]
}

resource "aws_db_parameter_group" "pg17" {
  name_prefix = "${var.name_prefix}-pg17-"
  family      = "postgres17"
  dynamic "parameter" {
    for_each = { for r in local.param_rows : trimspace(r[0]) => r }
    content {
      name         = trimspace(parameter.value[0])
      value        = trimspace(parameter.value[2])
      apply_method = trimspace(parameter.value[3])
    }
  }
  lifecycle { create_before_destroy = true }
}
```

The group is attached **at instance creation**, so static parameters are in effect from first boot and no reboot is required. Rule: **a parameter change means a new instance and a new run-id.** You never compare cells that ran under different parameter groups.

**Set deliberately:**

| Parameter | Value | Why |
|---|---|---|
| `shared_preload_libraries` | `pg_stat_statements,pg_prewarm` | `pg_stat_statements` is the central instrument: it proves that `gorm-builder` and `pgx-raw` sent equivalent SQL with equivalent server-side execution time, so the delta is client-side. Without it the headline claim is an assertion. `pg_prewarm` makes "fully cached" a fact rather than a hope. |
| `pg_stat_statements.max` | `10000` | far above the ~40 distinct statements in play |
| `pg_stat_statements.track` | `all` | include nested statements (GORM's implicit transactions) |
| `pg_stat_statements.track_utility` | `0` | `BEGIN`/`COMMIT` noise out of the top-N |
| `pg_stat_statements.save` | `0` | never persist across restart; each run resets and snapshots |
| `track_io_timing` | `1` | separates server CPU from server I/O. Cost is a `clock_gettime` per block read; `pg_test_timing` result is recorded in `env.json` and gated at <50 ns/loop |
| `track_wal_io_timing` | `1` | gives `pg_stat_wal.wal_sync_time`, the *only* way to quantify the storage-stack difference between Tier L and RDS from the outside |
| `track_activity_query_size` | `4096` | GORM emits long SQL; the 1024 default truncates it and breaks statement matching |
| `max_connections` | `400` | identical on both tiers, far above any pool size used (max 64). Deliberately **not** "tuned low": a server-side ceiling turns a pool-sizing experiment into a queueing experiment |
| `shared_buffers` | `8GB` | the seed is sized so the whole database ≤6 GiB; `make verify` fails if `pg_database_size` exceeds it, and prewarms every relation. Fully cached is what makes this a driver benchmark |
| `effective_cache_size` | `24GB` | planner input only, allocates nothing; identical on both tiers so plans are identical |
| `work_mem` | `64MB` | the analytical suites must never spill. A temp-file spill is a storage benchmark. Gate: `pg_stat_database.temp_files` delta must be 0 across every measured window or the cell is invalid |
| `maintenance_work_mem` | `2GB` | seeding and index builds only; entirely outside the measured window |
| `random_page_cost` | `1.1` | SSD-appropriate. **This is a tuning choice and is only legitimate because plans are an artifact:** `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` for every suite query on both tiers is committed to `results/<run-id>/plans/`, and `make verify` fails if node types differ between tiers or between variants |
| `seq_page_cost` | `1.0` | default, pinned for the record |
| `jit` | `0` | PG17 defaults JIT on above cost 100000. The analytical suites straddle that threshold non-deterministically and JIT adds a bimodal 5–30 ms compile spike that would dominate p99 and has nothing to do with the driver. Stated loudly in the first third of the post |
| `max_parallel_workers_per_gather` | `0` | parallel query makes per-query latency depend on worker-slot availability under concurrency — load-dependent, bimodal, and allocated differently on the two tiers. Disabled on both, stated loudly |
| `max_wal_size` | `16GB` | a checkpoint landing mid-cell is a large, unreproducible latency event. Pushed beyond the ≤5-minute cell window. Stated as a deliberate configuration choice |
| `checkpoint_timeout` | `30min` | same reason; plus an explicit `CHECKPOINT;` in the per-cell preamble so every window starts from a known state |
| `log_autovacuum_min_duration` | `0` | autovacuum stays **on** (see below); any autovacuum inside a measured window lands in the log and flags the cell |
| `log_checkpoints` | `1`, `log_lock_waits` | evidence for post-hoc invalidation |
| `log_temp_files` | `0` | log every temp file — this is the enforcement arm of the `work_mem` gate |
| `log_min_duration_statement` | `-1` | **clean pass writes no statement log.** The instrumented pass sets `SET log_min_duration_statement = 0` per session instead of changing the group, so both passes run against the same server |
| `statement_timeout` | `30000` | a hung suite must fail loudly, not eat the 3-hour budget. Timeouts are counted as `errors`, never used to skip a result file (§14.7) |
| `idle_in_transaction_session_timeout` | `60000` | a leaked transaction blocks vacuum and silently changes later cells |
| `timezone`,`DateStyle`,`IntervalStyle`,`client_encoding`,`extra_float_digits`,`lc_numeric` | `UTC`, `ISO, MDY`, `postgres`, `UTF8`, `3`, `C` | these change **text-format wire bytes**. The `ladder/v4` rung is binary parameters vs text; if the tiers disagree on `DateStyle` the text rung produces different bytes and the golden-fixture gate fails for a reason unrelated to the driver. `extra_float_digits = 3` server-side also neutralises the fact that different drivers set it differently in their startup packet — and `make verify` captures each driver's startup parameters to prove it |
| `password_encryption` | `scram-sha-256` | pinned so the connect handshake cost is identical on both tiers |
| `ssl_min_protocol_version` | `TLSv1.3` | fixes the cipher-suite set; see the TLS decision in §D |
| `rds.force_ssl` | `1` | RDS-only; the client uses `sslmode=verify-full` with the RDS CA bundle |

**Must NOT be tuned — and why:**

- **`synchronous_commit` stays `on`.** This is the single most tempting knob: `off` makes every write suite ~10× faster. It also converts a driver benchmark into a durability-semantics benchmark, and it would make Tier L (local NVMe-backed EBS) and Tier C (RDS storage) differ in a way that is entirely about fsync and not at all about the network. Non-negotiable.
- **`fsync`, `full_page_writes`, `wal_level` stay at defaults.** Same argument, more so.
- **`autovacuum` stays on at defaults.** Disabling it is tempting because background vacuum is a variance source. But running 500k inserts with autovacuum off means the table bloats monotonically across the matrix and later variants measure a different database — anti-pattern #5 exactly. Bloat is controlled by *restoring state between cells* (§F), not by disabling the thing that would otherwise clean it up.
- **`default_statistics_target` stays at `100`.** Raising it changes plans. `VACUUM (ANALYZE)` after seed plus a `last_analyze IS NOT NULL` gate is the correct fix.
- **Nothing is tuned per-suite or per-variant, ever.** One parameter set for the whole matrix, committed, diffed against the live server. Tuning the DB out from under the benchmark makes each variant a different experiment, and the resulting numbers cannot be compared to each other at all.

### S3 artifacts bucket and instance profile

```hcl
resource "aws_s3_bucket" "artifacts" { bucket = "db-lt-artifacts-${data.aws_caller_identity.me.account_id}"
                                       force_destroy = true }
# + versioning enabled, SSE-S3 (AES256; KMS costs per request and buys nothing here),
#   public access block all true, lifecycle rule expiring noncurrent versions after 30 days,
#   bucket policy denying aws:SecureTransport = false
```

`force_destroy = true` is safe only because `make down` refuses to run until the run's artifacts are committed to git (§F). The bucket is the *second* copy, not the only one.

Instance role: `AmazonSSMManagedInstanceCore` plus one inline, resource-scoped policy:

```json
{ "Version": "2012-10-17", "Statement": [
  { "Effect": "Allow", "Action": ["s3:PutObject","s3:GetObject","s3:AbortMultipartUpload"],
    "Resource": "arn:aws:s3:::db-lt-artifacts-<acct>/*" },
  { "Effect": "Allow", "Action": ["s3:ListBucket"],
    "Resource": "arn:aws:s3:::db-lt-artifacts-<acct>" },
  { "Effect": "Allow", "Action": ["secretsmanager:GetSecretValue"],
    "Resource": "<master_user_secret_arn>" },
  { "Effect": "Allow", "Action": ["rds-db:connect"],
    "Resource": "arn:aws:rds-db:us-east-1:<acct>:dbuser:<db_resource_id>/dblt_admin" },
  { "Effect": "Allow", "Action": ["ec2:DescribeInstances","ec2:DescribeVolumes","ec2:DescribeTags"],
    "Resource": "*" }
]}
```

The `ec2:Describe*` grant exists so `cmd/dblt-env` can populate `env.json` (AMI ID, volume IOPS, AZ) from the API rather than from a human retyping it.

### `guardrails.tf`

- `aws_cloudwatch_metric_alarm.idle_terminate` — `CPUUtilization < 2%` for 9× 5-minute periods, `alarm_actions = ["arn:aws:automate:us-east-1:ec2:terminate"]`. Second net behind `shutdown -h +90`, $0.10/month.
- `aws_budgets_budget.db_lt` — $25/month filtered on `TagKeyValue = user:Project$db-lt`, email notification at 50% and 100% actual.

### `user-data.sh.tftpl`

```bash
#!/usr/bin/env bash
set -euxo pipefail
exec > >(tee /var/log/db-lt-userdata.log|logger -t db-lt) 2>&1

# 0. The bill is capped before anything else can fail.
shutdown -h +${auto_shutdown_minutes}

dnf -y update --security
dnf -y install docker git jq gcc make xfsprogs e2fsprogs chrony openssl bind-utils \
               ethtool sysstat perf tmux

# 1. Clock: monotonic deltas don't need NTP, but host/DB log correlation does.
sed -i 's/^pool .*/server 169.254.169.123 prefer iburst minpoll 4 maxpoll 4/' /etc/chrony.conf
systemctl enable --now chronyd

# 2. Host tunables. There is no cpufreq governor to pin on Nitro (frequency is host-managed);
#    that is why the instance generation is pinned and an A/A floor is published instead.
echo never > /sys/kernel/mm/transparent_hugepage/enabled
echo never > /sys/kernel/mm/transparent_hugepage/defrag
cat >/etc/sysctl.d/99-db-lt.conf <<'EOF'
net.ipv4.tcp_slow_start_after_idle = 0
net.core.rmem_max = 16777216
net.core.wmem_max = 16777216
net.core.somaxconn = 4096
vm.swappiness = 1
kernel.numa_balancing = 0
EOF
sysctl --system

# 3. Data volume. Nitro renames /dev/sdf; resolve by volume serial, never by device path.
DEV=$(lsblk -ndo NAME,SERIAL | awk '$2 ~ /^vol/ && $2 != "'"$(lsblk -ndo SERIAL /dev/nvme0n1)"'" {print "/dev/"$1; exit}')
blkid "$DEV" || mkfs.ext4 -m 0 -L pgdata "$DEV"
mkdir -p /mnt/pgdata /mnt/pgbase /mnt/pgsnap
echo "LABEL=pgdata /mnt none noatime,nodiratime,defaults 0 2" >> /etc/fstab
mount -L pgdata /mnt
mkdir -p /mnt/pgdata /mnt/pgbase /mnt/pgsnap /mnt/tls
# ext4, not xfs: RDS's filesystem is not documented, ext4 is the most likely match, and the
# storage stack is on the unmatchable list either way — the choice is recorded, not defended.

# 4. Go toolchain, pinned by URL + SHA256.
curl -fsSLo /tmp/go.tgz "${go_toolchain_url}"
echo "${go_toolchain_sha256}  /tmp/go.tgz" | sha256sum -c -
tar -C /usr/local -xzf /tmp/go.tgz
echo 'export PATH=$PATH:/usr/local/go/bin' > /etc/profile.d/go.sh

# 5. Docker, and the Postgres image by PLATFORM digest (not the multi-arch index digest).
systemctl enable --now docker
usermod -aG docker ec2-user
docker pull "postgres@${postgres_image_digest}"
docker image inspect "postgres@${postgres_image_digest}" \
  --format '{{.Id}} {{index .RepoDigests 0}}' > /opt/db-lt/image-digest.txt

# 6. TLS material for Tier L, so both tiers speak TLS 1.3.
openssl req -x509 -newkey rsa:2048 -nodes -days 3 -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
  -keyout /mnt/tls/server.key -out /mnt/tls/server.crt
chmod 600 /mnt/tls/server.key; chown 999:999 /mnt/tls/server.key /mnt/tls/server.crt

# 7. RDS CA bundle for sslmode=verify-full.
curl -fsSLo /opt/db-lt/rds-ca.pem \
  https://truststore.pki.rds.amazonaws.com/us-east-1/us-east-1-bundle.pem

mkdir -p /dev/shm/db-lt && chmod 700 /dev/shm/db-lt   # credentials live here only (§C)
touch /opt/db-lt/ON_BENCH_HOST
echo "${run_id}" > /opt/db-lt/RUN_ID
```

`make extend MINUTES=60` is the sanctioned way to move the deadline: `shutdown -c && shutdown -h +60`, and it appends a line to the run journal so an extended run is visible in the artifact.

---

## C. Secrets

**Decision: `manage_master_user_password = true` for the admin credential; a tmpfs-only, never-persisted password for the benchmark role; IAM database authentication enabled but used *only* on the operator path, never on the benchmark path.**

### Why not `random_password` + Secrets Manager

`random_password` puts the plaintext in Terraform state, and `aws_secretsmanager_secret_version.secret_string` puts it there a second time. State is in S3 — encrypted, versioned, access-controlled, and still the wrong place for it. `manage_master_user_password = true` has RDS generate the password itself, store it in a Secrets Manager secret it owns, and hand Terraform back **only the ARN**. The plaintext never exists in state, in a plan file, in a `.tfvars`, or on the operator's terminal.

### Why not IAM auth on the benchmark path

IAM auth is genuinely attractive: `rds.BuildAuthToken` is a *local* SigV4 signing operation (~50 µs, no network call), tokens are valid 15 minutes, expiry only gates *new* connections, and every pool in this benchmark is pre-warmed before the measured window and never recycled during a ≤5-minute cell with `REPS=10` fresh processes each minting fresh tokens at startup. **Token refresh does not perturb the measurement.**

It is rejected for a different reason: **the credential-callback shim is asymmetric across variants.** `pgxpool` has `BeforeConnect`, which is clean. `database/sql` requires wrapping a `driver.Connector`; GORM requires the same wrapper underneath; `bun` a third variant of it. That is harness code present on some sides of the comparison and absent on others — anti-pattern #14.4, "one side pays a harness tax the other doesn't." The whole repo's claim is that the connection setup is identical across variants, and IAM auth makes it demonstrably not.

So the benchmark DSN is the plain, idiomatic string a reader would write, byte-identical across all seven variants except for the driver-specific prefix.

### The benchmark credential

`iam_database_authentication_enabled = true` is still set, and the **operator** path — `psql` from the box for `make verify`, plan capture, `pg_stat_statements` snapshots — uses `rds-db:connect` as role `dblt_admin` (granted `rds_iam`). No human ever handles the master password.

The benchmark role:

```
make seed  →  fetch master secret via GetSecretValue (in-process, never echoed)
           →  PW=$(openssl rand -base64 24)
           →  CREATE ROLE bench LOGIN PASSWORD :'pw' NOSUPERUSER;
              GRANT pg_monitor, pg_read_all_stats TO bench;   -- same grants on both tiers
           →  umask 077; printf '%s' "$PW" > /dev/shm/db-lt/bench.pw
```

`/dev/shm` is tmpfs: mode 0600, never touches the EBS volume, gone at instance stop, gone at shutdown. If the run dies, the credential dies with it. It is not in state, not in git, not in `env.json`, not in Secrets Manager, and not on disk.

`env.json` records `"db_auth_method": "role-password-tmpfs"` and `"db_master_secret_arn": "arn:…"`. Never a value.

The same role name, same grants, same `NOSUPERUSER` on **both** tiers — see §D item 8; running Tier L as `postgres` and Tier C as a plain role changes what `pg_stat_statements` returns and silently breaks the comparison.

### Git hygiene

- `.gitignore`: `*.tfstate*`, `.terraform/`, `.terraform.lock.hcl` is **committed**, `*.tfvars` ignored **except** `!infra/runs/*.tfvars` and `!infra/envs/*.tfvars`, `*.pw`, `.env`, `.run-id`, `bin/`, `/dblt-*`.
- Run tfvars are asserted secret-free by a CI check: they may contain only `ami_id`, `instance_type`, `az_id`, `cpu_options`, image digests, and toolchain hashes.
- `gitleaks` runs in CI and as a pre-commit hook.
- **`make scrub`** removes the AWS account ID from every artifact before commit. The RDS endpoint hostname is published as-is — it is not a secret and the instance no longer exists — but the account ID is a persistent account-scoped identifier and there is no reason to ship it.

---

## D. Tier L on the same box

### Single source of truth for configuration

`infra/params/postgres17.params` (§B) feeds **both** the RDS parameter group and the Tier L `postgresql.conf`. `scripts/gen-tierl-conf.sh` renders column 2 (`tierl_value`, human units) into `infra/tierl/postgresql.conf`; Terraform renders column 3 (`rds_value`, parameter-native units — `shared_buffers` in 8 kB pages, `work_mem` in kB) into the parameter group. One file, two consumers, structurally impossible to drift.

Enforcement is not trust: **`make verify` runs `SELECT name, setting, unit, source, boot_val FROM pg_settings ORDER BY name` on both tiers, diffs them, and writes `results/<run-id>/pg_settings_diff.txt`.** Anything in the diff that is not on the `infra/params/unmatchable.txt` allowlist fails the run. That committed diff file is the artifact that entitles the post to say the tier comparison isolates the network.

### `infra/tierl/docker-compose.yml`

```yaml
name: db-lt-tierl
services:
  postgres:
    image: postgres@sha256:<64-hex PLATFORM digest for linux/arm64>
    container_name: db-lt-pg
    pull_policy: missing
    restart: "no"                 # a silent restart mid-run must FAIL the run, not self-heal
    stop_grace_period: 60s
    network_mode: host            # loopback: no iptables DNAT, no docker-proxy
    cpuset: "8-15"                # 8 Graviton3 cores == db.m7g.2xlarge's 8 vCPU
    mem_limit: 32g                # == db.m7g.2xlarge's 32 GiB
    memswap_limit: 32g
    shm_size: 2gb
    ulimits:
      nofile: { soft: 65536, hard: 65536 }
      memlock: -1
    environment:
      POSTGRES_DB: bench
      POSTGRES_USER: dblt_master
      POSTGRES_PASSWORD_FILE: /run/pw/master.pw     # tmpfs bind, §C
      PGDATA: /var/lib/postgresql/data/pgdata
    volumes:
      - /mnt/pgdata:/var/lib/postgresql/data
      - /mnt/tls:/etc/postgresql/tls:ro
      - ./postgresql.conf:/etc/postgresql/postgresql.conf:ro
      - ./pg_hba.conf:/etc/postgresql/pg_hba.conf:ro
      - /dev/shm/db-lt:/run/pw:ro
    command:
      - postgres
      - -c
      - config_file=/etc/postgresql/postgresql.conf
      - -c
      - hba_file=/etc/postgresql/pg_hba.conf
    logging:
      driver: json-file
      options: { max-size: "10m", max-file: "3" }
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U dblt_master -d bench -h 127.0.0.1"]
      interval: 2s
      timeout: 2s
      retries: 30
```

Decisions embedded there, each one line:

- **Digest, and specifically the platform digest.** A multi-arch index digest resolves to different bytes on arm64 vs amd64, so "same digest" would be a lie. Obtained once with `docker buildx imagetools inspect postgres:17.6-bookworm --raw | jq '.manifests[] | select(.platform.architecture=="arm64")'`; **both** the index digest and the platform digest go into `env.json.image_digests.postgres`.
- **`network_mode: host`.** With the default bridge and a published port you add a NAT hop and, on some kernels, the userland `docker-proxy` — you would be measuring Docker's networking, not loopback. Host networking gives ~25–40 µs loopback RTT against ~350–500 µs to RDS.
- **`cpuset: "8-15"` + `mem_limit: 32g`.** The container is dimensioned to be the same machine as `db.m7g.2xlarge`. The benchmark client is confined to cores `0-7` with `GOMAXPROCS=8` in **both** tiers, so the client's CPU conditions are identical whether the server is local or remote. Without this, Tier L would be a CPU-contention benchmark.
- **`mem_limit`, not `cpus:`.** `cpuset` is a hard partition; CFS quota (`cpus:`) throttles in 100 ms periods and injects exactly the kind of tail latency this repo exists to measure honestly.
- **`restart: "no"`.** Per-cell health check catches a dead container and aborts loudly.
- **Bind mount, not a named volume.** `/mnt/pgdata` is the dedicated gp3 volume, so **overlayfs is not in the data path** — only the container's root filesystem is overlay. That removes the storage-side container cost entirely.
- **Docker rather than a native PGDG install** — a native install would match RDS marginally better (no seccomp, no cgroup), but Docker + a pinned digest is what makes `make up` reproducible on a stranger's laptop, and the container overhead is *quantified* rather than assumed (below).
- **TLS on both tiers.** RDS runs `rds.force_ssl = 1` and the client uses `sslmode=verify-full`. If Tier L ran plaintext loopback, part of the tier delta would be TLS record processing rather than network. The container therefore serves TLS with a self-signed cert whose SAN is `localhost`, `ssl_min_protocol_version = TLSv1.3` on both, and the client uses `sslmode=verify-full` on both. A **control cell `tierl-notls`** is run once and published, so the TLS cost is a measured number rather than a hand-wave.
- **Seccomp stays at Docker's default profile,** and a **control cell `tierl-noseccomp`** (`--security-opt seccomp=unconfined`) is run once and published. Turning an unmatchable variable into a measured one is cheaper and more honest than arguing about it.
- **`max_parallel_workers_per_gather = 0`** (from the params file) is why `shm_size: 2gb` is generous rather than necessary; it stays at 2 GB so a future parallel-query experiment does not silently hit the 64 MB default.

Per-cell gate: `cat /sys/fs/cgroup/.../memory.events` → `oom_kill` must be `0`; `docker inspect -f '{{.State.StartedAt}}'` must be unchanged since the run began.

### Parameters that CANNOT be matched — and what each does to the conclusion

1. **Storage stack.** Tier L is ext4 with `noatime` on a gp3 volume we provisioned; RDS's filesystem, mount options and WAL layout are undocumented. → *Consequence:* fsync latency differs, so the **write** suites' tier delta is network **plus** storage. *Mitigation:* `track_wal_io_timing = 1` on both tiers; `pg_stat_wal.wal_sync_time / wal_sync` is published per tier as a mean fsync cost. The write-suite tier delta is reported net of that difference, and the raw number is committed so a reader can disagree.
2. **Host OS and kernel.** RDS runs Amazon's own patched OS which you cannot inspect (`version()` gives the build string, not the kernel). → *Consequence:* scheduler behaviour and network-stack tunables differ. *Mitigation:* none available. Declared.
3. **Transparent huge pages.** Set `never` on Tier L, unknown and unsettable on RDS. → *Consequence:* RDS may show occasional allocation-stall tail events with no Tier L counterpart. Visible only in p99.9.
4. **Container seccomp + cgroup v2 accounting.** ~1–2% syscall overhead on Tier L that RDS does not pay. → *Quantified* by the `tierl-noseccomp` control cell.
5. **RDS management agents.** The RDS host runs Enhanced Monitoring (at 5 s, chosen for this reason), the RDS control agent, and Performance Insights sampling; Tier L runs none. → *Consequence:* a small constant tax on the Tier C server. *Mitigation:* `enabled_cloudwatch_logs_exports = []` removes in-band log shipping; PI's documented <1% is compared against the published A/A floor, and if it is not below the floor the comparison is stated as floor-limited.
6. **`shared_preload_libraries` extras.** RDS always preloads internal `rds*` libraries you cannot remove. → *Consequence:* the `pg_settings` diff will always show one non-empty row here; it is the first entry in `unmatchable.txt`.
7. **Storage encryption.** Both volumes are encrypted, but Tier L uses Nitro-offloaded EBS encryption while RDS's KMS path is opaque. → Small, unquantifiable, declared.
8. **Superuser semantics.** On RDS you get `rds_superuser`, not `postgres`: no `ALTER SYSTEM`, no `pg_read_server_files`, and `pg_stat_statements` returns different row sets to superusers than to plain roles. → *Fixed, not declared:* the benchmark runs as `NOSUPERUSER` role `bench` with `pg_monitor` + `pg_read_all_stats` on **both** tiers. Running Tier L as `postgres` would have been a real, silent asymmetry.
9. **OpenSSL build.** The Debian-based container and the RDS host almost certainly ship different OpenSSL builds, so TLS 1.3 record processing costs differ slightly even with the same cipher suite. → Bounded by the `tierl-notls` control cell.
10. **Security-group / VPC datapath.** Tier L traffic never traverses a security group or the ENA datapath at all. → This *is* the thing under test; it is the finding, not a defect.
11. **Congestion control.** Loopback has none. `tcp_slow_start_after_idle = 0` removes the client-side idle artifact; the RDS server's setting is unknown. → *Mitigation:* the open-loop generator maintains a continuous packet rate, so idle-reset conditions do not arise inside a cell.
12. **Clock.** Tier L measures against the same clock as its server; Tier C spans two machines. → *Non-issue, stated explicitly to kill the objection:* every latency sample is a client-side `CLOCK_MONOTONIC` delta, so no cross-machine clock synchronisation is ever involved.

**The resulting claim, stated exactly this way in the post:** the Tier L container is 8 Graviton3 cores and 32 GiB running a parameter set whose `pg_settings` diff against the RDS instance is committed and empty modulo a published allowlist. The remaining unmatched variables are storage stack, host OS, and RDS's management agents — each separately measured (`wal_sync_time`, the two control cells) or declared. The tier delta is therefore attributable to network RTT **to within the Tier C A/A floor**, and that floor is published alongside it.

---

## E. Cost

**Priced 2026-08-09, us-east-1, on-demand, no reserved capacity or savings plan. Every figure below MUST be re-verified against the AWS pricing pages immediately before publication** — this is a hard item on the publication checklist, and the numbers below are estimates carried in the design, not verified quotes.

Hourly line items:

| Item | Rate | Notes |
|---|---|---|
| EC2 `m7g.4xlarge` | $0.6528 /h | |
| EBS root gp3 50 GiB | $0.0055 /h | $0.08/GiB-mo |
| EBS pgdata gp3 200 GiB @ 12000 IOPS / 500 MiB/s | $0.1040 /h | $16 + 9000×$0.005 + 375×$0.04 per month |
| Public IPv4 | $0.0050 /h | |
| **Tier L subtotal (RDS destroyed)** | **$0.767 /h** | |
| RDS `db.m7g.2xlarge` PostgreSQL Single-AZ | $0.8060 /h | *least certain figure — verify first* |
| RDS gp3 400 GiB | $0.0630 /h | $0.115/GiB-mo; 12000 IOPS / 500 MBps are the included baseline at ≥400 GiB, therefore **$0** |
| **Both tiers up** | **$1.636 /h** | |

Fixed / incidental for one session:

| Item | Cost |
|---|---|
| CloudWatch Logs ingestion, Enhanced Monitoring @5 s, 3 h | ~$0.02 |
| Performance Insights, 7-day retention | $0.00 (free tier) |
| Secrets Manager, 1 secret prorated + API calls | ~$0.01 |
| S3 artifacts (<1 GiB, few thousand requests) | ~$0.05 |
| CloudWatch alarms ×2 | ~$0.01 |
| KMS requests | <$0.01 |
| Data transfer: EC2↔RDS same-AZ | $0.00 |
| Internet egress (toolchain in, negligible out) | <$0.05 |
| **Incidentals** | **~$0.15** |

One full 3-hour dual-tier run:

| Phase | Duration | Rate | Cost |
|---|---|---|---|
| `terraform apply` (RDS creation ~11 min dominates) | 0.25 h | $1.636 | $0.41 |
| seed + verify + prewarm + plan capture, both tiers | 0.33 h | $1.636 | $0.55 |
| A/A pass, both tiers | 0.25 h | $1.636 | $0.41 |
| the matrix | 1.50 h | $1.636 | $2.45 |
| instrumented pass | 0.50 h | $1.636 | $0.82 |
| artifact sync + destroy + teardown verification | 0.17 h | $1.636 | $0.28 |
| Compute subtotal | 3.00 h | | **$4.92** |
| Incidentals | | | $0.15 |
| **Total, one published dual-tier run** | | | **≈ $5.10** |

Budget with 10% slop: **$5.50**.

Reader reproduction:

| What they run | Cost |
|---|---|
| `make all` — Tier L in Docker on their own machine, default path | **$0.00** |
| `make up WHERE=aws TIER=L` — Tier L on the exact pinned hardware, ~1.5 h | **≈ $1.20** |
| `make up WHERE=aws TIER=LC` — the full published dual-tier run | **≈ $5.50** |

README sentence, verbatim:

> **Reproducing this costs about $5.50.** A full dual-tier run on the exact hardware — one `m7g.4xlarge` and one `db.m7g.2xlarge` in `us-east-1`, about three hours end to end — came to roughly $5.50 on-demand (priced 2026-08-09; re-check before you trust it). Reproducing Tier L on your own machine with `make all` costs nothing and needs only Docker.

Mechanised, so the number is never a guess:

- `cmd/dblt-cost` computes `estimated_cost_usd` from a committed `infra/pricing/us-east-1.json` rate table multiplied by measured wall-clock, and writes it into `env.json`.
- **`make cost-actual`** — run ≥48 h after teardown — queries Cost Explorer filtered on `Project = db-lt` for the run's date range and commits the real number next to the estimate in `reports/cost.md`. Estimate and actual, side by side, is a cheap credibility win ($0.01 per Cost Explorer request).

---

## F. The run lifecycle

Two shells. **The workstation** runs `preflight / up / ingest / report / tag / down / verify-teardown`. **The bench host**, reached via SSM Session Manager inside `tmux`, runs `seed / verify / bench / profile / sync`. Every target calls `scripts/assert-host.sh`, which checks for `/opt/db-lt/ON_BENCH_HOST` and exits with a message naming the correct machine if you are in the wrong shell. The split exists because a 90-minute matrix must not die with your laptop's Wi-Fi.

### 0. `make preflight` — workstation, before spending anything

```
aws sts get-caller-identity --profile personal          # right account
aws ec2 describe-instance-type-offerings                # m7g.4xlarge available in az_id
aws service-quotas get-service-quota --service-code ec2 --quota-code L-A0A19F79   # >= 16 vCPU
aws rds describe-account-attributes                     # DBInstances headroom >= 1
aws rds describe-db-engine-versions --engine postgres --engine-version 17.6   # minor still offered
terraform -chdir=infra fmt -check && terraform -chdir=infra validate
git status --porcelain                                  # must be empty
aws budgets describe-budgets                            # the $25 guardrail exists
```

Any failure exits non-zero before a single resource is created.

### 1. `make up WHERE=aws TIER=LC N=1`

Mints `.run-id` = `2026-08-09T10-31-00Z-m7g4xl-run1` (gitignored; every later target reads it and errors if it is absent). Then:

```
terraform -chdir=infra init -input=false
terraform -chdir=infra apply -input=false -auto-approve \
  -var-file=envs/tier-c.tfvars -var="run_id=$(RUN_ID)"
terraform -chdir=infra output -json > infra/runs/$(RUN_ID).outputs.json
cp infra/envs/tier-c.tfvars infra/runs/$(RUN_ID).tfvars      # §6: committed per published run
scripts/wait-ssm.sh                                          # poll describe-instance-information
scripts/remote.sh 'cloud-init status --wait'
```

Both `infra/runs/<run-id>.tfvars` and `.outputs.json` are committed with the run; `cmd/dblt-env` reads the outputs file into `env.json`.

### 2. Get on the box

```
aws ssm start-session --profile personal --target $(jq -r .instance_id.value infra/runs/*.outputs.json)
sudo -iu ec2-user; tmux new -s run
git clone https://github.com/srkyaganti/db-lt && cd db-lt && git checkout <sha>
```

### 3. `make seed` — bench host

Starts the Tier L container, applies migrations to both tiers, generates the dataset **once** with `-seed 42`, loads Tier L, then `pg_dump -Fc` → `/mnt/pgsnap/base.dump` → `pg_restore` into Tier C, so **both tiers hold data produced by a single generation**, not two independent ones. Creates role `bench` on both (§C). Then:

- `VACUUM (ANALYZE)` everything, `SELECT pg_prewarm(...)` every relation and index.
- Stops the container and `cp -a /mnt/pgdata /mnt/pgbase` — the pristine byte-level copy, ~6 GiB, ~15 s at 500 MiB/s. Restart.
- Writes `results/<run-id>/seed-manifest.json`: per-table row counts, `pg_database_size`, the dump's SHA-256.

**Requirement this places on the schema subsystem** (flagged as cross-subsystem, because it is what makes fast per-cell restore possible on *both* tiers):

- Every INSERT suite targets `orders_scratch` / `order_items_scratch` — identical DDL to the real tables, empty at cell start. Reset is `TRUNCATE … RESTART IDENTITY CASCADE`, sub-second and identical on both tiers.
- `products` carries an immutable `price_orig` column, never written. The UPDATE suite is reversed by one statement: `UPDATE products SET price = price_orig WHERE price <> price_orig`.

Without those two, the only Tier C reset is a 4-minute `pg_restore` per cell, which does not fit the budget — and an RDS snapshot restore is disqualified outright because it creates a *new instance on a different host*, changing the machine mid-experiment.

### 4. `make verify` — the attestation gate

Writes `results/<run-id>/attest.json` with a named boolean per check. **`make bench` refuses to start unless `attest.json` exists and every value is `true`.**

| Check | Fails on |
|---|---|
| EC2 AZ == RDS AZ | cross-AZ placement |
| `lscpu` Thread(s) per core == 1 | SMT active |
| `lscpu` NUMA nodes == 1 | cross-socket effects |
| running AMI ID == `runs/<run-id>.tfvars` | AMI drift |
| container image digest == pinned platform digest | wrong image |
| `pg_settings` diff (both tiers) ⊆ `unmatchable.txt` | configuration drift |
| `pg_database_size('bench')` ≤ 6 GiB, both tiers | dataset outgrew `shared_buffers` |
| `last_analyze IS NOT NULL` for every table | stale statistics |
| `pg_test_timing` < 50 ns/loop | expensive clock invalidates `track_io_timing` |
| `ip link` MTU == 9001 | silent 1500 |
| `ethtool -S` allowance counters recorded as baseline | — |
| Every variant byte-identical on `testdata/golden` | §7 correctness gate |
| Query plan node types identical across tiers and variants | a variant is running a different plan |
| Driver startup parameters captured per variant | undetected wire-format differences |
| Row counts == `seed-manifest.json` | §14.20 |

### 5. `make bench` — A/A first, then the matrix

`make bench` runs the A/A pass automatically unless `SKIP_AA=1`, and **refuses to write any matrix result if `samples/aa-*.json` is absent.** The A/A runs `pgx-raw` twice under the labels `aa-a` and `aa-b`, on both tiers. The report generator writes `reports/noise-floor.md`, and any finding below the floor is reported as floor-limited *in the same sentence as the number*, never as a footnote.

Before the loop, `cmd/dblt-budget` projects total wall clock from `REPS × variants × tiers × suites × count / expected-rate` and **refuses to start when the projection exceeds `RUN_BUDGET_MINUTES` (default 150)**. Discovering at minute 140 that the matrix needs four hours is the failure mode that actually happens.

Every completed cell appends one line to `results/<run-id>/journal.ndjson`:

```json
{"ts":"...","tier":"C","variant":"gorm-builder","suite":"S1","rep":3,"status":"ok",
 "file":"samples/gorm-builder-S1-C-r3.json","sha256":"...",
 "pg_postmaster_start_time":"...","ena_allowance_delta":0,"oom_kill":0,"temp_files_delta":0}
```

### 6. `make profile` — instrumented pass, reduced variant set

pprof CPU/heap/mutex/block, `GODEBUG=gctrace=1`, an 8-second `runtime/trace` window, and `SET log_min_duration_statement = 0` per session. Headline numbers never come from here, and the report labels every table with which pass produced it.

### 7. `make sync` (bench host) → `make ingest` (workstation)

```
aws s3 sync results/$(RUN_ID)  s3://db-lt-artifacts-<acct>/$(RUN_ID)/results/
aws s3 sync profiles/$(RUN_ID) s3://db-lt-artifacts-<acct>/$(RUN_ID)/profiles/
```

Then on the workstation, `make ingest` pulls both down into the git tree. Via S3 rather than SCP because the box has no inbound port, SSM file transfer is awkward for hundreds of files, and S3 gives an immutable second copy that survives an accidental early `terraform destroy`.

### 8. `make report` — workstation, offline

Pure function of committed data (see §G).

### 9. `make tag` — the `git_dirty` gate

The subtlety, spelled out because it is easy to get backwards: `git_dirty` is captured by `cmd/dblt-bench` **at bench start**, describing the tree that produced the numbers. It is *normal* for the tree to be dirty at tag time — the results were just written. So:

- `env.json.git_dirty == true` → **`make tag` refuses, exit 1, naming the files that were dirty when the run started.** The run is unpublishable; commit and rerun.
- `make tag` also requires: a clean `git status --porcelain` *after* staging `results/ profiles/ reports/ charts/ infra/runs/`; `attest.json` all true; `noise-floor.md` present; `env.json.git_commit == HEAD` at the pre-run commit.
- Then `git tag -a db-lt/2026-08-09-run1 -m "<instance types, AMI, image digest, headline result>"`.

### 10. `make down`

```
scripts/guard-artifacts-committed.sh $(RUN_ID)     # refuses unless BOTH are true:
                                                   #   git log -1 -- results/<run-id> is non-empty
                                                   #   s3://.../<run-id>/results/env.json exists
docker compose -f infra/tierl/docker-compose.yml down -v
terraform -chdir=infra destroy -auto-approve -var-file=... -var="run_id=$(RUN_ID)"
aws secretsmanager delete-secret --secret-id <arn> --force-delete-without-recovery
aws logs delete-log-group --log-group-name /aws/rds/instance/db-lt-bench/postgresql || true
$(MAKE) verify-teardown
rm -f .run-id
```

### 11. `make verify-teardown` — proving nothing is still billing

Exits non-zero and prints every survivor. Each query is here because the corresponding resource is a real way to keep paying after a "successful" destroy:

```
aws ec2 describe-instances  --filters Name=tag:Project,Values=db-lt \
      Name=instance-state-name,Values=pending,running,stopping,stopped
aws ec2 describe-volumes    --filters Name=tag:Project,Values=db-lt
aws ec2 describe-snapshots  --owner-ids self --filters Name=tag:Project,Values=db-lt
aws ec2 describe-addresses  --filters Name=tag:Project,Values=db-lt
aws ec2 describe-nat-gateways --filter Name=tag:Project,Values=db-lt
aws ec2 describe-vpc-endpoints --filters Name=tag:Project,Values=db-lt
aws rds describe-db-instances     --query "DBInstances[?starts_with(DBInstanceIdentifier,'db-lt')]"
aws rds describe-db-snapshots     --snapshot-type manual    # a stray final snapshot bills forever
aws rds describe-db-snapshots     --snapshot-type automated # retention 0 should mean none
aws secretsmanager list-secrets --include-planned-deletion  # secrets PENDING DELETION STILL BILL
aws logs describe-log-groups --log-group-name-prefix /aws/rds/instance/db-lt
aws s3api list-buckets --query "Buckets[?starts_with(Name,'db-lt-artifacts')]"
aws cloudwatch describe-alarms --alarm-name-prefix db-lt
terraform -chdir=infra state list        # must be empty
```

Named gotchas: automated backups survive instance deletion when retention > 0 (we set 0); a final snapshot bills indefinitely (we `skip_final_snapshot`); Enhanced Monitoring and PI leave CloudWatch log groups that bill for storage; **a Secrets Manager secret in `PendingDeletion` still costs $0.40/month**, which is why deletion is forced.

And the only proof that actually proves it: **`make cost-actual` ≥48 h later** must show $0.00 for `Project = db-lt` on the day after teardown. A `make cost-actual` run is on the publication checklist.

### Partial failure and resumption

**`make bench` is idempotent and resumable.** It reads `journal.ndjson` and skips any cell already recorded `status: "ok"` unless `FORCE=1`. There is no reseed in any of the cases below.

| Failure | What happens | Resume |
|---|---|---|
| Cell returns DB errors / `statement_timeout` | The result file **is still written** with `errors: N` (§14.7). Cell is `ok`. | Nothing; the errors are data |
| Bench process crashes or is OOM-killed | No journal line | `make bench` — only that cell reruns |
| Postgres container down (`restart: "no"`) | Per-cell health check aborts the whole run loudly | Fix, then `make bench` resumes from the journal |
| `temp_files` moved, `oom_kill` > 0, or an ENA allowance counter moved | The cell is written with `status: "invalid"` and the reason | `make bench FORCE_INVALID=1` reruns only invalid cells |
| RDS host replacement / restart | `pg_postmaster_start_time()` is compared per cell; **every cell since the last matching value is marked invalid** | Those cells rerun |
| **Instance stopped by the 90-minute timer mid-run** | pgdata and `/mnt/pgbase` survive (separate volume, `instance_initiated_shutdown_behavior = "stop"`) | `make resume-box` = `start-instances` + wait for SSM. **But a stop/start relocates the instance to a different physical host, so it is no longer the same machine.** `make resume-box` therefore mints a **new run-id** with `resumed_from: <old-run-id>` in `env.json`, and `cmd/report-generator` **refuses to merge cells across run-ids**. Only within-boot resumption reuses a run-id. This is the honest rule, and it is exactly the thing a hostile reader would look for |
| `terraform apply` fails midway | State is consistent; rerun `make up`, it converges | — |
| Budget projection exceeds `RUN_BUDGET_MINUTES` | `make bench` refuses to start | Reduce `REPS`/`VARIANT`/`COUNT`, or `make extend MINUTES=60` first |

`make extend MINUTES=N` (`shutdown -c && shutdown -h +N`) appends to the journal, so an extended run is visible in the published artifact.

---

## G. The seven Makefile targets

Preamble:

```make
SHELL         := /usr/bin/env bash
.SHELLFLAGS   := -euo pipefail -c
.ONESHELL:
MAKEFLAGS     += --warn-undefined-variables --no-builtin-rules
.DEFAULT_GOAL := help

AWS_PROFILE ?= personal
AWS_REGION  ?= us-east-1
export AWS_PROFILE AWS_REGION

# --- overrides (§3) -------------------------------------------------------
WHERE       ?= local          # local | aws
TIER        ?= L              # L | C | LC
REPS        ?= 10
RATE        ?= 5000           # offered ops/sec, open loop
GOMEMLIMIT  ?= 4GiB
GOGC        ?= 100
GOMAXPROCS  ?= 8
CGROUP_MAX  ?= 6G
VARIANT     ?= all
SUITE       ?= all
COUNT       ?= 200000
SEED        ?= 42
RUN_BUDGET_MINUTES ?= 150
CLIENT_CPUS ?= 0-7
export GOMEMLIMIT GOGC GOMAXPROCS

VARIANTS_ALL := pgx-raw sqlc-pgxpool sqlc-stdlib sqlx-stdlib gorm-builder gorm-raw bun
VARIANTS     := $(if $(filter all,$(VARIANT)),$(VARIANTS_ALL),$(VARIANT))
TIERS        := $(if $(filter LC,$(TIER)),L C,$(TIER))

RUN_ID_FILE := .run-id
RUN_ID       = $(shell cat $(RUN_ID_FILE) 2>/dev/null)
TFVARS       = infra/envs/tier-$(shell echo $(TIER) | tr 'A-Z' 'a-z').tfvars

.PHONY: up verify bench profile report down all
```

### `make up`

```make
up:
	@if [ ! -f $(RUN_ID_FILE) ]; then \
	  printf '%s-%s-run%s\n' "$$(date -u +%Y-%m-%dT%H-%M-%SZ)" \
	    "$$([ "$(WHERE)" = aws ] && echo m7g4xl || echo local)" "$${N:-1}" > $(RUN_ID_FILE); \
	fi
	@echo "run-id: $(RUN_ID)"
ifeq ($(WHERE),aws)
	$(MAKE) preflight
	terraform -chdir=infra init -input=false
	terraform -chdir=infra apply -input=false -auto-approve \
	  -var-file=envs/tier-$(shell echo $(TIER) | tr 'A-Z' 'a-z').tfvars \
	  -var="run_id=$(RUN_ID)"
	mkdir -p infra/runs
	terraform -chdir=infra output -json > infra/runs/$(RUN_ID).outputs.json
	cp $(TFVARS) infra/runs/$(RUN_ID).tfvars
	scripts/wait-ssm.sh infra/runs/$(RUN_ID).outputs.json
	@echo "now: aws ssm start-session --profile $(AWS_PROFILE) --target $$(jq -r .instance_id.value infra/runs/$(RUN_ID).outputs.json)"
else
	scripts/gen-tierl-conf.sh infra/params/postgres17.params > infra/tierl/postgresql.conf
	scripts/gen-tierl-tls.sh
	docker compose -f infra/tierl/docker-compose.yml up -d --wait
	scripts/migrate.sh L
endif
```

`WHERE=local` is the default: `make up` on a stranger's laptop brings up the digest-pinned container and costs nothing. That is what makes §17.2's "Tier L is the default" real.

### `make verify`

```make
verify: build
	scripts/assert-host.sh any
	go test ./... -run 'TestGolden|TestAllocUnits|TestPercentile' -count=1 -race
	mkdir -p results/$(RUN_ID)
	./bin/dblt-verify \
	  -run-id $(RUN_ID) -tiers "$(TIERS)" -variants "$(VARIANTS)" \
	  -golden testdata/golden \
	  -params infra/params/postgres17.params \
	  -unmatchable infra/params/unmatchable.txt \
	  -manifest results/$(RUN_ID)/seed-manifest.json \
	  -max-db-bytes 6442450944 \
	  -out results/$(RUN_ID)
	@jq -e 'to_entries|map(select(.value==false))|length==0' results/$(RUN_ID)/attest.json >/dev/null \
	  || { echo "ATTESTATION FAILED:"; jq 'to_entries|map(select(.value==false))' results/$(RUN_ID)/attest.json; exit 1; }
```

`TestAllocUnits` is the five-line §14.1 guard: allocs-per-op in the tens-to-hundreds, bytes-per-op in the hundreds-to-tens-of-thousands, asserted, so the two can never be transposed.

### `make bench`

```make
bench: verify
	./bin/dblt-budget -reps $(REPS) -variants "$(VARIANTS)" -tiers "$(TIERS)" \
	  -suites "$(SUITE)" -count $(COUNT) -rate $(RATE) -budget-min $(RUN_BUDGET_MINUTES)
	mkdir -p results/$(RUN_ID)/samples
	@if [ -z "$${SKIP_AA:-}" ]; then \
	  for t in $(TIERS); do \
	    for lbl in aa-a aa-b; do \
	      $(MAKE) --no-print-directory _cell TIER_ONE=$$t V=pgx-raw LABEL=$$lbl REP=1; \
	    done; \
	  done; \
	fi
	@ls results/$(RUN_ID)/samples/aa-*.json >/dev/null 2>&1 \
	  || { echo "refusing: no A/A samples; the noise floor gates every finding"; exit 1; }
	for t in $(TIERS); do
	  for v in $(VARIANTS); do
	    for rep in $$(seq 1 $(REPS)); do
	      $(MAKE) --no-print-directory _cell TIER_ONE=$$t V=$$v LABEL=$$v REP=$$rep
	    done
	  done
	done
	./bin/dblt-env -run-id $(RUN_ID) \
	  -tf-outputs infra/runs/$(RUN_ID).outputs.json \
	  -out results/$(RUN_ID)/env.json

_cell:
	@./bin/dblt-journal -run-id $(RUN_ID) -has $(LABEL)/$(TIER_ONE)/$(REP) \
	   && { echo "skip $(LABEL) $(TIER_ONE) rep$(REP)"; exit 0; } || true
	scripts/reset-db.sh $(TIER_ONE)          # TRUNCATE scratch, restore price_orig, VACUUM, CHECKPOINT,
	                                         # pg_stat_statements_reset, pg_prewarm, snapshot ethtool
	systemd-run --scope --quiet --collect \
	  -p MemoryMax=$(CGROUP_MAX) -p A

```make
_cell:
	@./bin/dblt-journal -run-id $(RUN_ID) -has $(LABEL)/$(TIER_ONE)/$(REP) \
	   && { echo "skip $(LABEL) $(TIER_ONE) rep$(REP)"; exit 0; } || true
	scripts/reset-db.sh $(TIER_ONE)          # TRUNCATE scratch, restore price_orig, VACUUM, CHECKPOINT,
	                                         # pg_stat_statements_reset, pg_prewarm, snapshot ethtool
	systemd-run --scope --quiet --collect \
	  -p MemoryMax=$(CGROUP_MAX) -p AllowedCPUs=$(CLIENT_CPUS) \
	  env GOMAXPROCS=$(GOMAXPROCS) GOMEMLIMIT=$(GOMEMLIMIT) GOGC=$(GOGC) \
	  ./bin/dblt-bench \
	    -run-id $(RUN_ID) -variant $(V) -label $(LABEL) -tier $(TIER_ONE) \
	    -rep $(REP) -reps $(REPS) -suite $(SUITE) \
	    -count $(COUNT) -rate $(RATE) -seed $(SEED) \
	    -pool-max 32 -pool-min 32 \
	    -out results/$(RUN_ID) -journal results/$(RUN_ID)/journal.ndjson
	scripts/postcell-gates.sh $(TIER_ONE) $(RUN_ID) $(LABEL) $(REP)
	                                         # ethtool allowance delta, oom_kill, temp_files delta,
	                                         # pg_postmaster_start_time, autovacuum-in-window;
	                                         # rewrites the journal line to status:"invalid" on any hit
```

Notes on the body, one line each:

- `systemd-run --scope -p MemoryMax -p AllowedCPUs` satisfies §5's cgroup-plus-`GOMEMLIMIT` requirement **and** replaces `taskset` in one call; cgroup v2 and systemd 252 on AL2023 support both.
- `GOMEMLIMIT=4GiB` against `CGROUP_MAX=6G` is deliberately below the ceiling so the pacer reacts before the OOM killer; both numbers land in `env.json`.
- Each rep is a **fresh process** (§7), which is also what makes the journal-skip resume safe.
- `-pool-max 32 -pool-min 32` is passed by the harness to every variant identically from `ladder/v1` onward; on `ladder/v0` the flag is absent and each library uses its own default. That one difference is the entire `git diff ladder/v0..ladder/v1`.
- `SKIP_AA=1` exists only for CI smoke runs; the guard immediately after it means a real matrix can never be written without a floor.

The §9-style sweep is a shell loop over the same target, not a new binary:

```bash
for mem in 512MiB 1GiB 2GiB 4GiB; do
  for gc in 100 off 400; do
    make bench VARIANT="pgx-raw gorm-builder" TIER=LC REPS=10 \
         GOMEMLIMIT=$mem GOGC=$gc CGROUP_MAX=$(scripts/ceiling.sh $mem)
  done
done
```

### `make profile`

```make
PROFILE_VARIANTS ?= pgx-raw sqlc-pgxpool gorm-builder

profile: verify
	mkdir -p profiles/$(RUN_ID)
	for t in $(TIERS); do
	  for v in $(PROFILE_VARIANTS); do
	    scripts/reset-db.sh $$t
	    scripts/pg-session.sh $$t 'SET log_min_duration_statement = 0'
	    systemd-run --scope --quiet --collect \
	      -p MemoryMax=$(CGROUP_MAX) -p AllowedCPUs=$(CLIENT_CPUS) \
	      env GOMAXPROCS=$(GOMAXPROCS) GOMEMLIMIT=$(GOMEMLIMIT) GOGC=$(GOGC) \
	          GODEBUG=gctrace=1 \
	      ./bin/dblt-bench \
	        -run-id $(RUN_ID) -variant $$v -tier $$t -rep 1 -reps 1 \
	        -suite $(SUITE) -count $(COUNT) -rate $(RATE) -seed $(SEED) \
	        -pprof-cpu   profiles/$(RUN_ID)/cpu-$$v-$$t.pprof \
	        -pprof-heap  profiles/$(RUN_ID)/heap-$$v-$$t.pprof \
	        -pprof-mutex profiles/$(RUN_ID)/mutex-$$v-$$t.pprof \
	        -pprof-block profiles/$(RUN_ID)/block-$$v-$$t.pprof \
	        -mutex-fraction 5 -block-rate 10000 \
	        -trace profiles/$(RUN_ID)/trace-$$v-$$t.out -trace-seconds 8 \
	        -http-pprof 127.0.0.1:6060 \
	        -out /dev/null \
	      2> profiles/$(RUN_ID)/gctrace-$$v-$$t.log
	  done
	done
	scripts/pg-stat-statements-dump.sh $(TIERS) > profiles/$(RUN_ID)/pg_stat_statements.csv
	for f in profiles/$(RUN_ID)/cpu-*.pprof; do
	  go tool pprof -png -output docs/images/flame-$$(basename $$f .pprof).png $$f
	done
```

`-out /dev/null`: the instrumented pass writes **no sample files**, structurally. It cannot contaminate the headline dataset, which is stronger than remembering to label it.

### `make report` — offline, no network, no DB

```make
RUNS ?= $(notdir $(wildcard results/*))

report:
	@for v in DATABASE_URL PGHOST PGPORT TIER_C_DSN; do \
	  if [ -n "$${!v:-}" ]; then echo "make report must not see a database ($$v is set)"; exit 1; fi; \
	done
	go run ./cmd/report-generator \
	  -results results -runs "$(RUNS)" \
	  -commit $$(git rev-parse HEAD) \
	  -out reports -specs charts -offline
	node --no-network tools/vl2svg.mjs charts/*.vl.json      # vendored, npm ci --offline
	go run ./cmd/report-generator -benchstat -results results -runs "$(RUNS)" \
	  > reports/benchstat.txt
	go run ./cmd/dblt-cost -runs "$(RUNS)" -pricing infra/pricing/us-east-1.json \
	  > reports/cost.md
```

Three things make "offline" a property rather than a claim:

1. The env-var guard above — the most likely accident is a shell that still has `DATABASE_URL` exported from `make bench`.
2. `report-generator` is built with no database driver in its import graph; CI enforces it with `go list -deps ./cmd/report-generator | grep -qv pgx`.
3. **CI runs `unshare -rn make report` and requires success.** The Node renderer uses a committed `package-lock.json` installed by the optional `make tools` target with `npm ci`, and `vl2svg.mjs` is invoked with `--no-install`, so `make report` can never reach the network. This is the concrete answer to §17.1's "revisit if the Node dependency breaks CI reproducibility."

`RUNS` defaults to every committed run, so `make report` works on a fresh clone with no `.run-id`, which is the whole point: a reader regenerates every chart and table from the committed dataset having provisioned nothing.

Every generated file's first line is `generated by <command> from results/<run-id> at <commit>` (§2), and the SVG writer emits no timestamps, no random IDs, and a fixed `font-family`, so a regeneration with unchanged data produces an empty `git diff`.

### `make down`

```make
down:
ifeq ($(WHERE),aws)
	scripts/guard-artifacts-committed.sh $(RUN_ID)
	terraform -chdir=infra destroy -auto-approve \
	  -var-file=$(TFVARS) -var="run_id=$(RUN_ID)"
	-aws secretsmanager delete-secret --force-delete-without-recovery \
	   --secret-id $$(jq -r .master_user_secret_arn.value infra/runs/$(RUN_ID).outputs.json)
	-aws logs delete-log-group --log-group-name /aws/rds/instance/db-lt-bench/postgresql
	$(MAKE) verify-teardown
endif
	-docker compose -f infra/tierl/docker-compose.yml down -v --remove-orphans
	rm -f $(RUN_ID_FILE)
```

`guard-artifacts-committed.sh` exits non-zero unless **both** `git log -1 --oneline -- results/$(RUN_ID)` is non-empty **and** `aws s3api head-object` finds `<run-id>/results/env.json`. `force_destroy = true` on the artifacts bucket is only safe because of that guard.

The Tier L `docker compose down -v` runs on both paths so `make down` is also the correct local cleanup.

### `make all`

```make
all:
ifneq ($(WHERE),local)
	$(error make all is the local path only; the cloud lifecycle is docs/RUNBOOK.md §F)
endif
	$(MAKE) up
	$(MAKE) verify
	$(MAKE) bench
	$(MAKE) profile
	$(MAKE) report
	$(MAKE) down
```

`make all` is deliberately local-only. On the cloud path the middle three targets run in a different shell on a different machine, so a single `make all` would be a documented command that does not work — §14.19. CI runs the local `make all` with `COUNT=2000 REPS=2 SKIP_AA=` on every push, which is what keeps every command in the README true.

---

## Cross-subsystem requirements this design places on others

Listed explicitly so nothing is assumed:

1. **Schema:** `products.price_orig` (immutable, never written) and `orders_scratch` / `order_items_scratch` with DDL identical to the real tables. Without these, per-cell state reset on Tier C is a 4-minute `pg_restore` and the 3-hour budget does not close.
2. **Harness:** `cmd/dblt-bench` must accept `-run-id -variant -label -tier -rep -reps -suite -count -rate -seed -pool-min -pool-max -out -journal` and, in profile mode, the pprof/trace flags above; it must append the journal line shown in §F and write `env.json` fields sourced from `infra/runs/<run-id>.outputs.json`.
3. **Harness:** `git_dirty` is sampled at bench start, not at tag time.
4. **Harness:** all seven variants must connect with `sslmode=verify-full` on **both** tiers (RDS CA bundle at `/opt/db-lt/rds-ca.pem`, Tier L self-signed CA at `/mnt/tls/server.crt`) and as role `bench`, `NOSUPERUSER`, on both.
5. **Seed sizing:** total `pg_database_size('bench')` ≤ 6 GiB including indexes. `make verify` fails above it, because a working set that does not fit `shared_buffers = 8GB` converts the whole thing into a storage benchmark.
6. **Report generator:** must refuse to merge cells whose `env.json.run_id` differs, and must render `reports/noise-floor.md` before any comparison table.

---

## Files this subsystem owns

- `/Users/srikaryaganti/workspaces/personal/blog/` — no files written; this is the design only.
- Target repo paths (to be created in `db-lt`): `infra/{versions,providers,backend,variables,locals,network,main,s3,guardrails,outputs}.tf`, `infra/bootstrap/main.tf`, `infra/modules/bench-host/{main,variables,outputs}.tf` + `user-data.sh.tftpl` + `MODULE.sha256`, `infra/modules/bench-rds/{main,variables,outputs}.tf`, `infra/params/{postgres17.params,unmatchable.txt}`, `infra/envs/{tier-l,tier-c,x86-control}.tfvars`, `infra/tierl/{docker-compose.yml,pg_hba.conf}`, `infra/pricing/us-east-1.json`, `infra/runs/`, `scripts/{preflight.sh,wait-ssm.sh,assert-host.sh,gen-tierl-conf.sh,gen-tierl-tls.sh,migrate.sh,reset-db.sh,postcell-gates.sh,guard-artifacts-committed.sh,pg-session.sh,pg-stat-statements-dump.sh,ceiling.sh}`, `cmd/{dblt-verify,dblt-budget,dblt-journal,dblt-env,dblt-cost,rttprobe}/main.go`, `Makefile`, `docs/RUNBOOK.md`.

## The five things most likely to be attacked, and where each is answered

1. *"Your two tiers ran on different CPUs."* — They did not: `m7g.4xlarge` client with an 8-core / 32 GiB container versus `db.m7g.2xlarge`, same Graviton3 generation. §B, §D.
2. *"Your Postgres configs differed."* — `results/<run-id>/pg_settings_diff.txt` is committed and empty modulo a published allowlist. §D.
3. *"You tuned the database to favour one side."* — One parameter set for the whole matrix, generated from one file, with `synchronous_commit`, `fsync`, `autovacuum` and `default_statistics_target` explicitly untouched and the reasons written down. §B.
4. *"Your network numbers are AWS placement luck."* — There is no placement group to have; instead, same-AZ verified by attestation, ENA allowance counters gated per cell, and a separately published RTT distribution from `cmd/rttprobe`. §B.
5. *"You cherry-picked runs."* — `journal.ndjson` records every cell including invalidated ones with the reason, results are never deleted, and a stop/start mints a new run-id that the report generator refuses to merge. §F.