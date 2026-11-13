# Inputs for the controller and API (SEMA_WORKER_EC2_* and SEMA_EC2_*), none of them secret.
output "worker_profile" {
  value = {
    region           = var.region
    account          = data.aws_caller_identity.current.account_id
    ami              = var.worker_ami_id
    subnet           = aws_subnet.worker.id
    vpc              = aws_vpc.run.id
    instance_profile = aws_iam_instance_profile.worker.arn
    security_group   = aws_security_group.worker.id
    cluster          = var.run_id
    ingress_port     = var.worker_ingress_port
  }
}

output "control_url" {
  value = "https://${var.api_domain}"
}

output "control_instance_id" {
  value = aws_instance.control.id
}

output "artifact_bucket" {
  value = aws_s3_bucket.artifacts.bucket
}

output "artifact_endpoint" {
  value = "https://s3.${var.region}.amazonaws.com"
}

# The run orchestrator builds the worker AMI from the control subnet, group and role.
output "control_subnet_id" {
  value = aws_subnet.control[0].id
}

output "control_security_group_id" {
  value = aws_security_group.control.id
}

output "control_instance_profile" {
  value = aws_iam_instance_profile.control.arn
}
