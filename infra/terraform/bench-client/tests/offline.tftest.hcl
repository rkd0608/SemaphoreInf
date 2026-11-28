mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::012345678901:role/bench-client-test" }
  }
}

variables {
  region                        = "eu-north-1"
  account_id                    = "012345678901"
  run_id                        = "s5-test"
  vpc_id                        = "vpc-0123456789abcdef0"
  subnet_id                     = "subnet-0123456789abcdef0"
  endpoints_security_group_id   = "sg-0000000000000000e"
  public_edge_security_group_id = "sg-0000000000000000p"
  artifact_bucket               = "s5-test-artifacts-x"
  nat_cidr                      = "203.0.113.25/32"
  ami                           = "ami-0123456789abcdef0"
}

run "client_is_in_region_private_and_non_burstable" {
  command = apply

  assert {
    condition = alltrue([
      aws_instance.client.instance_type == "m6i.large",
      aws_instance.client.associate_public_ip_address == false,
      aws_instance.client.subnet_id == var.subnet_id,
      aws_instance.client.metadata_options[0].http_tokens == "required",
    ])
    error_message = "The load client is a private, IMDSv2-only, non-burstable host in the services subnet."
  }

  assert {
    condition = alltrue([
      aws_vpc_security_group_ingress_rule.public_edge.cidr_ipv4 == "203.0.113.25/32",
      aws_vpc_security_group_ingress_rule.public_edge.from_port == 443,
      aws_vpc_security_group_ingress_rule.public_edge.security_group_id == var.public_edge_security_group_id,
      aws_vpc_security_group_egress_rule.raw_container.from_port == 8765,
    ])
    error_message = "The public edge admits only the NAT /32, and the client may reach the raw container."
  }

  assert {
    condition     = strcontains(aws_iam_role_policy.client.policy, "s5-test-artifacts-x/bench/*") && strcontains(aws_iam_role_policy.client.policy, "ssm:GetParameter")
    error_message = "The client reads and writes only the bench/ prefix and may not read run parameters."
  }
}

run "burstable_client_is_refused" {
  command = plan

  variables {
    instance_type = "t3.large"
  }

  expect_failures = [var.instance_type]
}
