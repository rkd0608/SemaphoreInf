mock_provider "aws" {
  alias = "us_east_1"
  mock_resource "aws_sns_topic" {
    defaults = { arn = "arn:aws:sns:us-east-1:012345678901:stage-api-availability-alarms" }
  }
}

mock_provider "aws" {
  mock_data "aws_route53_zone" {
    defaults = { arn = "arn:aws:route53:::hostedzone/Z0123456789ABCDEFGHIJ", name = "staging.example.com" }
  }
  mock_resource "aws_acm_certificate" {
    defaults = {
      arn = "arn:aws:acm:us-east-1:012345678901:certificate/00000000-0000-0000-0000-000000000001"
      domain_validation_options = [for name in ["api.staging.example.com", "console.staging.example.com"] : {
        domain_name           = name
        resource_record_name  = "_x.${name}."
        resource_record_type  = "CNAME"
        resource_record_value = "_y.acm-validations.aws."
      }]
    }
  }
  mock_resource "aws_acm_certificate_validation" {
    defaults = {
      certificate_arn = "arn:aws:acm:us-east-1:012345678901:certificate/00000000-0000-0000-0000-000000000001"
    }
  }
  mock_resource "aws_sns_topic" {
    defaults = { arn = "arn:aws:sns:us-east-1:012345678901:stage-service-log-alarms" }
  }
  mock_resource "aws_eip" {
    defaults = { public_ip = "203.0.113.25" }
  }
  mock_resource "aws_instance" {
    defaults = { private_ip = "10.42.0.25" }
  }
  mock_resource "aws_vpc_endpoint" {
    defaults = { prefix_list_id = "pl-0123456789abcdef0" }
  }
  mock_resource "aws_db_instance" {
    defaults = {
      address = "db.stage.example.com"
      master_user_secret = [{
        secret_arn = "arn:aws:secretsmanager:us-east-1:012345678901:secret:rds-stage-ABC123"
      }]
    }
  }
  mock_resource "aws_lb" {
    defaults = {
      arn      = "arn:aws:elasticloadbalancing:us-east-1:012345678901:loadbalancer/app/stage/0123456789abcdef"
      dns_name = "stage.us-east-1.elb.amazonaws.com"
      zone_id  = "Z35SXDOTRQ7X7K"
    }
  }
  mock_resource "aws_lb_listener" {
    defaults = {
      arn = "arn:aws:elasticloadbalancing:us-east-1:012345678901:listener/app/stage/0123456789abcdef/0123456789abcdef"
    }
  }
  mock_resource "aws_lb_target_group" {
    defaults = {
      arn = "arn:aws:elasticloadbalancing:us-east-1:012345678901:targetgroup/stage/0123456789abcdef"
    }
  }
  mock_resource "aws_iam_role" {
    defaults = {
      arn = "arn:aws:iam::012345678901:role/staging-test"
    }
  }
  mock_resource "aws_ecr_repository" {
    defaults = {
      arn            = "arn:aws:ecr:us-east-1:012345678901:repository/w0-test-fixtures"
      repository_url = "012345678901.dkr.ecr.us-east-1.amazonaws.com/w0-test-fixtures"
    }
  }
}

variables {
  account_id              = "012345678901"
  region                  = "us-east-1"
  availability_zones      = ["us-east-1a", "us-east-1b"]
  run_id                  = "w0-test"
  public_zone_id          = "Z0123456789ABCDEFGHIJ"
  turn_hostname           = "turn.staging.example.com"
  operator_cidr           = "198.51.100.1/32"
  relay_ami               = "ami-0123456789abcdef0"
  relay_instance_type     = "t3.small"
  turn_ports              = { first = 45000, last = 45007 }
  worker_ice_port         = 50000
  worker_ingress_port     = 18443
  api_hostname            = "api.staging.example.com"
  postgres_version        = "17.6"
  postgres_instance_class = "db.t4g.medium"
  service_instance_type   = "t3.small"
}

