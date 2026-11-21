output "instance_id" {
  value = aws_instance.relay.id
}

output "security_group_id" {
  value = aws_security_group.relay.id
}

output "relay_settings" {
  description = "Non-secret settings consumed by the relay and gateway boot steps."
  value = {
    hostname        = var.hostname
    zone_id         = var.public_zone_id
    private_ip      = aws_instance.relay.private_ip
    port_range      = "${var.turn_ports.first}-${var.turn_ports.last}"
    control_url     = "http://${aws_instance.relay.private_ip}:8099"
    worker_ice_port = var.worker_ice_port
  }
}
