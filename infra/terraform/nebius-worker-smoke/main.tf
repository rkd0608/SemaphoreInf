terraform {
  required_version = ">= 1.10"
  required_providers {
    nebius = {
      source  = "nebius/nebius"
      version = "0.6.69"
    }
  }
}

variable "nebius_access_token" {
  type      = string
  sensitive = true
  ephemeral = true
  default   = null
}

provider "nebius" {
  token     = var.nebius_access_token
  parent_id = var.project_id
}

variable "project_id" {
  type = string
  validation {
    condition     = can(regex("^project-[a-z0-9]+$", var.project_id))
    error_message = "Specify the verified staging project."
  }
}

variable "worker_subnet_id" {
  type = string
  validation {
    condition     = can(regex("^vpcsubnet-[a-z0-9]+$", var.worker_subnet_id))
    error_message = "Specify the verified project worker subnet."
  }
}

variable "boot_image_id" {
  type = string
  validation {
    condition     = can(regex("^computeimage-[a-z0-9-]+$", var.boot_image_id))
    error_message = "Use one exact Compute boot image ID."
  }
}

variable "run_id" {
  type = string
  validation {
    condition     = can(regex("^sema-w0-[a-z0-9-]{6,32}$", var.run_id))
    error_message = "Use a unique sema-w0 run identifier."
  }
}

locals {
  labels = {
    "semaphore-run" = var.run_id
    environment     = "staging"
  }
}

resource "nebius_compute_v1_disk" "boot" {
  parent_id       = var.project_id
  name            = "${var.run_id}-boot"
  type            = "NETWORK_SSD"
  size_gibibytes  = 20
  source_image_id = var.boot_image_id
  labels          = local.labels
}

resource "nebius_compute_v1_instance" "worker" {
  parent_id       = var.project_id
  name            = var.run_id
  labels          = local.labels
  recovery_policy = "FAIL"

  resources = {
    platform = "cpu-d3"
    preset   = "2vcpu-8gb"
  }
  boot_disk = {
    attach_mode   = "READ_WRITE"
    existing_disk = { id = nebius_compute_v1_disk.boot.id }
  }
  network_interfaces = [{
    name       = "eth0"
    subnet_id  = var.worker_subnet_id
    ip_address = {}
  }]
}

output "instance_id" {
  value = nebius_compute_v1_instance.worker.id
}

output "boot_disk_id" {
  value = nebius_compute_v1_disk.boot.id
}
