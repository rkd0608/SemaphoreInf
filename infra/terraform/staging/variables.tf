variable "account_id" {
  type        = string
  description = "Expected AWS account for the staging run."
  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "Provide the staging AWS account's twelve-digit ID."
  }
}

variable "region" {
  type        = string
  description = "Region for this window."
}

variable "availability_zones" {
  type        = tuple([string, string])
  description = "Exactly two availability zones in the staging region."
  validation {
    condition     = length(distinct(var.availability_zones)) == 2
    error_message = "Provide two distinct availability zones."
  }
}

variable "run_id" {
  type = string
}

variable "nebius_worker_ingress" {
  type        = bool
  default     = false
  description = "Enable the dedicated authenticated worker API listener for Nebius GPU staging."
}

variable "public_zone_id" {
  type = string
}

variable "turn_hostname" {
  type = string
}

variable "api_hostname" {
  type = string
}

variable "console_hostname" {
  description = "Optional separate browser host for the console (console.semafore.app). Empty serves both from api_hostname."
  type        = string
  default     = ""
  validation {
    condition     = var.console_hostname == "" || (can(regex("^[a-z0-9.-]+$", var.console_hostname)) && var.console_hostname != var.api_hostname)
    error_message = "console_hostname must be a lowercase hostname other than api_hostname."
  }
}

variable "postgres_version" {
  type        = string
  description = "Exact RDS PostgreSQL 17 release selected for the frozen window."
}

variable "postgres_instance_class" {
  type = string
}

variable "postgres_diagnostics" {
  description = "Plan 25 D6 explicit connection and diagnostic settings; required by M0."
  type        = bool
  default     = false
}

variable "postgres_max_connections" {
  type    = number
  default = 200
  validation {
    condition     = var.postgres_max_connections >= 50 && var.postgres_max_connections <= 1000 && floor(var.postgres_max_connections) == var.postgres_max_connections
    error_message = "Freeze an integer database connection limit from 50 to 1000."
  }
}

variable "service_instance_type" {
  type = string
}

variable "builder_instance_type" {
  type    = string
  default = "t3.small"
}

variable "build_worker_ami" {
  description = "Provision the temporary builder needed by an AWS worker placement."
  type        = bool
  default     = true
}

variable "gateway_count" {
  type    = number
  default = 2
  validation {
    condition     = contains([1, 2], var.gateway_count)
    error_message = "Staging supports one or two gateways."
  }
}

variable "controller_count" {
  type        = number
  default     = 1
  description = "Controllers, one per zone (hardening E13). The second, controller-b, runs in zone 1; controllers coordinate through Postgres, so two never double-allocate."
  validation {
    condition     = contains([1, 2], var.controller_count)
    error_message = "One or two controllers."
  }
}

variable "api_count" {
  type        = number
  default     = 1
  description = "API hosts behind the API load balancers, one per zone (hardening E14). The second, api-b, runs in zone 1. Hosted builds keep local source files: enable SEMA_BUILD_CONFIG on api only."
  validation {
    condition     = contains([1, 2], var.api_count)
    error_message = "One or two API hosts."
  }
}

variable "turn_count" {
  type        = number
  default     = 1
  description = "TURN relays, one per zone (hardening E15). Gateways assign every session on each and hand out every relay's ICE servers."
  validation {
    condition     = contains([1, 2], var.turn_count)
    error_message = "One or two TURN relays."
  }
}

variable "operator_cidr" {
  type        = string
  description = "Approved staging browser and operator CIDR for W0."
}

variable "relay_ami" {
  type        = string
  description = "Pinned Amazon Linux 2023 x86_64 AMI with SSM, AWS CLI, Python and OpenSSL."
}

variable "relay_instance_type" {
  type = string
}

variable "turn_ports" {
  type = object({ first = number, last = number })
}

variable "worker_ice_port" {
  type = number
}

variable "worker_ingress_port" {
  type = number
}

variable "environment" {
  type        = string
  default     = "staging"
  description = "Environment tag value: staging for throwaway runs, stage or prod for the permanent environments."
  validation {
    condition     = contains(["staging", "stage", "prod"], var.environment)
    error_message = "environment must be staging, stage or prod."
  }
}

variable "persistent" {
  type        = bool
  default     = false
  description = "A permanent environment: RDS deletion protection and a final snapshot, and no forced bucket deletion."
}

variable "database_multi_az" {
  type    = bool
  default = true
}

variable "database_backup_days" {
  type    = number
  default = 1
  validation {
    condition     = var.database_backup_days >= 1 && var.database_backup_days <= 35
    error_message = "RDS keeps automated backups for 1 to 35 days."
  }
}

variable "worker_internet" {
  type        = bool
  default     = false
  description = "Give AWS workers outbound HTTPS through the NAT, so they boot from a stock image and download the agent."
}

variable "database_snapshot" {
  type        = string
  default     = null
  description = "Create the database from this RDS snapshot (for example prod-db-final) instead of empty."
}
