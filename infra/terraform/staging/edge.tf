resource "aws_acm_certificate" "api" {
  domain_name = var.api_hostname
  # The console host (console.semafore.app) shares the API's balancer and process.
  subject_alternative_names = var.console_hostname == "" ? [] : [var.console_hostname]
  validation_method         = "DNS"

  lifecycle {
    create_before_destroy = true
  }
}

locals {
  target_ports    = { api = 8080, gateway = 8081 }
  cert_validation = { for o in aws_acm_certificate.api.domain_validation_options : o.domain_name => o }
}

resource "aws_route53_record" "api_validation" {
  # Keyed by the configured names: the options themselves are known only after apply.
  for_each = toset(compact([var.api_hostname, var.console_hostname]))
  zone_id  = var.public_zone_id
  name     = local.cert_validation[each.key].resource_record_name
  type     = local.cert_validation[each.key].resource_record_type
  ttl      = 60
  records  = [local.cert_validation[each.key].resource_record_value]
  # Both names may share one validation record.
  allow_overwrite = true
}

resource "aws_acm_certificate_validation" "api" {
  certificate_arn         = aws_acm_certificate.api.arn
  validation_record_fqdns = [for r in aws_route53_record.api_validation : r.fqdn]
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
    api     = { path = "/readyz", matcher = "200", deregistration_delay = 30 }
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

locals {
  nebius_worker_port = 8443
  # These are the POST routes used by the prepared worker. Claim/redeem use allocation
  # proofs and subsequent requests use worker credentials. Operator routes are excluded.
  nebius_worker_paths = chunklist(concat(
    # pkg/appapi/worker_edge_routes_test.go fails when a worker route is missing here: an
    # unlisted route gets the listener's fixed 404 (weight progress was lost this way).
    [for action in ["claim", "redeem", "join", "artifacts", "artifacts/progress", "artifacts/verified"] :
      "/v1/worker-enrollment/*/${action}"
    ],
    [for action in [
      "renew", "leave", "replicas", "claim", "transition", "gpu_sample", "log_batch", "logs",
      "startup_phase", "recycle_phase", "recycle_failure", "image_identity", "startup_failure",
      "release_evidence", "retire", "stopped", "reaped", "secrets", "agent_log",
    ] : "/v1/agent/${action}"],
    # Appended last, so only the last rule chunk changes, in place (ADR-150 image pull report).
    [for action in ["image_pull"] : "/v1/worker-enrollment/*/${action}"],
  ), 3)
}

resource "aws_vpc_security_group_ingress_rule" "nebius_worker_https" {
  count             = var.nebius_worker_ingress ? 1 : 0
  security_group_id = aws_security_group.edge["public"].id
  # Workers receive an ephemeral public IP on launch. Only the worker listener is reachable.
  cidr_ipv4   = "0.0.0.0/0"
  ip_protocol = "tcp"
  from_port   = local.nebius_worker_port
  to_port     = local.nebius_worker_port
}

resource "aws_lb_listener" "nebius_worker" {
  count             = var.nebius_worker_ingress ? 1 : 0
  load_balancer_arn = aws_lb.api["public"].arn
  port              = local.nebius_worker_port
  protocol          = "HTTPS"
  ssl_policy        = aws_lb_listener.api["public"].ssl_policy
  certificate_arn   = aws_acm_certificate_validation.api.certificate_arn
  default_action {
    type = "fixed-response"
    fixed_response {
      content_type = "text/plain"
      status_code  = "404"
    }
  }
}

resource "aws_lb_listener_rule" "nebius_worker" {
  for_each     = var.nebius_worker_ingress ? { for i, paths in local.nebius_worker_paths : tostring(i) => paths } : {}
  listener_arn = aws_lb_listener.nebius_worker[0].arn
  priority     = tonumber(each.key) + 1
  condition {
    http_request_method { values = ["POST"] }
  }
  condition {
    path_pattern { values = each.value }
  }
  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.service["public-api"].arn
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

# The console's public name points at the same public balancer as the API.
resource "aws_route53_record" "console" {
  count   = var.console_hostname == "" ? 0 : 1
  zone_id = var.public_zone_id
  name    = var.console_hostname
  type    = "A"
  alias {
    name                   = aws_lb.api["public"].dns_name
    zone_id                = aws_lb.api["public"].zone_id
    evaluate_target_health = true
  }
}
