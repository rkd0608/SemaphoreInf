# Plan-23 in-region load client (fairness rule 1: never the operator's Mac).
#
# A separate root so it can be added to a kept staging stack whose own Terraform is pinned:
# its inputs are read from that stack's state, and staging teardown destroys it first.
# One non-burstable host in the staging services subnet; it leaves through the stack's NAT,
# so both arms (the public API edge and the raw container) see the NAT's single address.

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
      "semaphore:environment" = "staging"
      "semaphore:run"         = var.run_id
      "semaphore:role"        = "bench-client"
    }
  }
}

locals {
  ec2_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
  bucket_arn = "arn:aws:s3:::${var.artifact_bucket}"
}

resource "aws_security_group" "client" {
  name_prefix = "${var.run_id}-bench-client-"
  description = "Plan-23 in-region load client"
  vpc_id      = var.vpc_id
}

# The public API edge, S3 and Systems Manager are all HTTPS.
resource "aws_vpc_security_group_egress_rule" "https" {
  security_group_id = aws_security_group.client.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

# The raw same-GPU container (direct arm) on Nebius.
resource "aws_vpc_security_group_egress_rule" "raw_container" {
  security_group_id = aws_security_group.client.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = var.raw_port
  to_port           = var.raw_port
}

resource "aws_vpc_security_group_ingress_rule" "endpoints" {
  security_group_id            = var.endpoints_security_group_id
  referenced_security_group_id = aws_security_group.client.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

# The client reaches the public edge through the NAT (hairpin), as a customer would.
resource "aws_vpc_security_group_ingress_rule" "public_edge" {
  security_group_id = var.public_edge_security_group_id
  cidr_ipv4         = var.nat_cidr
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_iam_role" "client" {
  name_prefix        = "${var.run_id}-bench-"
  assume_role_policy = local.ec2_trust
}

resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.client.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_role_policy" "client" {
  role = aws_iam_role.client.id
  name = "BenchClientExchange"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
      Resource = "${local.bucket_arn}/bench/*"
      }, {
      Effect   = "Deny"
      Action   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"]
      Resource = "*"
    }]
  })
}

resource "aws_iam_instance_profile" "client" {
  name_prefix = "${var.run_id}-bench-"
  role        = aws_iam_role.client.name
}

resource "aws_instance" "client" {
  ami                         = var.ami
  instance_type               = var.instance_type
  subnet_id                   = var.subnet_id
  vpc_security_group_ids      = [aws_security_group.client.id]
  iam_instance_profile        = aws_iam_instance_profile.client.name
  associate_public_ip_address = false
  monitoring                  = true

  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  root_block_device {
    encrypted             = true
    delete_on_termination = true
    volume_type           = "gp3"
  }
  volume_tags = {
    "semaphore:environment" = "staging"
    "semaphore:run"         = var.run_id
  }
}

output "instance_id" {
  value = aws_instance.client.id
}

output "security_group_id" {
  value = aws_security_group.client.id
}