run "d6_connection_limits_and_diagnostics" {
  command = plan
  variables {
    postgres_diagnostics     = true
    postgres_instance_class  = "db.m6i.large"
    postgres_max_connections = 200
  }
  assert {
    condition     = aws_db_instance.staging.performance_insights_enabled && aws_db_instance.staging.performance_insights_retention_period == 7 && aws_db_instance.staging.database_insights_mode == "standard" && aws_db_instance.staging.parameter_group_name == aws_db_parameter_group.staging[0].name
    error_message = "D6 must bind its parameter group and Standard Database Insights with Performance Insights."
  }
  assert {
    condition     = { for p in aws_db_parameter_group.staging[0].parameter : p.name => p.value } == { max_connections = "200", shared_preload_libraries = "pg_stat_statements", track_activities = "1", track_io_timing = "1" }
    error_message = "D6 limits and diagnostic settings must be explicit in the parameter group."
  }
}

run "d6_refuses_burstable_database" {
  command = plan
  variables {
    postgres_diagnostics = true
  }
  expect_failures = [aws_db_instance.staging]
}

run "public_edge_private_control_and_database" {
  command = apply

  assert {
    condition     = one(aws_instance.service["api"].root_block_device).volume_size == 80 && one(aws_instance.service["api"].root_block_device).encrypted && one(aws_instance.service["api"].root_block_device).delete_on_termination
    error_message = "Artifact verification needs disk capacity for a maximum bundle and private, disposable encrypted storage."
  }
  assert {
    condition     = !aws_lb.api["public"].internal && aws_lb.api["internal"].internal && aws_route53_record.api["public"].zone_id == var.public_zone_id && aws_route53_record.api["internal"].zone_id == aws_route53_zone.api_private.zone_id
    error_message = "The API hostname uses split DNS and distinct public and private load balancers."
  }
  assert {
    condition     = alltrue([for rule in aws_lb_listener_rule.sessions : rule.listener_arn == aws_lb_listener.api["public"].arn]) && toset(keys(aws_lb_listener_rule.sessions)) == toset(["websocket", "webrtc", "http_stream"]) && aws_vpc_security_group_egress_rule.worker_to_api.referenced_security_group_id == aws_security_group.edge["internal"].id
    error_message = "Only the public listener routes session paths; private workers dial the internal API."
  }
  assert {
    condition     = aws_db_instance.staging.manage_master_user_password && aws_db_instance.staging.storage_encrypted && aws_db_instance.staging.multi_az && !aws_db_instance.staging.publicly_accessible && aws_db_instance.staging.backup_retention_period > 0
    error_message = "RDS must manage the password, encrypt storage, keep backups and stay private across zones."
  }
  assert {
    condition     = length(aws_instance.service) == 5 && aws_instance.service["gateway-a"].subnet_id != aws_instance.service["gateway-b"].subnet_id && length(aws_vpc_security_group_ingress_rule.database) == 3
    error_message = "The API and controller are separate hosts, with two gateways in distinct zones and scoped database access."
  }
  assert {
    condition     = length(aws_vpc_endpoint.registry) == 2 && alltrue([for endpoint in aws_vpc_endpoint.registry : endpoint.private_dns_enabled]) && jsondecode(aws_iam_role_policy.worker_pull.policy).Statement[1].Resource == aws_ecr_repository.fixtures.arn && aws_ecr_repository.fixtures.image_tag_mutability == "IMMUTABLE"
    error_message = "Workers pull from the run's immutable ECR repository over private endpoints."
  }

  assert {
    condition = alltrue([
      length(aws_vpc_security_group_ingress_rule.clickhouse) == 2,
      alltrue([for rule in aws_vpc_security_group_ingress_rule.clickhouse : rule.security_group_id == aws_security_group.analytics.id && rule.from_port == 8123 && rule.to_port == 8123]),
      toset([for rule in aws_vpc_security_group_ingress_rule.clickhouse : rule.referenced_security_group_id]) == toset([aws_security_group.control["api"].id, aws_security_group.control["controller"].id]),
      !contains(keys(local.database_clients), "analytics"),
      !aws_instance.service["analytics"].associate_public_ip_address,
      length(jsondecode(aws_iam_role_policy.service_bootstrap["analytics"].policy).Statement) == 4,
      jsondecode(aws_iam_role_policy.service_bootstrap["analytics"].policy).Statement[1].Resource == "${aws_s3_bucket.artifacts.arn}/clickhouse-backups/*",
      one(aws_s3_bucket_lifecycle_configuration.artifacts.rule).filter[0].prefix == "clickhouse-backups/",
      length(jsondecode(aws_iam_role_policy.service_bootstrap["api"].policy).Statement) == 4,
      contains(jsondecode(aws_iam_role_policy.service_bootstrap["api"].policy).Statement[2].NotResource, "${local.parameter_prefix}/nebius-runtime"),
      contains(jsondecode(aws_iam_role_policy.service_bootstrap["controller"].policy).Statement[2].NotResource, "${local.parameter_prefix}/nebius-runtime"),
    ])
    error_message = "ClickHouse is private, reachable only from the API and controller, and its host cannot read the database secret."
  }

  assert {
    condition = alltrue([
      anytrue([for statement in jsondecode(aws_iam_role_policy.controller.policy).Statement : try(statement.Resource == "${aws_s3_bucket.artifacts.arn}/release-artifacts/*" && contains(statement.Action, "s3:GetObjectVersion"), false)]),
      anytrue([for statement in jsondecode(aws_iam_role_policy.controller.policy).Statement : try(statement.Resource == aws_ecr_repository.fixtures.arn && contains(statement.Action, "ecr:BatchGetImage"), false)]),
    ])
    error_message = "The controller reads the platform bundle and pulls the fixture image for placement copies."
  }
}

