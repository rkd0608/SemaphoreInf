# Security groups. Rules are separate resources so the groups can reference each other.

resource "aws_security_group" "alb_public" {
  name_prefix = "${var.run_id}-alb-public-"
  description = "Public API load balancer: the operator CIDR only"
  vpc_id      = aws_vpc.run.id
}

resource "aws_security_group" "alb_internal" {
  name_prefix = "${var.run_id}-alb-internal-"
  description = "Internal API load balancer: prepared workers only"
  vpc_id      = aws_vpc.run.id
}

resource "aws_security_group" "control" {
  name_prefix = "${var.run_id}-control-"
  description = "Control plane: API and gateway behind the load balancers"
  vpc_id      = aws_vpc.run.id
}

# The exact group the identity verifier pins (SEMA_WORKER_EC2_SECURITY_GROUP).
resource "aws_security_group" "worker" {
  name_prefix = "${var.run_id}-worker-"
  description = "Prepared workers: gateway ingress in, control API, S3 and SSM endpoints out"
  vpc_id      = aws_vpc.run.id
}

resource "aws_security_group" "endpoints" {
  name_prefix = "${var.run_id}-endpoints-"
  description = "SSM interface endpoints"
  vpc_id      = aws_vpc.run.id
}

resource "aws_vpc_security_group_ingress_rule" "alb_public_https" {
  security_group_id = aws_security_group.alb_public.id
  cidr_ipv4         = var.operator_cidr
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "alb_public_to_control" {
  security_group_id            = aws_security_group.alb_public.id
  referenced_security_group_id = aws_security_group.control.id
  ip_protocol                  = "tcp"
  from_port                    = var.control_https_port
  to_port                      = var.control_https_port
}

resource "aws_vpc_security_group_ingress_rule" "alb_internal_from_worker" {
  security_group_id            = aws_security_group.alb_internal.id
  referenced_security_group_id = aws_security_group.worker.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "alb_internal_to_control" {
  security_group_id            = aws_security_group.alb_internal.id
  referenced_security_group_id = aws_security_group.control.id
  ip_protocol                  = "tcp"
  from_port                    = var.control_https_port
  to_port                      = var.control_https_port
}

resource "aws_vpc_security_group_ingress_rule" "control_from_albs" {
  for_each = {
    public   = aws_security_group.alb_public.id
    internal = aws_security_group.alb_internal.id
  }
  security_group_id            = aws_security_group.control.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = var.control_https_port
  to_port                      = var.control_https_port
}

# The control plane reaches the OIDC provider, STS and EC2 through NAT, and worker ingress.
resource "aws_vpc_security_group_egress_rule" "control_https" {
  security_group_id = aws_security_group.control.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "control_to_worker_ingress" {
  security_group_id            = aws_security_group.control.id
  referenced_security_group_id = aws_security_group.worker.id
  ip_protocol                  = "tcp"
  from_port                    = var.worker_ingress_port
  to_port                      = var.worker_ingress_port
}

resource "aws_vpc_security_group_ingress_rule" "worker_from_gateway" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.control.id
  ip_protocol                  = "tcp"
  from_port                    = var.worker_ingress_port
  to_port                      = var.worker_ingress_port
}

resource "aws_vpc_security_group_egress_rule" "worker_to_api" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.alb_internal.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_to_endpoints" {
  security_group_id            = aws_security_group.worker.id
  referenced_security_group_id = aws_security_group.endpoints.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_to_s3" {
  security_group_id = aws_security_group.worker.id
  prefix_list_id    = aws_vpc_endpoint.s3.prefix_list_id
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

# Private DNS for the SSM endpoints is VPC-wide, so the control instance uses them too.
resource "aws_vpc_security_group_ingress_rule" "endpoints_https" {
  for_each = {
    worker  = aws_security_group.worker.id
    control = aws_security_group.control.id
  }
  security_group_id            = aws_security_group.endpoints.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}
