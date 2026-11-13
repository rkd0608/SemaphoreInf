variable "region" {
  type        = string
  description = "AWS region for every run resource."
}

variable "run_id" {
  type        = string
  description = "Run identifier. It tags every resource and is the controller cluster name, so teardown by tag finds workers too."
  validation {
    condition     = can(regex("^[a-z0-9-]{3,32}$", var.run_id))
    error_message = "run_id must be 3-32 lowercase letters, digits or hyphens."
  }
}

variable "api_domain" {
  type        = string
  description = "Fully qualified API name, for example api.run.example.com, in the public hosted zone."
}

variable "public_zone_id" {
  type        = string
  description = "Route 53 public hosted zone that holds api_domain and its certificate validation records."
}

variable "operator_cidr" {
  type        = string
  description = "The only CIDR allowed to reach the public load balancer (sign-in, CLI and test client)."
}

variable "worker_ami_id" {
  type        = string
  default     = ""
  description = "Prepared-worker AMI built from infra/worker-ami. Empty until the image is built; the controller pins it."
}

variable "control_user_data" {
  type        = string
  default     = ""
  description = "Credential-free control-plane boot script supplied by the run orchestrator."
}

variable "control_instance_type" {
  type    = string
  default = "t3.medium"
}

variable "control_https_port" {
  type        = number
  default     = 8443
  description = "Local TLS proxy port on the control instance that both load balancers target."
}

variable "worker_ingress_port" {
  type    = number
  default = 18443
}
