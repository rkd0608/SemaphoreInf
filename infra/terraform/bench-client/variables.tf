variable "region" {
  type = string
}

variable "account_id" {
  type = string
}

variable "run_id" {
  type = string
}

variable "vpc_id" {
  type = string
}

variable "subnet_id" {
  type        = string
  description = "A staging services subnet: private, leaving through the stack's NAT."
}

variable "endpoints_security_group_id" {
  type = string
}

variable "public_edge_security_group_id" {
  type = string
}

variable "artifact_bucket" {
  type = string
}

variable "nat_cidr" {
  type        = string
  description = "The stack's NAT address as a /32: the client's source on the public edge."
  validation {
    condition     = can(regex("^[0-9.]+/32$", var.nat_cidr))
    error_message = "nat_cidr must be a single /32."
  }
}

variable "ami" {
  type = string
}

variable "instance_type" {
  type        = string
  default     = "m6i.large"
  description = "Plan-23 fairness rule 4: nothing burstable in the load path."
  validation {
    condition     = !can(regex("^t[0-9]", var.instance_type))
    error_message = "The load client must not be a burstable (t-family) instance."
  }
}

variable "raw_port" {
  type    = number
  default = 8765
}
