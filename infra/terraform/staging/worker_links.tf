# ADR-120: TCP pass-through preserves the worker/gateway mutual TLS exchange.
# One listener per gateway keeps routing deterministic: every worker links to
# each gateway, rather than randomly landing twice on the same fleet member.
variable "worker_links" {
  type        = bool
  default     = false
  description = "Enable private Nebius workers' outbound mutual-TLS gateway links."
}

resource "aws_security_group" "worker_links" {
  count       = var.worker_links ? 1 : 0
  name_prefix = "${var.run_id}-worker-links-"
  description = "Worker mutual TLS links only"
  vpc_id      = aws_vpc.staging.id
}
resource "aws_eip" "worker_links" {
  count  = var.worker_links ? 2 : 0
  domain = "vpc"
}
resource "aws_lb" "worker_links" {
  count                            = var.worker_links ? 1 : 0
  name_prefix                      = "w0lnk-"
  load_balancer_type               = "network"
  internal                         = false
  enable_cross_zone_load_balancing = true
  security_groups                  = [aws_security_group.worker_links[0].id]
  dynamic "subnet_mapping" {
    for_each = { for index, subnet in aws_subnet.public : tostring(index) => subnet }
    content {
      subnet_id     = subnet_mapping.value.id
      allocation_id = aws_eip.worker_links[tonumber(subnet_mapping.key)].id
    }
  }
}
resource "aws_vpc_security_group_ingress_rule" "worker_links" {
  for_each          = var.worker_links ? local.gateways : {}
  security_group_id = aws_security_group.worker_links[0].id
  ip_protocol       = "tcp"
  # Nebius private egress addresses are shared and dynamic. Mutual TLS validates
  # exact allocation and epoch; there is no trusted source-IP assertion here.
  cidr_ipv4 = "0.0.0.0/0"
  from_port = 18444 + each.value.zone
  to_port   = 18444 + each.value.zone
}
resource "aws_vpc_security_group_egress_rule" "worker_links" {
  count                        = var.worker_links ? 1 : 0
  security_group_id            = aws_security_group.worker_links[0].id
  referenced_security_group_id = aws_security_group.gateway.id
  ip_protocol                  = "tcp"
  from_port                    = 18444
  to_port                      = 18444
}
resource "aws_vpc_security_group_ingress_rule" "gateway_worker_links" {
  count                        = var.worker_links ? 1 : 0
  security_group_id            = aws_security_group.gateway.id
  referenced_security_group_id = aws_security_group.worker_links[0].id
  ip_protocol                  = "tcp"
  from_port                    = 18444
  to_port                      = 18444
}
resource "aws_lb_target_group" "worker_links" {
  for_each             = var.worker_links ? local.gateways : {}
  name_prefix          = "w0lnk-"
  protocol             = "TCP"
  port                 = 18444
  vpc_id               = aws_vpc.staging.id
  preserve_client_ip   = false
  deregistration_delay = 30
  health_check {
    protocol = "TCP"
    port     = "traffic-port"
  }
}
resource "aws_lb_target_group_attachment" "worker_links" {
  for_each         = aws_lb_target_group.worker_links
  target_group_arn = each.value.arn
  target_id        = aws_instance.service[each.key].id
  port             = 18444
}
resource "aws_lb_listener" "worker_links" {
  for_each          = aws_lb_target_group.worker_links
  load_balancer_arn = aws_lb.worker_links[0].arn
  protocol          = "TCP"
  port              = 18444 + local.gateways[each.key].zone
  default_action {
    type             = "forward"
    target_group_arn = each.value.arn
  }
}
output "worker_link_settings" {
  value = var.worker_links ? {
    addresses       = [for name, gateway in local.gateways : "${aws_lb.worker_links[0].dns_name}:${18444 + gateway.zone}"]
    destination_ips = aws_eip.worker_links[*].public_ip
  } : null
}
