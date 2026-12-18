# Platform health alarms beyond log levels (observability.tf). They notify the same topic,
# <env>-service-log-alarms, and exist only where service logs reach CloudWatch
# (central_service_logs), because several read the controller's fleet health summary.
#
#   api-unreachable         Route 53 health checkers cannot GET https://<api>/v1/auth/providers
#                           (us-east-1 alarm and topic; see api_availability_check)
#   api-no-healthy-target   the public balancer has no healthy API target
#   api-5xx                 the API answered with many 5xx through the public balancer
#   gpu-machine-unready     a GPU machine lived 20+ minutes with no ready replica
#   replica-start-failures  half or more of recent replica starts failed
#   controller-silent       the controller stopped logging its fleet health summary
#
# Thresholds are starting points; tune them after a week of data (docs/operations/slos.md).

variable "api_availability_check" {
  description = "Probe https://<api_hostname>/v1/auth/providers from Route 53 health checkers and alarm when it fails. Route 53 publishes health check metrics only in us-east-1, so that alarm and its topic live there."
  type        = bool
  default     = false
}

variable "platform_alarm_thresholds" {
  description = "Platform health alarm thresholds: API 5xx responses per 5 minutes, and the share of replica starts that may fail in 15 minutes (with at least start_failure_minimum failures)."
  type = object({
    api_5xx_per_5m        = number
    start_failure_ratio   = number
    start_failure_minimum = number
  })
  default = { api_5xx_per_5m = 25, start_failure_ratio = 0.5, start_failure_minimum = 3 }
  validation {
    condition = (var.platform_alarm_thresholds.api_5xx_per_5m >= 1 &&
      var.platform_alarm_thresholds.start_failure_ratio > 0 && var.platform_alarm_thresholds.start_failure_ratio <= 1 &&
    var.platform_alarm_thresholds.start_failure_minimum >= 1)
    error_message = "5xx and failure minimums must be at least 1 and the failure ratio in (0, 1]."
  }
}

provider "aws" {
  alias               = "us_east_1"
  region              = "us-east-1"
  allowed_account_ids = [var.account_id]
  default_tags {
    tags = {
      "semaphore:environment" = var.environment
      "semaphore:run"         = var.run_id
    }
  }
}

locals {
  platform_alarms     = var.central_service_logs
  platform_alarm_sns  = var.central_service_logs ? [aws_sns_topic.service_log_alarms[0].arn] : []
  health_summary      = "{ $.msg = \"fleet health summary\" }"
  health_namespace    = "Semafore/${var.run_id}/Fleet"
  api_check_enabled   = var.central_service_logs && var.api_availability_check
  public_api_balancer = aws_lb.api["public"].arn_suffix
  public_api_targets  = aws_lb_target_group.service["public-api"].arn_suffix
}

# -- API serving ---------------------------------------------------------------------------------

resource "aws_route53_health_check" "api" {
  count             = local.api_check_enabled ? 1 : 0
  fqdn              = var.api_hostname
  type              = "HTTPS"
  port              = 443
  resource_path     = "/v1/auth/providers"
  request_interval  = 30
  failure_threshold = 3
  enable_sni        = true
  tags              = { Name = "${var.run_id}-api-auth-providers" }
}

resource "aws_sns_topic" "api_availability_alarms" {
  provider = aws.us_east_1
  count    = local.api_check_enabled ? 1 : 0
  name     = "${var.run_id}-api-availability-alarms"
}

resource "aws_sns_topic_subscription" "api_availability_alarm_email" {
  provider  = aws.us_east_1
  count     = local.api_check_enabled && var.alarm_email != "" ? 1 : 0
  topic_arn = aws_sns_topic.api_availability_alarms[0].arn
  protocol  = "email"
  endpoint  = var.alarm_email
}

resource "aws_cloudwatch_metric_alarm" "api_unreachable" {
  provider            = aws.us_east_1
  count               = local.api_check_enabled ? 1 : 0
  alarm_name          = "${var.run_id}-api-unreachable"
  alarm_description   = "Route 53 health checkers cannot GET https://${var.api_hostname}/v1/auth/providers: customers cannot sign in or call the API. Check the public balancer's API targets and the api log group /semaphore/staging/${var.run_id}/api."
  namespace           = "AWS/Route53"
  metric_name         = "HealthCheckStatus"
  dimensions          = { HealthCheckId = aws_route53_health_check.api[0].id }
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 3
  datapoints_to_alarm = 2
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.api_availability_alarms[0].arn]
  ok_actions          = [aws_sns_topic.api_availability_alarms[0].arn]
}

resource "aws_cloudwatch_metric_alarm" "api_no_healthy_target" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-api-no-healthy-target"
  alarm_description   = "The public balancer has no healthy API target: every API request fails. Check the api hosts and their journal in /semaphore/staging/${var.run_id}/api."
  namespace           = "AWS/ApplicationELB"
  metric_name         = "HealthyHostCount"
  dimensions          = { LoadBalancer = local.public_api_balancer, TargetGroup = local.public_api_targets }
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 3
  datapoints_to_alarm = 2
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

