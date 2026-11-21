mock_provider "aws" {
  mock_data "aws_route53_zone" {
    defaults = {
      arn  = "arn:aws:route53:::hostedzone/Z0123456789ABCDEFGHIJ"
      name = "staging.example.com"
    }
  }
  mock_resource "aws_eip" {
    defaults = {
      public_ip = "203.0.113.25"
    }
  }
  mock_resource "aws_instance" {
    defaults = {
      private_ip = "10.42.0.25"
    }
  }
}

variables {
  run_id         = "w0-test"
  hostname       = "turn.staging.example.com"
  public_zone_id = "Z0123456789ABCDEFGHIJ"
  network = {
    vpc_id                    = "vpc-0123456789abcdef0"
    public_subnet_id          = "subnet-0123456789abcdef0"
    gateway_security_group_id = "sg-0123456789abcdef0"
    worker_security_group_id  = "sg-0123456789abcdef1"
  }
  relay_ami       = "ami-0123456789abcdef0"
  instance_type   = "t3.small"
  client_cidr     = "198.51.100.1/32"
  turn_ports      = { first = 45000, last = 45007 }
  worker_ice_port = 50000
  binary_arn      = "arn:aws:s3:::w0-test-artifacts/bootstrap/sema-app"
  token_arn       = "arn:aws:ssm:us-east-1:012345678901:parameter/semaphore/w0-test/turn-control-token"
}

run "relay_edge_and_private_worker_path" {
  command = apply

  assert {
    condition     = aws_instance.relay.monitoring
    error_message = "The relay reports CloudWatch metrics every minute (Plan 20)."
  }
  assert {
    condition     = aws_route53_record.relay.zone_id == var.public_zone_id && aws_route53_record.relay.records == toset(["203.0.113.25"]) && aws_eip_association.relay.instance_id == aws_instance.relay.id
    error_message = "Public TURN must resolve to the relay's attached Elastic IP."
  }
  assert {
    condition     = output.relay_settings.hostname == var.hostname && output.relay_settings.zone_id == var.public_zone_id && !can(output.relay_settings.certificate_arn)
    error_message = "The relay gets its certificate from Let's Encrypt in the supplied zone; no exportable ACM certificate."
  }
  assert {
    condition = alltrue([
      for proto in ["tcp", "udp"] :
      aws_vpc_security_group_ingress_rule.clients[proto].cidr_ipv4 == var.client_cidr &&
      aws_vpc_security_group_ingress_rule.clients[proto].ip_protocol == proto &&
      aws_vpc_security_group_ingress_rule.clients[proto].from_port == var.turn_ports.first &&
      aws_vpc_security_group_ingress_rule.clients[proto].to_port == var.turn_ports.last
    ])
    error_message = "Only the selected clients and session listener ports are exposed."
  }
  assert {
    condition     = aws_vpc_security_group_ingress_rule.gateway_control.referenced_security_group_id == var.network.gateway_security_group_id && aws_vpc_security_group_egress_rule.gateway_control.security_group_id == var.network.gateway_security_group_id && output.relay_settings.control_url == "http://10.42.0.25:8099"
    error_message = "The gateway controls TURN over its private address."
  }
  assert {
    condition     = aws_vpc_security_group_ingress_rule.worker_ice.referenced_security_group_id == aws_security_group.relay.id && aws_vpc_security_group_ingress_rule.worker_ice.security_group_id == var.network.worker_security_group_id && aws_vpc_security_group_ingress_rule.worker_ice.from_port == var.worker_ice_port && aws_vpc_security_group_ingress_rule.worker_ice.ip_protocol == "udp"
    error_message = "The worker accepts only relay-originated UDP at its configured ICE port."
  }
  assert {
    condition     = aws_instance.relay.metadata_options[0].http_tokens == "required" && aws_instance.relay.root_block_device[0].encrypted && aws_instance.relay.root_block_device[0].delete_on_termination
    error_message = "The relay must require IMDSv2 and delete its encrypted boot disk at termination."
  }
  assert {
    condition = (
      jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[0].Action == "route53:ChangeResourceRecordSets" &&
      jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[0].Resource == "arn:aws:route53:::hostedzone/Z0123456789ABCDEFGHIJ" &&
      jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"] == ["_acme-challenge.turn.staging.example.com"] &&
      jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsRecordTypes"] == ["TXT"] &&
      jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[5].Action == "route53:GetChange"
    )
    error_message = "The relay may change only its own ACME challenge TXT record."
  }
  assert {
    condition     = jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[1].Resource == var.binary_arn && jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[2].Resource == var.token_arn && jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[3].NotResource == var.token_arn && jsondecode(aws_iam_role_policy.bootstrap.policy).Statement[3].Effect == "Deny"
    error_message = "Bootstrap reads the pinned binary and its own token; managed SSM access must not expose other parameters."
  }
}

run "refuse_public_listener_overlap_with_control" {
  command = plan
  variables {
    turn_ports = { first = 8098, last = 8100 }
  }
  expect_failures = [var.turn_ports]
}
