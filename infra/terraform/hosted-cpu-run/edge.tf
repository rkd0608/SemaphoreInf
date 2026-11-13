# One public certificate for api_domain. Users and the CLI reach it through the public load
# balancer; inside the VPC a private zone resolves the same name to the internal load balancer,
# so workers verify the same publicly trusted certificate without any internet route.
resource "aws_acm_certificate" "api" {
  domain_name       = var.api_domain
  validation_method = "DNS"
  lifecycle {
    create_before_destroy = true
  }
}

# Keyed by the configured name, which is known at plan time; the validation record values
# are only known once the certificate exists.
locals {
  api_validation = one([
    for o in aws_acm_certificate.api.domain_validation_options : o if o.domain_name == var.api_domain
  ])
}

resource "aws_route53_record" "api_validation" {
  for_each = toset([var.api_domain])
  zone_id  = var.public_zone_id
  name     = local.api_validation.resource_record_name
  type     = local.api_validation.resource_record_type
  records  = [local.api_validation.resource_record_value]
  ttl      = 60
}

resource "aws_acm_certificate_validation" "api" {
  certificate_arn         = aws_acm_certificate.api.arn
  validation_record_fqdns = [for r in aws_route53_record.api_validation : r.fqdn]
}

resource "aws_lb_target_group" "control" {
  name_prefix = "semctl"
  vpc_id      = aws_vpc.run.id
  target_type = "instance"
  protocol    = "HTTPS"
  port        = var.control_https_port
  health_check {
    protocol = "HTTPS"
    path     = "/"
    # Any answer below 500 proves the local proxy and the API are serving.
    matcher = "200-499"
  }
}

resource "aws_lb_target_group_attachment" "control" {
  target_group_arn = aws_lb_target_group.control.arn
  target_id        = aws_instance.control.id
  port             = var.control_https_port
}

resource "aws_lb" "public" {
  name_prefix        = "sempub"
  load_balancer_type = "application"
  internal           = false
  subnets            = aws_subnet.public[*].id
  security_groups    = [aws_security_group.alb_public.id]
  idle_timeout       = 3600
}

resource "aws_lb" "internal" {
  name_prefix        = "semint"
  load_balancer_type = "application"
  internal           = true
  subnets            = aws_subnet.control[*].id
  security_groups    = [aws_security_group.alb_internal.id]
  idle_timeout       = 3600
}

resource "aws_lb_listener" "api" {
  for_each = {
    public   = aws_lb.public.arn
    internal = aws_lb.internal.arn
  }
  load_balancer_arn = each.value
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = aws_acm_certificate_validation.api.certificate_arn
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.control.arn
  }
}

resource "aws_route53_record" "api_public" {
  zone_id = var.public_zone_id
  name    = var.api_domain
  type    = "A"
  alias {
    name                   = aws_lb.public.dns_name
    zone_id                = aws_lb.public.zone_id
    evaluate_target_health = true
  }
}

resource "aws_route53_zone" "private" {
  name = var.api_domain
  vpc {
    vpc_id = aws_vpc.run.id
  }
}

resource "aws_route53_record" "api_private" {
  zone_id = aws_route53_zone.private.zone_id
  name    = var.api_domain
  type    = "A"
  alias {
    name                   = aws_lb.internal.dns_name
    zone_id                = aws_lb.internal.zone_id
    evaluate_target_health = true
  }
}
