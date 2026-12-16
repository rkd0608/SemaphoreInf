# Offline checks of the run's security properties. The AWS provider is mocked: no credentials,
# no network calls, and nothing is created.

mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = {
      names = ["us-east-1a", "us-east-1b", "us-east-1c"]
    }
  }
  mock_data "aws_caller_identity" {
    defaults = {
      account_id = "012345678901"
    }
  }
  mock_data "aws_ssm_parameter" {
    defaults = {
      value = "ami-0123456789abcdef0"
    }
  }
  mock_data "aws_iam_policy_document" {
    defaults = {
      json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
    }
  }
  mock_resource "aws_vpc_endpoint" {
    defaults = {
      prefix_list_id = "pl-0123456789abcdef0"
    }
  }
  mock_resource "aws_iam_role" {
    defaults = {
      arn = "arn:aws:iam::012345678901:role/run-worker"
    }
  }
  mock_resource "aws_s3_bucket" {
    defaults = {
      arn = "arn:aws:s3:::run-artifacts"
    }
  }
  mock_resource "aws_lb" {
    defaults = {
      arn      = "arn:aws:elasticloadbalancing:us-east-1:012345678901:loadbalancer/app/run/0123456789abcdef"
      dns_name = "run-0123456789.us-east-1.elb.amazonaws.com"
      zone_id  = "Z35SXDOTRQ7X7K"
    }
  }
  mock_resource "aws_lb_target_group" {
    defaults = {
      arn = "arn:aws:elasticloadbalancing:us-east-1:012345678901:targetgroup/run/0123456789abcdef"
    }
  }
  mock_resource "aws_acm_certificate_validation" {
    defaults = {
      certificate_arn = "arn:aws:acm:us-east-1:012345678901:certificate/run"
    }
  }
  mock_resource "aws_iam_instance_profile" {
    defaults = {
      arn = "arn:aws:iam::012345678901:instance-profile/run-worker"
    }
  }
  mock_resource "aws_acm_certificate" {
    defaults = {
      arn = "arn:aws:acm:us-east-1:012345678901:certificate/run"
      domain_validation_options = [{
        domain_name           = "api.run.example.com"
        resource_record_name  = "_x.api.run.example.com."
        resource_record_type  = "CNAME"
        resource_record_value = "_y.acm-validations.aws."
      }]
    }
  }
}

variables {
  region         = "us-east-1"
  run_id         = "cpu-run-1"
  api_domain     = "api.run.example.com"
  public_zone_id = "Z0123456789ABCDEFGHIJ"
  operator_cidr  = "203.0.113.7/32"
}

run "worker_network_has_no_internet_path" {
  command = apply

  assert {
    condition     = length(aws_route_table.worker.route) == 0
    error_message = "The worker route table must have no route to the internet."
  }
  assert {
    condition     = aws_subnet.worker.map_public_ip_on_launch == false
    error_message = "Worker subnet must not assign public addresses."
  }
  assert {
    condition     = one([for r in aws_route_table.control.route : r.nat_gateway_id != "" && r.cidr_block == "0.0.0.0/0"])
    error_message = "Only the control plane egresses, and only through NAT."
  }
  assert {
    condition     = alltrue([for e in aws_vpc_endpoint.interface : e.private_dns_enabled && e.subnet_ids == toset([aws_subnet.worker.id])])
    error_message = "SSM endpoints must be private-DNS endpoints in the worker subnet."
  }
  assert {
    condition     = contains(aws_vpc_endpoint.s3.route_table_ids, aws_route_table.worker.id)
    error_message = "Workers reach S3 only through the gateway endpoint."
  }
}

