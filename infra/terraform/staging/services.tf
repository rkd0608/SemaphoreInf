locals {
  service_roles = toset(["api", "gateway", "controller", "analytics"])
  gateways = {
    for index, name in slice(["gateway-a", "gateway-b"], 0, var.gateway_count) :
    name => { role = "gateway", zone = index }
  }
  # The second controller and API host run in zone 1, so one zone's loss leaves both roles up.
  controllers = { for index, name in slice(["controller", "controller-b"], 0, var.controller_count) : name => { role = "controller", zone = index } }
  apis        = { for index, name in slice(["api", "api-b"], 0, var.api_count) : name => { role = "api", zone = index } }
  services = merge(local.controllers, local.apis, {
    # The console's ClickHouse (ADR-101): reachable only from the API and controller.
    analytics = { role = "analytics", zone = 0 }
  }, local.gateways)
  service_groups = merge(local.database_clients, { analytics = aws_security_group.analytics.id })
  clickhouse_clients = {
    api        = aws_security_group.control["api"].id
    controller = aws_security_group.control["controller"].id
  }
}

resource "aws_security_group" "analytics" {
  name_prefix = "${var.run_id}-analytics-"
  description = "Staging ClickHouse"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_vpc_security_group_ingress_rule" "clickhouse" {
  for_each                     = local.clickhouse_clients
  security_group_id            = aws_security_group.analytics.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 8123
  to_port                      = 8123
}

resource "aws_vpc_security_group_egress_rule" "clickhouse" {
  for_each                     = local.clickhouse_clients
  security_group_id            = each.value
  referenced_security_group_id = aws_security_group.analytics.id
  ip_protocol                  = "tcp"
  from_port                    = 8123
  to_port                      = 8123
}

# Package repositories, the bootstrap archive in S3 and Systems Manager, all over HTTPS.
resource "aws_vpc_security_group_egress_rule" "analytics_https" {
  security_group_id = aws_security_group.analytics.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_security_group" "control" {
  for_each    = toset(["api", "controller"])
  name_prefix = "${var.run_id}-${each.key}-"
  description = "Staging ${each.key}"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_vpc_security_group_egress_rule" "service_https" {
  for_each          = local.database_clients
  security_group_id = each.value
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_instance" "service" {
  for_each                    = local.services
  ami                         = var.relay_ami
  instance_type               = var.service_instance_type
  subnet_id                   = aws_subnet.services[each.value.zone].id
  vpc_security_group_ids      = [local.service_groups[each.value.role]]
  iam_instance_profile        = aws_iam_instance_profile.service[each.value.role].name
  associate_public_ip_address = false
  # One-minute CloudWatch points, so short workload windows have data (Plan 20).
  monitoring = true

  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  root_block_device {
    encrypted             = true
    delete_on_termination = true
    volume_type           = "gp3"
    # One serialized maximum-size (32 GiB) artifact verification plus OS/log headroom.
    # Scratch is deleted after verification; serving copies live on the workers.
    volume_size = local.services[each.key].role == "api" ? 80 : null
  }
  tags = { "semaphore:role" = each.key }
  volume_tags = {
    "semaphore:environment" = var.environment
    "semaphore:run"         = var.run_id
  }
}

locals {
  attachments = merge({
    for pair in setproduct(["public-api", "internal-api"], keys(local.apis)) :
    (pair[1] == "api" ? pair[0] : "${pair[0]}-${pair[1]}") => { group = pair[0], service = pair[1] }
    }, {
    for name, gateway in local.gateways : name => { group = "public-gateway", service = name }
  })
}

resource "aws_lb_target_group_attachment" "service" {
  for_each         = local.attachments
  target_group_arn = aws_lb_target_group.service[each.value.group].arn
  target_id        = aws_instance.service[each.value.service].id
}

output "services" {
  value = {
    for name, node in aws_instance.service : name => {
      instance_id = node.id
      role        = local.services[name].role
      private_ip  = node.private_ip
    }
  }
}

output "target_groups" {
  value = { for name, group in aws_lb_target_group.service : name => group.arn }
}

output "control_settings" {
  value = merge({
    api_origin             = "https://${var.api_hostname}"
    console_origin         = "https://${var.console_hostname == "" ? var.api_hostname : var.console_hostname}"
    db_address             = aws_db_instance.staging.address
    db_secret_arn          = aws_db_instance.staging.master_user_secret[0].secret_arn
    worker_subnet          = aws_subnet.workers[0].id
    worker_zone            = var.availability_zones[0]
    worker_vpc             = aws_vpc.staging.id
    worker_group           = aws_security_group.worker.id
    worker_profile         = aws_iam_instance_profile.worker.arn
    worker_port            = var.worker_ingress_port
    gateway_security_group = aws_security_group.gateway.id
    # The services' one outbound address (NAT): what a Nebius worker sees the gateways as (R6).
    egress_ip = aws_eip.nat.public_ip
    }, var.nebius_worker_ingress ? {
    nebius_worker_origin = "https://${var.api_hostname}:${local.nebius_worker_port}"
  } : {})
}
