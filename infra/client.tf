# The benchmark client.
#
# Hyperthreading is disabled. It is one block of configuration and the single
# largest reduction in run-to-run variance available: with SMT on, two hardware
# threads share execution units, so a neighbouring goroutine changes your timing.
#
# r7i.4xlarge is 16 vCPU = 8 physical cores. With threads_per_core = 1 the instance
# presents 8 CPUs, which the run then partitions: 4 for the Tier L PostgreSQL
# container, 4 for the benchmark process. Without that split the client and the
# server fight for the same cores and "driver CPU" becomes a measurement of
# scheduler luck.

resource "aws_iam_role" "client" {
  name = "${local.name}-client"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

# SSM rather than SSH: no open port, no key pair to leak, no bastion.
resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.client.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_role_policy" "artifacts" {
  name = "artifacts"
  role = aws_iam_role.client.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["s3:PutObject", "s3:GetObject", "s3:ListBucket"]
        Resource = [aws_s3_bucket.artifacts.arn, "${aws_s3_bucket.artifacts.arn}/*"]
      },
      {
        Effect   = "Allow"
        Action   = ["secretsmanager:GetSecretValue"]
        Resource = [aws_secretsmanager_secret.db.arn]
      },
      {
        # Read-only, and pulled only AFTER a session completes. A CloudWatch call
        # during a measured window would put traffic on the NIC whose latency the
        # cloud tier exists to measure.
        Effect   = "Allow"
        Action   = ["cloudwatch:GetMetricData", "pi:GetResourceMetrics", "rds:DescribeDBInstances"]
        Resource = "*"
      },
    ]
  })
}

resource "aws_iam_instance_profile" "client" {
  name = "${local.name}-client"
  role = aws_iam_role.client.name
}

# Artifacts are pushed here before `make down`, so a teardown cannot destroy the
# only copy of a run.
resource "aws_s3_bucket" "artifacts" {
  bucket        = "${local.name}-artifacts"
  force_destroy = true
}

resource "aws_s3_bucket_public_access_block" "artifacts" {
  bucket                  = aws_s3_bucket.artifacts.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_instance" "client" {
  ami               = var.client_ami_id
  instance_type     = var.client_instance_type
  subnet_id         = aws_subnet.client.id
  availability_zone = var.az

  vpc_security_group_ids = [aws_security_group.client.id]
  iam_instance_profile   = aws_iam_instance_profile.client.name

  # No spot, which is why there is no instance_market_options block at all —
  # on-demand is what you get by omitting it. An interruption mid-run does not cost
  # money; it costs the run, and it truncates the sample silently.

  cpu_options {
    core_count       = 8
    threads_per_core = 1
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 300
    iops        = 12000
    throughput  = 500
  }

  metadata_options {
    http_tokens   = "required"
    http_endpoint = "enabled"
  }

  user_data = templatefile("${path.module}/user-data.sh.tftpl", {
    auto_shutdown_minutes = var.auto_shutdown_minutes
    postgres_image        = local.postgres_image
    run_id                = var.run_id
  })

  # Changing user-data must rebuild the box: a half-configured instance that boots
  # with the old toolchain is worse than a failed apply.
  user_data_replace_on_change = true

  tags = { Name = "${local.name}-client" }
}

# Read from infra/params/images.env rather than duplicated here, so the Docker
# digest cannot drift between the local tier, CI and the cloud tier.
locals {
  images_env = { for line in split("\n", file("${path.module}/params/images.env")) :
    trimspace(split("=", line)[0]) => trimspace(join("=", slice(split("=", line), 1, length(split("=", line)))))
    if length(split("=", line)) > 1 && !startswith(trimspace(line), "#")
  }
  postgres_image = local.images_env["POSTGRES_IMAGE"]
}