run "artifact_quota_cleanup_is_prefix_scoped" {
  command = apply
  assert {
    condition = anytrue([for statement in jsondecode(aws_iam_role_policy.api.policy).Statement : try(
      contains(statement.Action, "s3:DeleteObjectVersion") &&
    toset(statement.Resource) == toset(["${aws_s3_bucket.artifacts.arn}/release-artifacts/*", "${aws_s3_bucket.artifacts.arn}/quota-probes/*"]), false)])
    error_message = "Artifact quota cleanup deletes exact versions only under artifact and quota-probe prefixes."
  }
}

run "compact_uses_same_roles_and_keeps_builder_size" {
  command = apply

  variables {
    service_instance_type = "t2.small"
    builder_instance_type = "t3.small"
  }

  assert {
    condition     = length(aws_instance.service) == 5 && alltrue([for host in aws_instance.service : host.instance_type == "t2.small"]) && one(aws_instance.builder).instance_type == "t3.small"
    error_message = "Compact staging keeps all five service hosts and a separately sized builder."
  }
}

run "nebius_only_omits_aws_image_builder" {
  command = apply

  variables {
    build_worker_ami      = false
    nebius_worker_ingress = true
  }

  assert {
    condition = alltrue([
      length(aws_instance.builder) == 0,
      length(aws_iam_role.builder) == 0,
      length(aws_security_group.builder) == 0,
      !contains(keys(aws_vpc_security_group_ingress_rule.ssm_https), "builder"),
      output.builder_instance_id == null,
      length(aws_instance.service) == 5,
    ])
    error_message = "Nebius-only staging omits the AWS builder and keeps the control-plane roles."
  }

  assert {
    condition = alltrue([
      one(aws_lb_listener.nebius_worker).port == 8443,
      one(one(aws_lb_listener.nebius_worker).default_action).type == "fixed-response",
      aws_vpc_security_group_ingress_rule.public_https.cidr_ipv4 == var.operator_cidr,
      one(aws_vpc_security_group_ingress_rule.nebius_worker_https).from_port == 8443,
      one(aws_vpc_security_group_ingress_rule.nebius_worker_https).to_port == 8443,
      output.control_settings.nebius_worker_origin == "https://${var.api_hostname}:8443",
      !contains(flatten(local.nebius_worker_paths), "/v1/agent-tokens"),
      !contains(flatten(local.nebius_worker_paths), "/v1/worker-enrollment/*/challenge"),
      !contains(flatten(local.nebius_worker_paths), "/v1/worker-enrollment/*/status"),
      contains(flatten(local.nebius_worker_paths), "/v1/agent/agent_log"),
    ])
    error_message = "Only the default-deny worker listener accepts outside traffic, with operator routes excluded."
  }

  assert {
    condition = alltrue([
      one(aws_vpc_security_group_egress_rule.gateway_to_nebius_worker).cidr_ipv4 == "0.0.0.0/0",
      one(aws_vpc_security_group_egress_rule.gateway_to_nebius_worker).from_port == var.worker_ingress_port,
      one(aws_vpc_security_group_egress_rule.gateway_to_nebius_worker).to_port == var.worker_ingress_port,
    ])
    error_message = "Gateways must reach Nebius worker ingress over the internet, or the gateway probe never passes."
  }
}

