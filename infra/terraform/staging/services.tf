locals {
  service_roles = toset(["api", "gateway", "controller"])
  gateways = {
    for index, name in slice(["gateway-a", "gateway-b"], 0, var.gateway_count) :
    name => { role = "gateway", zone = index }
  }
  services = merge({
    api        = { role = "api", zone = 0 }
    controller = { role = "controller", zone = 0 }
  }, local.gateways)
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
  vpc_security_group_ids      = [local.database_clients[each.value.role]]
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
  }
  tags = { "semaphore:role" = each.key }
  volume_tags = {
    "semaphore:environment" = "staging"
    "semaphore:run"         = var.run_id
  }
}

locals {
  attachments = merge({
    public-api   = { group = "public-api", service = "api" }
    internal-api = { group = "internal-api", service = "api" }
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
  value = {
    api_origin     = "https://${var.api_hostname}"
    db_address     = aws_db_instance.staging.address
    db_secret_arn  = aws_db_instance.staging.master_user_secret[0].secret_arn
    worker_subnet  = aws_subnet.workers[0].id
    worker_zone    = var.availability_zones[0]
    worker_vpc     = aws_vpc.staging.id
    worker_group   = aws_security_group.worker.id
    worker_profile = aws_iam_instance_profile.worker.arn
    worker_port    = var.worker_ingress_port
  }
}
