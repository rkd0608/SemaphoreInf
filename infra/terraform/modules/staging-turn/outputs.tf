output "instance_id" {
  value = aws_instance.relay.id
}

output "security_group_id" {
  value = aws_security_group.relay.id
}

output "relay_settings" {
  description = "Non-secret settings consumed by the relay and gateway boot steps."
  value = {
    certificate_arn = aws_acm_certificate_validation.relay.certificate_arn
    hostname        = var.hostname
    private_ip      = aws_instance.relay.private_ip
    port_range      = "${var.turn_ports.first}-${var.turn_ports.last}"
    control_url     = "http://${aws_instance.relay.private_ip}:8099"
    worker_ice_port = var.worker_ice_port
  }
}