run "gateway_leaves_the_balancer_before_it_stops" {
  command = apply

  assert {
    condition     = length(aws_vpc_security_group_egress_rule.gateway_to_nebius_worker) == 0
    error_message = "Without Nebius workers the gateways get no internet egress on the worker port."
  }

  assert {
    condition = alltrue([
      aws_lb_target_group.service["public-gateway"].health_check[0].path == "/readyz",
      aws_lb_target_group.service["public-gateway"].health_check[0].matcher == "200",
      aws_lb_target_group.service["public-gateway"].deregistration_delay == "30",
    ]) && alltrue([for group in aws_lb_target_group.service : group.health_check[0].interval == 5 && group.health_check[0].timeout == 2 && group.health_check[0].unhealthy_threshold == 2 && group.health_check[0].healthy_threshold == 2])
    error_message = "ADR-094: gateways are checked at /readyz every 5 s (2 s timeout, threshold 2) and drained for 30 s."
  }
  assert {
    condition     = alltrue([for host in aws_instance.service : host.monitoring])
    error_message = "Service hosts report CloudWatch metrics every minute (Plan 20)."
  }
}

run "single_gateway_has_one_target" {
  command = apply

  variables {
    gateway_count = 1
  }

  assert {
    condition     = length(aws_instance.service) == 4 && !contains(keys(aws_instance.service), "gateway-b") && length(aws_lb_target_group_attachment.service) == 3
    error_message = "A one-gateway topology provisions only the enabled host and target."
  }
}

run "stock_cpu_worker_bootstrap_network" {
  state_key = "stock_cpu"
  command   = apply
  variables {
    build_worker_ami = false
    worker_internet  = true
  }
  assert {
    condition = alltrue([
      one(aws_route_table.workers.route).cidr_block == "0.0.0.0/0",
      one(aws_route_table.workers.route).nat_gateway_id == aws_nat_gateway.staging.id,
      alltrue([for subnet in aws_subnet.workers : !subnet.map_public_ip_on_launch]),
      one(aws_vpc_security_group_egress_rule.worker_https).ip_protocol == "tcp",
      one(aws_vpc_security_group_egress_rule.worker_https).from_port == 443,
      one(aws_vpc_security_group_egress_rule.worker_https).to_port == 443,
      one(aws_vpc_security_group_egress_rule.worker_https).cidr_ipv4 == "0.0.0.0/0",
    ])
    error_message = "Stock CPU hosts need outbound HTTPS through NAT for the agent and registry."
  }
}

