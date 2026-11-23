resource "aws_acm_certificate" "api" {
  domain_name       = var.api_hostname
  validation_method = "DNS"
}

locals {
  api_validation = one(aws_acm_certificate.api.domain_validation_options)
  target_ports   = { api = 8080, gateway = 8081 }
}

resource "aws_route53_record" "api_validation" {
  zone_id = var.public_zone_id
  name    = local.api_validation.resource_record_name
  type    = local.api_validation.resource_record_type
  ttl     = 60
  records = [local.api_validation.resource_record_value]
}

resource "aws_acm_certificate_validation" "api" {
  certificate_arn         = aws_acm_certificate.api.arn
  validation_record_fqdns = [aws_route53_record.api_validation.fqdn]
}

resource "aws_security_group" "edge" {
  for_each    = toset(["public", "internal"])
  name_prefix = "${var.run_id}-${each.key}-"
  description = "Staging ${each.key} API load balancer"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_vpc_security_group_ingress_rule" "public_https" {
  security_group_id = aws_security_group.edge["public"].id
  cidr_ipv4         = var.operator_cidr
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_ingress_rule" "internal_https" {
  for_each = {
    worker     = aws_security_group.worker.id
    controller = aws_security_group.control["controller"].id
  }
  security_group_id            = aws_security_group.edge["internal"].id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_to_api" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.edge["internal"].id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

locals {
  target_security_groups = {
    api     = aws_security_group.control["api"].id
    gateway = aws_security_group.gateway.id
  }
  edge_routes = {
    public-api     = { source = "public", target = "api" }
    public-gateway = { source = "public", target = "gateway" }
    internal-api   = { source = "internal", target = "api" }
  }
}

resource "aws_vpc_security_group_ingress_rule" "backend" {
  for_each                     = local.edge_routes
  security_group_id            = local.target_security_groups[each.value.target]
  referenced_security_group_id = aws_security_group.edge[each.value.source].id
  ip_protocol                  = "tcp"
  from_port                    = local.target_ports[each.value.target]
  to_port                      = local.target_ports[each.value.target]
}

resource "aws_vpc_security_group_egress_rule" "backend" {
  for_each                     = local.edge_routes
  security_group_id            = aws_security_group.edge[each.value.source].id
  referenced_security_group_id = local.target_security_groups[each.value.target]
  ip_protocol                  = "tcp"
  from_port                    = local.target_ports[each.value.target]
  to_port                      = local.target_ports[each.value.target]
}

resource "aws_lb" "api" {
  for_each           = toset(["public", "internal"])
  name_prefix        = each.key == "public" ? "w0pub-" : "w0int-"
  internal           = each.key == "internal"
  load_balancer_type = "application"
  subnets            = each.key == "internal" ? aws_subnet.services[*].id : aws_subnet.public[*].id
  security_groups    = [aws_security_group.edge[each.key].id]
  idle_timeout       = 3600
}

locals {
  target_groups = {
    public-api     = "api"
    internal-api   = "api"
    public-gateway = "gateway"
  }
}

locals {
  # ADR-094: a gateway fails /readyz on SIGTERM, keeps serving for its readiness wait (two
  # check intervals), then drains for gateway_drain_seconds. The balancer must notice within
  # that wait, and must not cut connections before the drain ends.
  gateway_drain_seconds = 30
  health_checks = {
    api     = { path = "/", matcher = "200-499", deregistration_delay = 30 }
    gateway = { path = "/readyz", matcher = "200", deregistration_delay = local.gateway_drain_seconds }
  }
}

resource "aws_lb_target_group" "service" {
  for_each             = local.target_groups
  name_prefix          = each.value == "api" ? "w0api-" : "w0gw-"
  protocol             = "HTTP"
  port                 = local.target_ports[each.value]
  vpc_id               = aws_vpc.staging.id
  deregistration_delay = local.health_checks[each.value].deregistration_delay

  health_check {
    path                = local.health_checks[each.value].path
    matcher             = local.health_checks[each.value].matcher
    interval            = 5
    timeout             = 2
    healthy_threshold   = 2
    unhealthy_threshold = 2
  }
}

resource "aws_lb_listener" "api" {
  for_each          = aws_lb.api
  load_balancer_arn = each.value.arn
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = aws_acm_certificate_validation.api.certificate_arn
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.service["${each.key}-api"].arn
  }
}

resource "aws_lb_listener_rule" "sessions" {
  for_each = {
    websocket = {
      priority = 10
      paths    = ["/v1/apps/*/sessions", "/v1/apps/*/sessions/*/resume"]
    }
    webrtc = {
      priority = 11
      paths    = ["/v1/apps/*/webrtc-sessions", "/v1/apps/*/webrtc-sessions/*"]
    }
    http_stream = {
      priority = 12
      paths    = ["/v1/apps/*/stream", "/v1/apps/*/stream/*"]
    }
  }
  listener_arn = aws_lb_listener.api["public"].arn
  priority     = each.value.priority
  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.service["public-gateway"].arn
  }
  condition {
    path_pattern {
      values = each.value.paths
    }
  }
}

resource "aws_route53_zone" "api_private" {
  name = var.api_hostname
  vpc {
    vpc_id = aws_vpc.staging.id
  }
}

resource "aws_route53_record" "api" {
  for_each = aws_lb.api
  zone_id  = each.key == "internal" ? aws_route53_zone.api_private.zone_id : var.public_zone_id
  name     = var.api_hostname
  type     = "A"
  alias {
    name                   = each.value.dns_name
    zone_id                = each.value.zone_id
    evaluate_target_health = true
  }
}
