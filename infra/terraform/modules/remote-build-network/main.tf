terraform {
  required_version = ">= 1.7"
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 6.17.0" }
  }
}

variable "vpc_id" { type = string }
variable "supervisor_security_group_id" { type = string }
variable "namespace" { type = string }
variable "transfer_ipv4" {
  type = string
  validation {
    condition     = can(cidrnetmask("${var.transfer_ipv4}/32")) && can(regex("^(10\\.|172\\.(1[6-9]|2[0-9]|3[01])\\.|192\\.168\\.)", var.transfer_ipv4))
    error_message = "The transfer listener must have one private RFC1918 IPv4 address."
  }
}
variable "dependency_ipv4_cidrs" {
  type = set(string)
  # Deliberately bounded public destinations; no general internet/private egress.
  # Freeze resolves and approves the exact public registry/CDN dependency set.
  validation {
    condition = length(var.dependency_ipv4_cidrs) > 0 && length(var.dependency_ipv4_cidrs) <= 50 && alltrue([
      for c in var.dependency_ipv4_cidrs : can(cidrnetmask(c)) && try(tonumber(split("/", c)[1]) >= 24, false) &&
      !can(regex("^(0\\.|10\\.|100\\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\\.|127\\.|169\\.254\\.|172\\.(1[6-9]|2[0-9]|3[01])\\.|192\\.(0\\.|168\\.)|198\\.(1[89]\\.|5[12]\\.100\\.)|203\\.0\\.113\\.|22[4-9]\\.|2[3-5][0-9]\\.)", c))
    ])
    error_message = "Supply 1-50 reviewed public IPv4 CIDRs, each /24 or narrower; private/reserved/default routes are forbidden."
  }
}

resource "aws_security_group" "build" {
  name_prefix = "sema-build-${var.namespace}-"
  description = "Disposable build guests; independent private egress boundary"
  vpc_id      = var.vpc_id
  tags        = { "semaphore:build-namespace" = var.namespace }
}
resource "aws_vpc_security_group_ingress_rule" "supervisor" {
  security_group_id            = aws_security_group.build.id
  referenced_security_group_id = var.supervisor_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = 22
  to_port                      = 22
}
resource "aws_vpc_security_group_egress_rule" "transfer" {
  security_group_id = aws_security_group.build.id
  cidr_ipv4         = "${var.transfer_ipv4}/32"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}
resource "aws_vpc_security_group_egress_rule" "dependencies" {
  for_each          = var.dependency_ipv4_cidrs
  security_group_id = aws_security_group.build.id
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}
output "security_group_id" { value = aws_security_group.build.id }