run "w0_staging_turn_foundation" {
  command = apply

  assert {
    condition     = length(aws_route_table.workers.route) == 0 && alltrue([for subnet in aws_subnet.workers : !subnet.map_public_ip_on_launch])
    error_message = "Workers have private addresses and no default route."
  }
  assert {
    condition     = aws_vpc_security_group_ingress_rule.ssm_https["relay"].referenced_security_group_id == module.turn.security_group_id && alltrue([for endpoint in aws_vpc_endpoint.ssm : endpoint.private_dns_enabled])
    error_message = "The relay can reach SSM on the VPC's private DNS path."
  }
  assert {
    condition     = aws_s3_bucket_public_access_block.artifacts.restrict_public_buckets && aws_s3_bucket_versioning.artifacts.versioning_configuration[0].status == "Enabled"
    error_message = "Bootstrap artifacts are private and versioned."
  }
  assert {
    condition     = output.relay_settings.control_url == "http://10.42.0.25:8099" && output.relay_settings.hostname == "w0-test.${var.turn_hostname}" && output.relay_settings.worker_ice_port == var.worker_ice_port
    error_message = "The root passes the same private control URL and exact worker ICE port to the run."
  }
}

run "fleet_worker_lifecycle_is_scoped_to_run_clusters" {
  command = apply

  assert {
    condition = alltrue([
      one([for statement in jsondecode(aws_iam_role_policy.controller.policy).Statement : try(statement.Condition.StringLike["aws:RequestTag/semaphore:cluster"], null) if statement.Action == "ec2:RunInstances" && can(statement.Condition.StringLike["aws:RequestTag/semaphore:cluster"])]) == [var.run_id, "${var.run_id}-*"],
      one([for statement in jsondecode(aws_iam_role_policy.controller.policy).Statement : try(statement.Condition.StringLike["ec2:ResourceTag/semaphore:cluster"], null) if contains(try(tolist(statement.Action), [statement.Action]), "ec2:TerminateInstances") && can(statement.Condition.StringLike["ec2:ResourceTag/semaphore:cluster"])]) == [var.run_id, "${var.run_id}-*"],
      jsondecode(aws_iam_role_policy.api.policy).Statement[3].Condition.StringLike["ssm:resourceTag/semaphore:cluster"] == [var.run_id, "${var.run_id}-*"]
    ])
    error_message = "Launch, cleanup and SSM enrollment must cover only this run and its placement clusters."
  }
}

run "console_host_shares_the_public_balancer" {
  command = plan
  variables {
    console_hostname = "console.staging.example.com"
  }
  assert {
    condition     = contains(aws_acm_certificate.api.subject_alternative_names, "console.staging.example.com") && aws_route53_record.console[0].name == "console.staging.example.com" && aws_route53_record.console[0].zone_id == var.public_zone_id
    error_message = "the console host must be on the API certificate and point at the public balancer"
  }
  assert {
    condition     = output.control_settings.console_origin == "https://console.staging.example.com" && output.control_settings.api_origin == "https://api.staging.example.com"
    error_message = "control settings must name both origins"
  }
}

run "service_logs_alarm_on_warn_and_error_rates" {
  command = apply
  variables {
    central_service_logs = true
    alarm_email          = "oncall@example.test"
  }
  assert {
    condition     = toset(keys(aws_cloudwatch_log_metric_filter.service_level)) == toset(["api-error", "api-warn", "controller-error", "controller-warn", "gateway-error", "gateway-warn"])
    error_message = "Every logged role needs a WARN and an ERROR line metric."
  }
  assert {
    condition = alltrue([for key, f in aws_cloudwatch_log_metric_filter.service_level :
      f.log_group_name == aws_cloudwatch_log_group.service[split("-", key)[0]].name &&
    f.pattern == (endswith(key, "-error") ? "{ $.level = \"ERROR\" }" : "{ $.level = \"WARN\" }")])
    error_message = "Each filter must read its own role's log group and match the slog level field."
  }
  assert {
    condition = alltrue([for key, a in aws_cloudwatch_metric_alarm.service_level :
      a.metric_name == aws_cloudwatch_log_metric_filter.service_level[key].metric_transformation[0].name &&
      a.treat_missing_data == "notBreaching" && a.alarm_actions == toset([aws_sns_topic.service_log_alarms[0].arn]) &&
    a.threshold == (endswith(key, "-error") ? 5 : 50)])
    error_message = "Alarms must watch their own metric, stay quiet without data and notify the topic."
  }
  assert {
    condition     = length(aws_sns_topic_subscription.service_log_alarm_email) == 1 && aws_sns_topic_subscription.service_log_alarm_email[0].endpoint == "oncall@example.test"
    error_message = "A configured alarm address is subscribed to the topic."
  }
}

