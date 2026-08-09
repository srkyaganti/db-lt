output "client_instance_id" {
  value = aws_instance.client.id
}

output "client_private_ip" {
  value = aws_instance.client.private_ip
}

output "db_endpoint" {
  value = aws_db_instance.bench.endpoint
}

output "db_secret_arn" {
  description = "Fetch with: aws secretsmanager get-secret-value --secret-id <arn>"
  value       = aws_secretsmanager_secret.db.arn
}

output "artifacts_bucket" {
  value = aws_s3_bucket.artifacts.id
}

# Folded into env.json, so a published number always carries the machine that
# produced it.
output "env_fragment" {
  value = {
    tier              = "C"
    az                = var.az
    client_instance   = var.client_instance_type
    client_ami        = var.client_ami_id
    db_instance_class = var.db_instance_class
    db_engine_version = var.db_engine_version
    db_storage_gb     = var.db_allocated_storage_gb
    db_iops           = var.db_iops
    postgres_image    = local.postgres_image
    hyperthreading    = "disabled"
  }
}

output "estimated_cost_usd_per_hour" {
  description = "Verified against the AWS Pricing API on 2026-08-09. Re-verify before publishing."
  value       = 1.77
}
