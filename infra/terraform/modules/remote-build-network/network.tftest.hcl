mock_provider "aws" {}

variables {
  vpc_id                       = "vpc-fixture"
  supervisor_security_group_id = "sg-supervisor"
  namespace                    = "offline"
  transfer_ipv4                = "10.1.2.3"
  dependency_ipv4_cidrs        = ["1.1.1.1/32"]
}
run "bounded_network" {
  command = plan
  assert {
    condition     = aws_vpc_security_group_ingress_rule.supervisor.from_port == 22 && aws_vpc_security_group_egress_rule.transfer.cidr_ipv4 == "10.1.2.3/32"
    error_message = "Only the trusted private supervisor and scoped transfer listener are allowed."
  }
}
run "refuse_private_dependency" {
  command = plan
  variables { dependency_ipv4_cidrs = ["10.0.0.0/24"] }
  expect_failures = [var.dependency_ipv4_cidrs]
}
run "refuse_internet_default" {
  command = plan
  variables { dependency_ipv4_cidrs = ["0.0.0.0/0"] }
  expect_failures = [var.dependency_ipv4_cidrs]
}
