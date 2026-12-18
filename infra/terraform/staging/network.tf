resource "aws_vpc" "staging" {
  cidr_block           = "10.42.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true
}

resource "aws_internet_gateway" "staging" {
  vpc_id = aws_vpc.staging.id
}

resource "aws_subnet" "public" {
  count             = 2
  vpc_id            = aws_vpc.staging.id
  availability_zone = var.availability_zones[count.index]
  cidr_block        = cidrsubnet(aws_vpc.staging.cidr_block, 8, count.index)
}

resource "aws_subnet" "services" {
  count             = 2
  vpc_id            = aws_vpc.staging.id
  availability_zone = var.availability_zones[count.index]
  cidr_block        = cidrsubnet(aws_vpc.staging.cidr_block, 8, 10 + count.index)
}

resource "aws_subnet" "workers" {
  count                   = 2
  vpc_id                  = aws_vpc.staging.id
  availability_zone       = var.availability_zones[count.index]
  cidr_block              = cidrsubnet(aws_vpc.staging.cidr_block, 8, 20 + count.index)
  map_public_ip_on_launch = false
}

resource "aws_eip" "nat" {
  domain = "vpc"
}

resource "aws_nat_gateway" "staging" {
  allocation_id = aws_eip.nat.id
  subnet_id     = aws_subnet.public[0].id
  depends_on    = [aws_internet_gateway.staging]
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.staging.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.staging.id
  }
}

resource "aws_route_table" "services" {
  vpc_id = aws_vpc.staging.id
  route {
    cidr_block     = "0.0.0.0/0"
    nat_gateway_id = aws_nat_gateway.staging.id
  }
}

resource "aws_route_table" "workers" {
  vpc_id = aws_vpc.staging.id
  # With worker_internet, CPU workers boot a stock image: they install Docker, download the
  # pinned agent and pull the helper image through the NAT, as Nebius workers do over their
  # public addresses. App containers stay on their own internal networks either way.
  dynamic "route" {
    for_each = var.worker_internet ? [1] : []
    content {
      cidr_block     = "0.0.0.0/0"
      nat_gateway_id = aws_nat_gateway.staging.id
    }
  }
}

resource "aws_route_table_association" "public" {
  count          = 2
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

resource "aws_route_table_association" "services" {
  count          = 2
  subnet_id      = aws_subnet.services[count.index].id
  route_table_id = aws_route_table.services.id
}

resource "aws_route_table_association" "workers" {
  count          = 2
  subnet_id      = aws_subnet.workers[count.index].id
  route_table_id = aws_route_table.workers.id
}

resource "aws_security_group" "gateway" {
  name_prefix = "${var.run_id}-gateway-"
  description = "Staging gateways"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_security_group" "worker" {
  name_prefix = "${var.run_id}-worker-"
  description = "Private staging workers"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_security_group" "endpoints" {
  name_prefix = "${var.run_id}-vpce-"
  description = "Systems Manager endpoints"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.staging.id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.workers.id, aws_route_table.services.id]
}

resource "aws_vpc_endpoint" "ssm" {
  for_each            = toset(["ssm", "ssmmessages"])
  vpc_id              = aws_vpc.staging.id
  service_name        = "com.amazonaws.${var.region}.${each.key}"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = aws_subnet.services[*].id
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
}

resource "aws_vpc_security_group_ingress_rule" "ssm_https" {
  for_each = merge(var.build_worker_ami ? { builder = aws_security_group.builder[0].id } : {}, {
    relay = module.turn.security_group_id
    }, { for m in module.turn_b : "relay-b" => m.security_group_id }, {
    worker     = aws_security_group.worker.id
    api        = aws_security_group.control["api"].id
    controller = aws_security_group.control["controller"].id
    gateway    = aws_security_group.gateway.id
    analytics  = aws_security_group.analytics.id
  })
  security_group_id            = aws_security_group.endpoints.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_ssm" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.endpoints.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_s3" {
  security_group_id = aws_security_group.worker.id
  prefix_list_id    = aws_vpc_endpoint.s3.prefix_list_id
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_https" {
  count             = var.worker_internet ? 1 : 0
  security_group_id = aws_security_group.worker.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_ingress_rule" "worker_ingress" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.gateway.id
  ip_protocol                  = "tcp"
  from_port                    = var.worker_ingress_port
  to_port                      = var.worker_ingress_port
}

resource "aws_vpc_security_group_egress_rule" "gateway_to_worker" {
  security_group_id            = aws_security_group.gateway.id
  referenced_security_group_id = aws_security_group.worker.id
  ip_protocol                  = "tcp"
  from_port                    = var.worker_ingress_port
  to_port                      = var.worker_ingress_port
}

# Nebius workers are outside the VPC on ephemeral public IPs, so the gateways must reach their
# mutual-TLS ingress over the internet (through the NAT). The worker side stays strict: its run
# group admits this port only from the NAT's /32. Without this rule the gateway probe never
# passes (R7 L40S 2026-11-24, fixed by hand mid-run; bench run-bench-5 2026-11-26, timed out).
resource "aws_vpc_security_group_egress_rule" "gateway_to_nebius_worker" {
  count             = var.nebius_worker_ingress && !var.worker_links ? 1 : 0
  security_group_id = aws_security_group.gateway.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = var.worker_ingress_port
  to_port           = var.worker_ingress_port
}