run "no_service_log_alarms_without_central_logs" {
  command = plan
  variables {
    central_service_logs = false
  }
  assert {
    condition = (length(aws_cloudwatch_metric_alarm.service_level) == 0 && length(aws_sns_topic.service_log_alarms) == 0 &&
    length(aws_cloudwatch_metric_alarm.controller_silent) == 0 && length(aws_cloudwatch_log_metric_filter.fleet_health) == 0)
    error_message = "Alarms exist only where service logs reach CloudWatch."
  }
}

run "platform_alarms_watch_api_fleet_and_controller" {
  command = apply
  variables {
    central_service_logs   = true
    api_availability_check = true
    alarm_email            = "oncall@example.test"
  }
  assert {
    condition = (aws_route53_health_check.api[0].resource_path == "/v1/auth/providers" &&
      aws_route53_health_check.api[0].fqdn == "api.staging.example.com" && aws_route53_health_check.api[0].type == "HTTPS" &&
      aws_cloudwatch_metric_alarm.api_unreachable[0].namespace == "AWS/Route53" &&
      aws_cloudwatch_metric_alarm.api_unreachable[0].dimensions.HealthCheckId == aws_route53_health_check.api[0].id &&
      aws_cloudwatch_metric_alarm.api_unreachable[0].treat_missing_data == "breaching" &&
    aws_cloudwatch_metric_alarm.api_unreachable[0].alarm_actions == toset([aws_sns_topic.api_availability_alarms[0].arn]))
    error_message = "The outside-in API check probes /v1/auth/providers and alarms to its us-east-1 topic, also when Route 53 stops reporting."
  }
  assert {
    condition     = length(aws_sns_topic_subscription.api_availability_alarm_email) == 1
    error_message = "The alarm address also receives the us-east-1 availability alarms."
  }
  assert {
    condition = (toset(keys(aws_cloudwatch_log_metric_filter.fleet_health)) == toset(["summaries", "gpu-unready", "replica-starts", "replica-failures"]) &&
      alltrue([for k, f in aws_cloudwatch_log_metric_filter.fleet_health :
      f.pattern == "{ $.msg = \"fleet health summary\" }" && f.log_group_name == aws_cloudwatch_log_group.service["controller"].name]) &&
    aws_cloudwatch_log_metric_filter.fleet_health["gpu-unready"].metric_transformation[0].value == "$.gpu_allocations_unready")
    error_message = "Fleet metrics read the controller's health summary line and its JSON fields."
  }
  assert {
    condition = alltrue([for a in [aws_cloudwatch_metric_alarm.api_no_healthy_target[0], aws_cloudwatch_metric_alarm.api_5xx[0],
      aws_cloudwatch_metric_alarm.gpu_machine_unready[0], aws_cloudwatch_metric_alarm.replica_start_failures[0], aws_cloudwatch_metric_alarm.controller_silent[0]] :
    a.alarm_actions == toset([aws_sns_topic.service_log_alarms[0].arn]) && a.ok_actions == toset([aws_sns_topic.service_log_alarms[0].arn])])
    error_message = "Every platform alarm and recovery notifies the environment's alarm topic."
  }
  assert {
    condition     = aws_cloudwatch_metric_alarm.controller_silent[0].treat_missing_data == "breaching" && aws_cloudwatch_metric_alarm.api_no_healthy_target[0].treat_missing_data == "breaching"
    error_message = "A silent controller or a balancer with no API metrics is an outage, not OK."
  }
  assert {
    condition     = length([for q in aws_cloudwatch_metric_alarm.replica_start_failures[0].metric_query : q if q.return_data == true]) == 1
    error_message = "The start failure alarm evaluates one ratio expression."
  }
}

