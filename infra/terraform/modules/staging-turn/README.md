# Staging TURN infrastructure

This module gives the W0 staging stack an EC2 relay host, an Elastic IP, the
public TURN A record, and a DNS-validated exportable ACM certificate. Its
inputs include the public subnet, gateway and worker security groups, and
the exact client CIDR and port settings frozen for the window.

- Clients reach UDP and TCP/TLS on the session listener range.
- The gateway reaches relay control over the VPC on TCP 8099.
- The relay sends media to the worker's configured ICE UDP port. The worker
  ingress rule names the relay security group.
- The host requires IMDSv2 and uses an encrypted boot disk. SSM provides
  administration. Its instance role can export the relay's exact certificate.
  The certificate key and control token stay outside Terraform.

The parent stack passes `relay_settings` to the runtime installer. The relay
uses the hostname in ICE URLs and binds both client listeners and media sockets
to the instance's private IPv4 address. The Elastic IP reaches that address
through the VPC internet gateway. The gateway uses the private `control_url`;
the controller and enrollment API both use `worker_ice_port`.
[EC2 addressing](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/using-instance-addressing.html)
· [Exportable ACM certificates](https://docs.aws.amazon.com/acm/latest/userguide/acm-public-certificates.html)

## Verification

On 2026-11-16, format, validation, and both offline Terraform tests passed
with the pinned HashiCorp AWS provider 6.17.0. The mock verified DNS and
certificate wiring, client isolation, private gateway control, exact worker
UDP ingress, and rejection of a public range overlapping control port 8099.
The [staging Terraform root](../../staging/README.md) consumes this module.
It connects the relay to the private SSM endpoints and defines the exact
bootstrap object and token. Relay startup and browser verification on AWS
remain part of W0.
