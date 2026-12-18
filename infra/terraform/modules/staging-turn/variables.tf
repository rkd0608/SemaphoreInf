variable "run_id" {
  type        = string
  description = "Window tag and resource name prefix."

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,31}$", var.run_id))
    error_message = "Use a lowercase run identifier of 2 to 32 characters."
  }
}

variable "hostname" {
  type        = string
  description = "Public TURN hostname for DNS and TLS."
}

variable "public_zone_id" {
  type        = string
  description = "Existing public Route 53 hosted zone ID."
}

variable "network" {
  type = object({
    vpc_id                    = string
    public_subnet_id          = string
    gateway_security_group_id = string
    worker_security_group_id  = string
  })
  description = "Staging network. The public subnet must route to the internet gateway."
}

variable "relay_ami" {
  type        = string
  description = "Pinned Linux AMI ID with an enabled SSM agent."
}

variable "instance_type" {
  type        = string
  description = "EC2 type selected for the window's relay instance."
}

variable "binary_arn" {
  type        = string
  description = "Exact S3 object ARN of the pinned relay executable."
}

variable "token_arn" {
  type        = string
  description = "Exact SSM SecureString ARN for the run's TURN control token."
}

variable "client_cidr" {
  type        = string
  description = "IPv4 range of approved load clients for this window."

  validation {
    condition     = can(cidrnetmask(var.client_cidr))
    error_message = "Supply an IPv4 CIDR for TURN clients."
  }
}

variable "turn_ports" {
  type        = object({ first = number, last = number })
  description = "Range of per-session public UDP and TCP/TLS TURN listeners."

  validation {
    condition = (
      var.turn_ports.first >= 1024 && var.turn_ports.last <= 65535 &&
      var.turn_ports.first <= var.turn_ports.last &&
      floor(var.turn_ports.first) == var.turn_ports.first &&
      floor(var.turn_ports.last) == var.turn_ports.last &&
      (var.turn_ports.first > 8099 || var.turn_ports.last < 8099)
    )
    error_message = "Use an ordered integer TURN port range from 1024 to 65535 that excludes control port 8099."
  }
}

variable "worker_ice_port" {
  type        = number
  description = "UDP port published by the worker and pinned in its launch profile."

  validation {
    condition     = var.worker_ice_port >= 1 && var.worker_ice_port <= 65535 && floor(var.worker_ice_port) == var.worker_ice_port
    error_message = "Use an integer worker ICE port from 1 to 65535."
  }
}

variable "name_suffix" {
  type        = string
  default     = ""
  description = "Distinguishes a second relay's resource names (for example \"-b\"); the run tag stays run_id."
  validation {
    condition     = can(regex("^(-[a-z])?$", var.name_suffix))
    error_message = "Empty or a dash and one letter."
  }
}
