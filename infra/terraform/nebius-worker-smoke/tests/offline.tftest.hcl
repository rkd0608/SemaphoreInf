mock_provider "nebius" {}

variables {
  project_id       = "project-staging"
  worker_subnet_id = "vpcsubnet-staging"
  boot_image_id    = "computeimage-pinned"
  run_id           = "sema-w0-offline"
}

run "one_private_cpu_worker" {
  command = plan

  assert {
    condition     = nebius_compute_v1_instance.worker.resources.platform == "cpu-d3" && nebius_compute_v1_instance.worker.resources.preset == "2vcpu-8gb"
    error_message = "The CPU smoke must use exactly the verified CPU preset."
  }

  assert {
    condition     = length(nebius_compute_v1_instance.worker.network_interfaces) == 1 && nebius_compute_v1_instance.worker.network_interfaces[0].subnet_id == var.worker_subnet_id && nebius_compute_v1_instance.worker.network_interfaces[0].public_ip_address == null
    error_message = "The worker must have only the expected private interface."
  }

  assert {
    condition     = nebius_compute_v1_instance.worker.labels["semaphore-run"] == var.run_id && nebius_compute_v1_disk.boot.labels["semaphore-run"] == var.run_id && nebius_compute_v1_disk.boot.source_image_id == var.boot_image_id
    error_message = "The worker and disk must be run-owned and the boot image must be pinned."
  }
}