run "edges_are_scoped" {
  command = apply

  assert {
    condition     = aws_vpc_security_group_ingress_rule.alb_public_https.cidr_ipv4 == "203.0.113.7/32"
    error_message = "The public load balancer must accept only the operator CIDR."
  }
  assert {
    condition     = aws_lb.internal.internal && !aws_lb.public.internal
    error_message = "Workers use the internal load balancer; users use the public one."
  }
  assert {
    condition     = alltrue([for l in aws_lb_listener.api : l.protocol == "HTTPS" && l.ssl_policy == "ELBSecurityPolicy-TLS13-1-2-2021-06"])
    error_message = "Both API listeners must be HTTPS with the TLS 1.3 policy."
  }
  assert {
    condition     = aws_route53_zone.private.name == "api.run.example.com" && aws_route53_record.api_private.name == "api.run.example.com"
    error_message = "Inside the VPC the API name must resolve to the internal load balancer."
  }
  assert {
    condition = alltrue([
      aws_vpc_security_group_egress_rule.worker_to_api.referenced_security_group_id == aws_security_group.alb_internal.id,
      aws_vpc_security_group_egress_rule.worker_to_endpoints.referenced_security_group_id == aws_security_group.endpoints.id,
      aws_vpc_security_group_egress_rule.worker_to_s3.prefix_list_id == aws_vpc_endpoint.s3.prefix_list_id,
    ])
    error_message = "Worker egress must target only the internal API, the SSM endpoints and S3."
  }
  assert {
    condition     = aws_vpc_security_group_ingress_rule.worker_from_gateway.referenced_security_group_id == aws_security_group.control.id && aws_vpc_security_group_ingress_rule.worker_from_gateway.from_port == 18443
    error_message = "Worker ingress must come only from the gateway on the ingress port."
  }
}

run "control_plane_and_storage_are_private" {
  command = apply

  assert {
    condition     = aws_instance.control.metadata_options[0].http_tokens == "required" && aws_instance.control.metadata_options[0].http_put_response_hop_limit == 1
    error_message = "The control instance must require IMDSv2 with hop limit 1."
  }
  assert {
    condition     = aws_instance.control.associate_public_ip_address == false && aws_instance.control.root_block_device[0].encrypted
    error_message = "The control instance must be private with an encrypted volume."
  }
  assert {
    condition = alltrue([
      aws_s3_bucket_public_access_block.artifacts.block_public_acls,
      aws_s3_bucket_public_access_block.artifacts.block_public_policy,
      aws_s3_bucket_public_access_block.artifacts.ignore_public_acls,
      aws_s3_bucket_public_access_block.artifacts.restrict_public_buckets,
    ])
    error_message = "The artifact bucket must block all public access."
  }
  assert {
    condition     = aws_s3_bucket_versioning.artifacts.versioning_configuration[0].status == "Enabled"
    error_message = "Artifact grants are version-pinned, so the bucket must be versioned."
  }
}

run "control_role_is_tag_scoped" {
  command = apply

  assert {
    condition = alltrue([
      for c in one([for s in data.aws_iam_policy_document.control.statement : s.condition if s.sid == "TerminateTaggedWorkers"]) :
      c.test == "StringEquals" && c.variable == "ec2:ResourceTag/semaphore:cluster" && tolist(c.values) == tolist(["cpu-run-1"])
    ]) && length(one([for s in data.aws_iam_policy_document.control.statement : s.condition if s.sid == "TerminateTaggedWorkers"])) == 1
    error_message = "The control role may terminate only this run's tagged workers."
  }
  assert {
    condition = alltrue([
      for c in one([for s in data.aws_iam_policy_document.control.statement : s.condition if s.sid == "DeleteTaggedChildren"]) :
      c.test == "StringEquals" && c.variable == "ec2:ResourceTag/semaphore:cluster" && tolist(c.values) == tolist(["cpu-run-1"])
    ]) && length(one([for s in data.aws_iam_policy_document.control.statement : s.condition if s.sid == "DeleteTaggedChildren"])) == 1
    error_message = "The control role may delete only this run's tagged volumes, interfaces and addresses."
  }
  assert {
    condition = tolist(one([
      for s in data.aws_iam_policy_document.control.statement : s.resources
      if s.sid == "PassOnlyTheWorkerRole"
    ])) == tolist([aws_iam_role.worker.arn])
    error_message = "The control role may pass only the worker role."
  }
}

run "run_id_is_validated" {
  command = plan
  variables {
    run_id = "Bad_Run"
  }
  expect_failures = [var.run_id]
}

run "artifact_quota_cleanup_is_prefix_scoped" {
  command = apply
  assert {
    condition = anytrue([for statement in data.aws_iam_policy_document.control.statement :
      statement.sid == "ArtifactQuotaVersionCleanup" &&
      toset(statement.actions) == toset(["s3:DeleteObjectVersion"]) &&
      toset(statement.resources) == toset(["${aws_s3_bucket.artifacts.arn}/release-artifacts/*", "${aws_s3_bucket.artifacts.arn}/quota-probes/*"])
    ])
    error_message = "Quota cleanup must be limited to exact object versions in artifact/probe prefixes."
  }
}
