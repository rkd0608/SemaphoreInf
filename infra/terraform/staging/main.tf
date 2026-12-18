terraform {
  required_version = ">= 1.7"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.17.0"
    }
  }
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account_id]
  default_tags {
    tags = {
      "semaphore:environment" = var.environment
      "semaphore:run"         = var.run_id
    }
  }
}

resource "aws_s3_bucket" "artifacts" {
  bucket_prefix = "${var.run_id}-artifacts-"
  force_destroy = !var.persistent
}

resource "aws_s3_bucket_public_access_block" "artifacts" {
  bucket                  = aws_s3_bucket.artifacts.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_versioning" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  versioning_configuration {
    status = "Enabled"
  }
}

# Hardening E16: ClickHouse backups are kept 30 days. The rule touches only that prefix.
resource "aws_s3_bucket_lifecycle_configuration" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  rule {
    id     = "clickhouse-backups"
    status = "Enabled"
    filter {
      prefix = "clickhouse-backups/"
    }
    expiration {
      days = 30
    }
    noncurrent_version_expiration {
      noncurrent_days = 1
    }
  }
}

module "turn" {
  source     = "../modules/staging-turn"
  depends_on = [aws_route_table_association.public]

  run_id = var.run_id
  # Per run, so each window's Let's Encrypt certificate is a new name, not a duplicate
  # (Let's Encrypt allows five duplicate certificates a week).
  hostname       = "${var.run_id}.${var.turn_hostname}"
  public_zone_id = var.public_zone_id
  network = {
    vpc_id                    = aws_vpc.staging.id
    public_subnet_id          = aws_subnet.public[0].id
    gateway_security_group_id = aws_security_group.gateway.id
    worker_security_group_id  = aws_security_group.worker.id
  }
  relay_ami       = var.relay_ami
  instance_type   = var.relay_instance_type
  client_cidr     = var.operator_cidr
  turn_ports      = var.turn_ports
  worker_ice_port = var.worker_ice_port
  binary_arn      = "${aws_s3_bucket.artifacts.arn}/bootstrap/sema-app"
  token_arn       = "arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/${var.run_id}/turn-control-token"
}

# The second relay (hardening E15), in zone 1 under its own hostname. A separate module call
# keeps the first relay's state address unchanged.
module "turn_b" {
  source     = "../modules/staging-turn"
  count      = var.turn_count > 1 ? 1 : 0
  depends_on = [aws_route_table_association.public]

  run_id         = var.run_id
  name_suffix    = "-b"
  hostname       = "${var.run_id}-b.${var.turn_hostname}"
  public_zone_id = var.public_zone_id
  network = {
    vpc_id                    = aws_vpc.staging.id
    public_subnet_id          = aws_subnet.public[1].id
    gateway_security_group_id = aws_security_group.gateway.id
    worker_security_group_id  = aws_security_group.worker.id
  }
  relay_ami       = var.relay_ami
  instance_type   = var.relay_instance_type
  client_cidr     = var.operator_cidr
  turn_ports      = var.turn_ports
  worker_ice_port = var.worker_ice_port
  binary_arn      = "${aws_s3_bucket.artifacts.arn}/bootstrap/sema-app"
  # Both relays share one control token, so a gateway holds one secret. Accepted risk: one
  # compromised relay host can assign and revoke on the other too (per-relay tokens would need a
  # token map in the gateway).
  token_arn = "arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/${var.run_id}/turn-control-token"
}

output "turn_instance_id" {
  value = module.turn.instance_id
}

output "relay_settings" {
  value = module.turn.relay_settings
}

# Every relay, for the gateways' --turn-control-url list and the deploy tool's relay hosts.
output "relays" {
  value = merge({ relay = module.turn.relay_settings }, {
    for m in module.turn_b : "relay-b" => merge(m.relay_settings, { instance_id = m.instance_id })
  })
}

output "artifact_bucket" {
  value = aws_s3_bucket.artifacts.id
}
