# Realtime admission alarms (hardening E12), read from each gateway's one-a-minute
# "gateway admission summary" line (cmd/sema-app/admission_summary.go). They notify the same
# topic as alarms.tf and exist only with central_service_logs.
#
#   capacity-refusals        customers were turned away for capacity (counted, unlike
#                            infra/monitoring/alerts.yml, which excluded capacity refusals)
#   admission-breaker-open   a gateway's worker circuit breaker opened
#   billing-accrual-failures paid sessions could not record usage
#   billing-start-unrecorded sessions ended with their billing start never recorded (the
#                            accepted uncharged gap; see docs/operations/realtime-billing-gaps.md)

variable "admission_alarm_thresholds" {
  description = "Realtime admission alarm thresholds over 5 minutes, summed across gateways: the share of admissions refused for capacity (with at least capacity_refusal_minimum refusals), and accrual failures."
  type = object({
    capacity_refusal_ratio   = number
    capacity_refusal_minimum = number
    accrual_failures_per_5m  = number
  })
  default = { capacity_refusal_ratio = 0.05, capacity_refusal_minimum = 5, accrual_failures_per_5m = 3 }
  validation {
    condition = (var.admission_alarm_thresholds.capacity_refusal_ratio > 0 && var.admission_alarm_thresholds.capacity_refusal_ratio <= 1 &&
    var.admission_alarm_thresholds.capacity_refusal_minimum >= 1 && var.admission_alarm_thresholds.accrual_failures_per_5m >= 1)
    error_message = "The refusal ratio is in (0, 1]; minimums are at least 1."
  }
}

locals {
  admission_summary   = "{ $.msg = \"gateway admission summary\" }"
  admission_namespace = "Semafore/${var.run_id}/Admission"
  admission_metrics = local.platform_alarms ? {
    summaries        = "1"
    admitted         = "$.admitted"
    capacity-refused = "$.capacity_refused"
    breaker-opened   = "$.breaker_opened"
    accrual-failures = "$.accrual_failures"
    start-unrecorded = "$.billing_start_unrecorded"
  } : {}
}

resource "aws_cloudwatch_log_metric_filter" "admission" {
  for_each       = local.admission_metrics
  name           = "${var.run_id}-admission-${each.key}"
  log_group_name = aws_cloudwatch_log_group.service["gateway"].name
  pattern        = local.admission_summary
  metric_transformation {
    namespace = local.admission_namespace
    name      = each.key
    value     = each.value
    unit      = "Count"
  }
}

resource "aws_cloudwatch_metric_alarm" "capacity_refusals" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-capacity-refusals"
  alarm_description   = "At least ${var.admission_alarm_thresholds.capacity_refusal_minimum} realtime admissions in 5 minutes, ${floor(var.admission_alarm_thresholds.capacity_refusal_ratio * 100)}% or more, were refused for capacity. Check warm floors (--catalog-warm-tiers), the controller and the GPU fleet; the gateways' 'gateway admission summary' lines are in /semaphore/staging/${var.run_id}/gateway."
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  threshold           = var.admission_alarm_thresholds.capacity_refusal_ratio
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns

  metric_query {
    id = "refused"
    metric {
      namespace   = local.admission_namespace
      metric_name = aws_cloudwatch_log_metric_filter.admission["capacity-refused"].metric_transformation[0].name
      period      = 300
      stat        = "Sum"
    }
  }
  metric_query {
    id = "admitted"
    metric {
      namespace   = local.admission_namespace
      metric_name = aws_cloudwatch_log_metric_filter.admission["admitted"].metric_transformation[0].name
      period      = 300
      stat        = "Sum"
    }
  }
  metric_query {
    id          = "refusal_ratio"
    expression  = "IF(refused >= ${var.admission_alarm_thresholds.capacity_refusal_minimum}, refused / (refused + admitted), 0)"
    label       = "Capacity refusal ratio"
    return_data = true
  }
}

resource "aws_cloudwatch_metric_alarm" "admission_breaker_open" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-admission-breaker-open"
  alarm_description   = "A gateway opened its worker circuit breaker: a worker kept failing dials or setups. Find the worker in the gateway log (/semaphore/staging/${var.run_id}/gateway) and replace it if it stays unhealthy."
  namespace           = local.admission_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.admission["breaker-opened"].metric_transformation[0].name
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

resource "aws_cloudwatch_metric_alarm" "billing_accrual_failures" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-billing-accrual-failures"
  alarm_description   = "Paid realtime sessions failed to record usage ${var.admission_alarm_thresholds.accrual_failures_per_5m}+ times in 5 minutes. Usage is retried; with SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP set, sessions close as billing_unavailable. Check the database and the gateway log."
  namespace           = local.admission_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.admission["accrual-failures"].metric_transformation[0].name
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = var.admission_alarm_thresholds.accrual_failures_per_5m
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}

resource "aws_cloudwatch_metric_alarm" "billing_start_unrecorded" {
  count               = local.platform_alarms ? 1 : 0
  alarm_name          = "${var.run_id}-billing-start-unrecorded"
  alarm_description   = "A realtime session ended without its billing start recorded, so it was not charged (the accepted gap: the start kept failing until the session ended). The gateway log line 'ended with its billing start unrecorded' names each session."
  namespace           = local.admission_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.admission["start-unrecorded"].metric_transformation[0].name
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.platform_alarm_sns
  ok_actions          = local.platform_alarm_sns
}
