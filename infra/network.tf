# A dedicated VPC rather than the default one.
#
# The default VPC is shared with whatever else the account does, so its security
# groups, route tables and NACLs are not under this benchmark's control — and a
# neighbour's change would be invisible in env.json while being visible in the
# numbers.

resource "aws_vpc" "bench" {
  cidr_block           = "10.42.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = local.name }
}

resource "aws_internet_gateway" "bench" {
  vpc_id = aws_vpc.bench.id
  tags   = { Name = local.name }
}

resource "aws_subnet" "client" {
  vpc_id                  = aws_vpc.bench.id
  cidr_block              = "10.42.1.0/24"
  availability_zone       = var.az
  map_public_ip_on_launch = true
  tags                    = { Name = "${local.name}-client" }
}

# RDS requires a subnet group spanning at least two availability zones even for a
# Single-AZ instance. The second subnet exists only to satisfy that; no instance is
# ever placed in it, and the database is pinned to var.az.
resource "aws_subnet" "db_primary" {
  vpc_id            = aws_vpc.bench.id
  cidr_block        = "10.42.2.0/24"
  availability_zone = var.az
  tags              = { Name = "${local.name}-db-a" }
}

resource "aws_subnet" "db_secondary" {
  vpc_id            = aws_vpc.bench.id
  cidr_block        = "10.42.3.0/24"
  availability_zone = "${substr(var.az, 0, length(var.az) - 1)}b"
  tags              = { Name = "${local.name}-db-b" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.bench.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.bench.id
  }
  tags = { Name = local.name }
}

resource "aws_route_table_association" "client" {
  subnet_id      = aws_subnet.client.id
  route_table_id = aws_route_table.public.id
}

resource "aws_db_subnet_group" "bench" {
  name       = local.name
  subnet_ids = [aws_subnet.db_primary.id, aws_subnet.db_secondary.id]
}

# No inbound SSH from anywhere. Access is via SSM Session Manager, which needs no
# open port, no key pair to leak, and no bastion.
resource "aws_security_group" "client" {
  name   = "${local.name}-client"
  vpc_id = aws_vpc.bench.id

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${local.name}-client" }
}

resource "aws_security_group" "db" {
  name   = "${local.name}-db"
  vpc_id = aws_vpc.bench.id

  ingress {
    description     = "PostgreSQL from the benchmark client only"
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_security_group.client.id]
  }

  tags = { Name = "${local.name}-db" }
}
