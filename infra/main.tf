terraform {
  required_version = "~> 1.14"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.6"
    }
  }

  # S3 native locking, not DynamoDB. The lock table was always an extra resource to
  # provision, pay for and forget to destroy; S3 conditional writes do the same job
  # with nothing to clean up.
  backend "s3" {
    bucket       = "srkyaganti-bench-tfstate"
    key          = "db-lt/bench.tfstate"
    region       = "us-east-1"
    profile      = "personal"
    encrypt      = true
    use_lockfile = true
  }
}

provider "aws" {
  region  = var.region
  profile = var.profile

  default_tags {
    tags = {
      Project   = "db-lt"
      RunID     = var.run_id
      ManagedBy = "terraform"
      # Every resource carries the teardown command that removes it, so an orphan
      # found weeks later does not require archaeology.
      Teardown = "make down TIER=C"
    }
  }
}

locals {
  name = "db-lt-${var.run_id}"
}
