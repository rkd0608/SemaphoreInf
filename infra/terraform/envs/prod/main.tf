# The permanent prod environment. State lives in the shared state bucket
# (infra/terraform/state); apply through infra/deploy/semafore_deploy.py.
terraform {
  required_version = ">= 1.10"
  backend "s3" {
    bucket       = "semafore-tfstate-014498623375"
    key          = "envs/prod/terraform.tfstate"
    region       = "eu-north-1"
    encrypt      = true
    use_lockfile = true
  }
}

variable "relay_ami" {
  type        = string
  description = "Amazon Linux 2023 AMI for the service and relay hosts in eu-north-1."
}

module "platform" {
  source = "../../staging"

  environment            = "prod"
  persistent             = true
  alarm_email            = "rakshit@semafore.app"
  run_id                 = "prod"
  account_id             = "014498623375"
  region                 = "eu-north-1"
  availability_zones     = ["eu-north-1a", "eu-north-1b"]
  public_zone_id         = "Z06024132R0KMFOQNJFVG"
  api_hostname           = "api.semafore.app"
  console_hostname       = "console.semafore.app"
  turn_hostname          = "turn.semafore.app"
  operator_cidr          = "0.0.0.0/0"
  relay_ami              = var.relay_ami
  relay_instance_type    = "t3.small"
  service_instance_type  = "m5.xlarge"
  builder_instance_type  = "t3.small"
  build_worker_ami       = false
  gateway_count          = 2
  nebius_worker_ingress  = true
  central_service_logs   = true
  api_availability_check = true
  worker_internet        = true
  database_snapshot      = "prod-db-final"

  postgres_version         = "17.12"
  postgres_instance_class  = "db.m6i.large"
  postgres_diagnostics     = true
  postgres_max_connections = 200
  database_multi_az        = true
  database_backup_days     = 14

  worker_ice_port     = 50000
  worker_ingress_port = 18443
  turn_ports          = { first = 45000, last = 45007 }
}

output "platform" {
  value = {
    artifact_bucket        = module.platform.artifact_bucket
    services               = module.platform.services
    target_groups          = module.platform.target_groups
    control_settings       = module.platform.control_settings
    relay_settings         = module.platform.relay_settings
    relays                 = module.platform.relays
    turn_instance_id       = module.platform.turn_instance_id
    service_log_groups     = module.platform.service_log_groups
    worker_link_settings   = module.platform.worker_link_settings
    platform_registry      = module.platform.platform_registry
    fixture_repository     = module.platform.fixture_repository
    org_secret_kms_key_arn = module.platform.org_secret_kms_key_arn
  }
}
