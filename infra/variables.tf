variable "profile" {
  description = "AWS CLI profile. Personal account, never the employer one."
  type        = string
  default     = "personal"
}

variable "region" {
  type    = string
  default = "us-east-1"
}

variable "az" {
  description = <<-EOT
    Both the client and the database live here. Same-AZ is not an optimisation, it
    is the experiment: the cross-tier comparison is meant to isolate a realistic
    in-datacentre network hop, and a cross-AZ placement would measure a different
    and much larger one.
  EOT
  type        = string
  default     = "us-east-1a"
}

variable "client_instance_type" {
  description = <<-EOT
    Memory-optimised on purpose. Tier L only isolates driver CPU if the ~29 GB
    dataset is cache-resident and the client never shares a core with PostgreSQL,
    which needs >= 48 GiB and eight physical cores to partition.
  EOT
  type        = string
  default     = "r7i.4xlarge"
}

variable "client_ami_id" {
  description = <<-EOT
    Pinned by id, never a most_recent lookup. `data "aws_ami"` with
    most_recent = true is a floating :latest tag wearing a hat, and it silently
    changes the kernel between runs. Recorded in env.json.

    Amazon Linux 2023, us-east-1, x86_64. Re-pin deliberately, in a commit.
  EOT
  type        = string
  default     = "ami-052064a798f08f0d3"
}

variable "db_instance_class" {
  description = <<-EOT
    Intel, matching the client's microarchitecture. Graviton is cheaper, but the
    headline is a comparison between the two tiers, and an ISA difference inside
    that number would be indistinguishable from the network effect it is meant to
    isolate.
  EOT
  type        = string
  default     = "db.m7i.2xlarge"
}

variable "db_engine_version" {
  description = "Pinned to the minor. Must equal the Docker image's minor in infra/params/images.env."
  type        = string
  default     = "17.10"
}

variable "db_allocated_storage_gb" {
  description = <<-EOT
    400, not 200. RDS only permits provisioning IOPS above the 3,000 baseline once
    allocated storage is large enough; below that the setting is silently clamped
    and you get baseline performance while believing you asked for more.
  EOT
  type        = number
  default     = 400
}

variable "db_iops" {
  type    = number
  default = 12000
}

variable "db_throughput_mibps" {
  type    = number
  default = 500
}

variable "auto_shutdown_minutes" {
  description = <<-EOT
    Computed from the planned cell count by the operator, not fixed.

    The methodology mandates an auto-shutdown guard but assumes a run shorter than
    it. The full matrix is 10-14 hours; a 90-minute default would kill the box a
    fifth of the way in and destroy the session. Set this to the projected wall
    clock plus a margin, and check `make budget` first.
  EOT
  type        = number
  default     = 240
}

variable "run_id" {
  description = "Tags every resource, so an orphan is traceable to the run that made it."
  type        = string
}
