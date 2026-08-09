# The database under test.
#
# Every non-default parameter below is set for a reason, and the ones NOT set are as
# important: tuning the server out from under the benchmark makes it a different
# experiment. The rule applied here is that a parameter may be pinned for
# *determinism* but not for *speed*.

resource "random_password" "db" {
  length  = 32
  special = false
}

# The password lives in Secrets Manager, never in terraform.tfvars (which is
# committed per run) and never in env.json (which is published). Terraform state
# still contains it, which is why the state bucket is encrypted and private — that
# limitation is stated rather than papered over.
#
# IAM database authentication would remove the password entirely, and it is
# deliberately not used: its tokens expire every 15 minutes, so a long session would
# refresh mid-run and put a token exchange inside a measured window.
resource "aws_secretsmanager_secret" "db" {
  name                    = "${local.name}-db"
  recovery_window_in_days = 0
}

resource "aws_secretsmanager_secret_version" "db" {
  secret_id     = aws_secretsmanager_secret.db.id
  secret_string = jsonencode({ username = "dblt", password = random_password.db.result })
}

resource "aws_db_parameter_group" "bench" {
  name   = local.name
  family = "postgres17"

  # Required for the SQL-equivalence gate. Needs a reboot on RDS, which is why it is
  # a parameter group rather than a session setting.
  parameter {
    name         = "shared_preload_libraries"
    value        = "pg_stat_statements"
    apply_method = "pending-reboot"
  }

  # Determinism, not speed. Left at the default, the planner may switch from a
  # custom to a generic plan after the fifth execution of a prepared statement, per
  # connection — so a pool can sit half-switched and produce bimodal latency that
  # looks exactly like driver overhead. The warm-up executes each statement eight
  # times to settle this; pinning the mode as well makes the axis explicit.
  parameter {
    name  = "plan_cache_mode"
    value = "auto"
  }

  # Parallel query is disabled. Not to make anything faster — to stop a suite's plan
  # flipping between parallel and serial between windows, which is a several-fold
  # change attributed to whichever variant was unlucky.
  parameter {
    name  = "max_parallel_workers_per_gather"
    value = "0"
  }

  # JIT off for the same reason: it engages above a cost threshold, so a plan near
  # that threshold compiles in some windows and not others.
  parameter {
    name  = "jit"
    value = "off"
  }

  parameter {
    name  = "track_io_timing"
    value = "on"
  }

  parameter {
    name  = "pg_stat_statements.track"
    value = "all"
  }

  # NOT set, deliberately, and listed so the omission is visible:
  #
  #   shared_buffers        left at the RDS default formula, and matched on the
  #                         Tier L container rather than tuned here. Raising it
  #                         would make the dataset fit in cache and turn the
  #                         benchmark into a memory test.
  #   work_mem              default. Raising it changes join strategies.
  #   synchronous_commit    default (on). Turning it off would make the write
  #                         suite dramatically faster and measure a different
  #                         durability guarantee from the local tier.
  #   effective_cache_size  default. It is a planner hint; changing it changes
  #                         plans, which is the one thing that must not vary.
}

resource "aws_db_instance" "bench" {
  identifier     = local.name
  engine         = "postgres"
  engine_version = var.db_engine_version
  instance_class = var.db_instance_class

  db_name  = "dblt"
  username = "dblt"
  password = random_password.db.result

  allocated_storage     = var.db_allocated_storage_gb
  max_allocated_storage = 0 # no autoscaling: storage growing mid-run changes the device
  storage_type          = "gp3"
  iops                  = var.db_iops
  storage_throughput    = var.db_throughput_mibps
  storage_encrypted     = true

  availability_zone      = var.az
  multi_az               = false # a synchronous standby would add a network hop to every commit
  db_subnet_group_name   = aws_db_subnet_group.bench.name
  vpc_security_group_ids = [aws_security_group.db.id]
  publicly_accessible    = false

  parameter_group_name = aws_db_parameter_group.bench.name

  # Never upgrade underneath a run. A minor version change between two sessions
  # would make the cross-session comparison meaningless with nothing in env.json
  # saying so.
  auto_minor_version_upgrade = false

  # A benchmark database is disposable by construction: every byte in it is
  # reproducible from `make seed` and a seed number.
  backup_retention_period  = 0
  skip_final_snapshot      = true
  delete_automated_backups = true
  deletion_protection      = false

  # Enhanced monitoring at 1 Hz, which is far better resolution than CloudWatch's
  # 60-second period. Enabled only because it runs server-side and cannot perturb
  # the client's measurement.
  monitoring_interval = 1
  monitoring_role_arn = aws_iam_role.rds_monitoring.arn

  performance_insights_enabled          = true
  performance_insights_retention_period = 7

  apply_immediately = true
}

resource "aws_iam_role" "rds_monitoring" {
  name = "${local.name}-rds-monitoring"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "monitoring.rds.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "rds_monitoring" {
  role       = aws_iam_role.rds_monitoring.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonRDSEnhancedMonitoringRole"
}