run "no_api_check_unless_requested" {
  command = plan
  variables {
    central_service_logs = true
  }
  assert {
    condition     = length(aws_route53_health_check.api) == 0 && length(aws_cloudwatch_metric_alarm.api_unreachable) == 0 && length(aws_cloudwatch_metric_alarm.controller_silent) == 1
    error_message = "The paid Route 53 check exists only where api_availability_check is set."
  }
}

# Hardening E13-E15: two controllers, two API hosts and two TURN relays, each pair across
# zones; the API hosts sit behind both API load balancers and their health check is /readyz.
run "zone_redundant_control_plane" {
  command = apply

  variables {
    controller_count = 2
    api_count        = 2
    turn_count       = 2
  }

  assert {
    condition = alltrue([
      length(aws_instance.service) == 7,
      aws_instance.service["controller"].subnet_id != aws_instance.service["controller-b"].subnet_id,
      aws_instance.service["api"].subnet_id != aws_instance.service["api-b"].subnet_id,
      one(aws_instance.service["api-b"].root_block_device).volume_size == 80,
      aws_instance.service["api-b"].iam_instance_profile == aws_iam_instance_profile.service["api"].name,
      aws_instance.service["controller-b"].iam_instance_profile == aws_iam_instance_profile.service["controller"].name,
    ])
    error_message = "The second controller and API host run in the other zone with their role's profile and disk."
  }
  assert {
    condition = alltrue([
      toset(keys(aws_lb_target_group_attachment.service)) == toset(["public-api", "internal-api", "public-api-api-b", "internal-api-api-b", "gateway-a", "gateway-b"]),
      aws_lb_target_group.service["public-api"].health_check[0].path == "/readyz",
      aws_lb_target_group.service["public-api"].health_check[0].matcher == "200",
    ])
    error_message = "Both API hosts serve both API load balancers, health-checked on /readyz."
  }
  assert {
    condition     = length(module.turn_b) == 1 && toset(keys(output.relays)) == toset(["relay", "relay-b"]) && length(aws_vpc_security_group_ingress_rule.ssm_https) >= 7
    error_message = "A second TURN relay exists, is listed for the gateways and reaches Systems Manager."
  }
}

run "single_zone_defaults_unchanged" {
  command = plan

  assert {
    condition     = length(module.turn_b) == 0 && toset(keys(aws_lb_target_group_attachment.service)) == toset(["public-api", "internal-api", "gateway-a", "gateway-b"])
    error_message = "The defaults keep one controller, one API host and one relay, with unchanged state addresses."
  }
}

# Hardening E12: realtime admission alarms read the gateways' admission summary line.
run "admission_alarms_read_the_gateway_summary" {
  command = apply
  variables {
    central_service_logs = true
  }
  assert {
    condition = (toset(keys(aws_cloudwatch_log_metric_filter.admission)) == toset(["summaries", "admitted", "capacity-refused", "breaker-opened", "accrual-failures", "start-unrecorded"]) &&
      alltrue([for k, f in aws_cloudwatch_log_metric_filter.admission :
      f.pattern == "{ $.msg = \"gateway admission summary\" }" && f.log_group_name == aws_cloudwatch_log_group.service["gateway"].name]) &&
    aws_cloudwatch_log_metric_filter.admission["start-unrecorded"].metric_transformation[0].value == "$.billing_start_unrecorded")
    error_message = "Admission metrics read the gateway summary line and its JSON fields."
  }
  assert {
    condition = alltrue([for a in [aws_cloudwatch_metric_alarm.capacity_refusals[0], aws_cloudwatch_metric_alarm.admission_breaker_open[0],
      aws_cloudwatch_metric_alarm.billing_accrual_failures[0], aws_cloudwatch_metric_alarm.billing_start_unrecorded[0]] :
    a.alarm_actions == toset([aws_sns_topic.service_log_alarms[0].arn])]) && length(output.platform_alarms) == 9
    error_message = "Admission alarms notify the service alarm topic and are listed."
  }
}
