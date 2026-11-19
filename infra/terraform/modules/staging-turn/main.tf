terraform {
  required_version = ">= 1.7"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.17.0"
    }
  }
}

locals {
  tags = {
    "semaphore:environment" = "staging"
    "semaphore:run"         = var.run_id
  }
}

resource "aws_acm_certificate" "relay" {
  domain_name       = var.hostname
  validation_method = "DNS"
  options {
    export = "ENABLED"
  }
  tags = local.tags
}

locals {
  validation = one(aws_acm_certificate.relay.domain_validation_options)
}

resource "aws_route53_record" "validation" {
  zone_id = var.public_zone_id
  name    = local.validation.resource_record_name
  type    = local.validation.resource_record_type
  records = [local.validation.resource_record_value]
  ttl     = 60
}

resource "aws_acm_certificate_validation" "relay" {
  certificate_arn         = aws_acm_certificate.relay.arn
  validation_record_fqdns = [aws_route53_record.validation.fqdn]
}

resource "aws_security_group" "relay" {
  name_prefix = "${var.run_id}-turn-"
  description = "Staging TURN relay"
  vpc_id      = var.network.vpc_id
  tags        = local.tags
}

resource "aws_vpc_security_group_ingress_rule" "clients" {
  for_each          = toset(["tcp", "udp"])
  security_group_id = aws_security_group.relay.id
  cidr_ipv4         = var.client_cidr
  ip_protocol       = each.key
  from_port         = var.turn_ports.first
  to_port           = var.turn_ports.last
  tags              = local.tags
}

resource "aws_vpc_security_group_ingress_rule" "gateway_control" {
  security_group_id            = aws_security_group.relay.id
  referenced_security_group_id = var.network.gateway_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = 8099
  to_port                      = 8099
  tags                         = local.tags
}

resource "aws_vpc_security_group_egress_rule" "gateway_control" {
  security_group_id            = var.network.gateway_security_group_id
  referenced_security_group_id = aws_security_group.relay.id
  ip_protocol                  = "tcp"
  from_port                    = 8099
  to_port                      = 8099
  tags                         = local.tags
}

resource "aws_vpc_security_group_egress_rule" "worker_ice" {
  security_group_id            = aws_security_group.relay.id
  referenced_security_group_id = var.network.worker_security_group_id
  ip_protocol                  = "udp"
  from_port                    = var.worker_ice_port
  to_port                      = var.worker_ice_port
  tags                         = local.tags
}

resource "aws_vpc_security_group_ingress_rule" "worker_ice" {
  security_group_id            = var.network.worker_security_group_id
  referenced_security_group_id = aws_security_group.relay.id
  ip_protocol                  = "udp"
  from_port                    = var.worker_ice_port
  to_port                      = var.worker_ice_port
  tags                         = local.tags
}

resource "aws_vpc_security_group_egress_rule" "aws_https" {
  security_group_id = aws_security_group.relay.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  tags              = local.tags
}

resource "aws_iam_role" "relay" {
  name_prefix = "${var.run_id}-turn-"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
  tags = local.tags
}

resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.relay.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_role_policy" "bootstrap" {
  name = "RelayBootstrap"
  role = aws_iam_role.relay.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "acm:ExportCertificate"
      Resource = aws_acm_certificate_validation.relay.certificate_arn
      }, {
      Effect   = "Allow"
      Action   = "s3:GetObject"
      Resource = var.binary_arn
      }, {
      Effect   = "Allow"
      Action   = "ssm:GetParameter"
      Resource = var.token_arn
      }, {
      # AmazonSSMManagedInstanceCore otherwise permits account-wide parameter reads.
      Effect      = "Deny"
      Action      = ["ssm:GetParameter", "ssm:GetParameters"]
      NotResource = var.token_arn
      }, {
      Effect   = "Deny"
      Action   = "ssm:GetParametersByPath"
      Resource = "*"
    }]
  })
}

resource "aws_iam_instance_profile" "relay" {
  name_prefix = "${var.run_id}-turn-"
  role        = aws_iam_role.relay.name
  tags        = local.tags
}

resource "aws_instance" "relay" {
  ami                         = var.relay_ami
  instance_type               = var.instance_type
  subnet_id                   = var.network.public_subnet_id
  vpc_security_group_ids      = [aws_security_group.relay.id]
  iam_instance_profile        = aws_iam_instance_profile.relay.name
  associate_public_ip_address = false
  # One-minute CloudWatch points, so short workload windows have data (Plan 20).
  monitoring = true

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    encrypted             = true
    delete_on_termination = true
    volume_type           = "gp3"
  }

  tags        = local.tags
  volume_tags = local.tags
}

resource "aws_eip" "relay" {
  domain = "vpc"
  tags   = local.tags
}

resource "aws_eip_association" "relay" {
  allocation_id = aws_eip.relay.id
  instance_id   = aws_instance.relay.id
}

resource "aws_route53_record" "relay" {
  zone_id = var.public_zone_id
  name    = var.hostname
  type    = "A"
  records = [aws_eip.relay.public_ip]
  ttl     = 60

  depends_on = [aws_eip_association.relay]
}