resource "aws_cloudwatch_metric_alarm" "api_5xx" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-api-5xx"
  alarm_description   = "The API returned ${var.platform_alarm_thresholds.api_5xx_per_5m} or more 5xx responses in 5 minutes through the public balancer. Find request IDs with: semafore_deploy.py logs --env ${var.run_id} --id <request ID>."
  namespace           = "AWS/ApplicationELB"
  metric_name         = "HTTPCode_Target_5XX_Count"
  dimensions          = { LoadBalancer = local.public_api_balancer, TargetGroup = local.public_api_targets }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 2
  datapoints_to_alarm = 1
  threshold           = var.platform_alarm_thresholds.api_5xx_per_5m
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

# -- Fleet health (the controller's one-a-minute summary, cmd/sema-app/health_summary.go) --------

locals {
  health_metrics = local.platform_alarms ? {
    summaries        = "1"
    gpu-unready      = "$.gpu_allocations_unready"
    replica-starts   = "$.replica_starts"
    replica-failures = "$.replica_start_failures"
  } : {}
}

resource "aws_cloudwatch_log_metric_filter" "fleet_health" {
  for_each       = local.health_metrics
  name           = "${var.run_id}-fleet-${each.key}"
  log_group_name = aws_cloudwatch_log_group.service["controller"].name
  pattern        = local.health_summary
  metric_transformation {
    namespace = local.health_namespace
    name      = each.key
    value     = each.value
    unit      = "Count"
  }
}

resource "aws_cloudwatch_metric_alarm" "gpu_machine_unready" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-gpu-machine-unready"
  alarm_description   = "A GPU machine has run for 20+ minutes with no ready replica: it costs money and serves nobody. The machine is in the affected app's sema-app app status (runtime allocations); the controller's 'fleet health summary' lines are in /semaphore/staging/${var.run_id}/controller."
  namespace           = local.health_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.fleet_health["gpu-unready"].metric_transformation[0].name
  statistic           = "Maximum"
  period              = 300
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

resource "aws_cloudwatch_metric_alarm" "replica_start_failures" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-replica-start-failures"
  alarm_description   = "At least ${var.platform_alarm_thresholds.start_failure_minimum} replica starts failed in 15 minutes, ${floor(var.platform_alarm_thresholds.start_failure_ratio * 100)}% or more of starts. Read the failures with: sema-app app diagnostics (customer view) or the startup_failure rows of the affected revisions."
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  threshold           = var.platform_alarm_thresholds.start_failure_ratio
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns

  # Each summary counts the last 15 minutes, so the maximum over 5 minutes is the window's count.
  metric_query {
    id = "failures"
    metric {
      namespace   = local.health_namespace
      metric_name = aws_cloudwatch_log_metric_filter.fleet_health["replica-failures"].metric_transformation[0].name
      period      = 300
      stat        = "Maximum"
    }
  }
  metric_query {
    id = "starts"
    metric {
      namespace   = local.health_namespace
      metric_name = aws_cloudwatch_log_metric_filter.fleet_health["replica-starts"].metric_transformation[0].name
      period      = 300
      stat        = "Maximum"
    }
  }
  metric_query {
    id          = "failure_ratio"
    expression  = "IF(failures >= ${var.platform_alarm_thresholds.start_failure_minimum}, failures / MAX([starts, failures]), 0)"
    label       = "Replica start failure ratio"
    return_data = true
  }
}

resource "aws_cloudwatch_metric_alarm" "controller_silent" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-controller-silent"
  alarm_description   = "The controller logged no fleet health summary for 10 minutes: it is down, cannot reach the database, or its logs stopped shipping. Workers are not being started or replaced. Check the controller host and /semaphore/staging/${var.run_id}/controller."
  namespace           = local.health_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.fleet_health["summaries"].metric_transformation[0].name
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

output "platform_alarms" {
  value = local.platform_alarms ? concat(
    [for a in [aws_cloudwatch_metric_alarm.api_no_healthy_target, aws_cloudwatch_metric_alarm.api_5xx,
      aws_cloudwatch_metric_alarm.gpu_machine_unready, aws_cloudwatch_metric_alarm.replica_start_failures,
      aws_cloudwatch_metric_alarm.controller_silent, aws_cloudwatch_metric_alarm.capacity_refusals,
      aws_cloudwatch_metric_alarm.admission_breaker_open, aws_cloudwatch_metric_alarm.billing_accrual_failures,
    aws_cloudwatch_metric_alarm.billing_start_unrecorded] : a[0].alarm_name],
    local.api_check_enabled ? [aws_cloudwatch_metric_alarm.api_unreachable[0].alarm_name] : []
  ) : []
}
