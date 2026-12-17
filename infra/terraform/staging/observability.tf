variable "central_service_logs" {
  description = "Forward staging API, controller and gateway journals to run-scoped CloudWatch logs."
  type        = bool
  default     = false
}

locals {
  logged_service_roles = var.central_service_logs ? toset(["api", "controller", "gateway"]) : toset([])
}

resource "aws_cloudwatch_log_group" "service" {
  for_each          = local.logged_service_roles
  name              = "/semaphore/staging/${var.run_id}/${each.key}"
  retention_in_days = 30
}

resource "aws_iam_role_policy" "cloudwatch_service_logs" {
  for_each = aws_cloudwatch_log_group.service
  role     = aws_iam_role.service[each.key].id
  name     = "PublishServiceJournal"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "arn:aws:logs:${var.region}:${var.account_id}:log-group:${each.value.name}:log-stream:*"
      },
      {
        Effect   = "Allow"
        Action   = ["logs:DescribeLogStreams"]
        Resource = "arn:aws:logs:${var.region}:${var.account_id}:log-group:${each.value.name}"
      }
    ]
  })
}

output "service_log_groups" {
  value = { for role, group in aws_cloudwatch_log_group.service : role => group.name }
}

# -- WARN/ERROR rate alarms ---------------------------------------------------------------------
# sema-app logs one slog JSON object per line, so each event's message is matched with a JSON
# filter on its "level". Each role and level gets a line-count metric and an alarm on its rate.

variable "alarm_email" {
  description = "Optional address subscribed to the service log alarm topic; AWS mails a confirmation link first."
  type        = string
  default     = ""
}

variable "service_log_alarm_thresholds" {
  description = "Log lines per 5 minutes that alarm: ERROR on one period, WARN on two in a row."
  type        = object({ error = number, warn = number })
  default     = { error = 5, warn = 50 }
  validation {
    condition     = var.service_log_alarm_thresholds.error >= 1 && var.service_log_alarm_thresholds.warn >= 1
    error_message = "Alarm thresholds must be at least one line."
  }
}

locals {
  service_log_levels = {
    error = { level = "ERROR", periods = 2, datapoints = 1, threshold = var.service_log_alarm_thresholds.error }
    warn  = { level = "WARN", periods = 2, datapoints = 2, threshold = var.service_log_alarm_thresholds.warn }
  }
  service_log_metrics = {
    for pair in setproduct(sort(tolist(local.logged_service_roles)), sort(keys(local.service_log_levels))) :
    "${pair[0]}-${pair[1]}" => merge(local.service_log_levels[pair[1]], { role = pair[0] })
  }
  service_log_namespace = "Semafore/${var.run_id}/ServiceLogs"
}

resource "aws_sns_topic" "service_log_alarms" {
  count = var.central_service_logs ? 1 : 0
  name  = "${var.run_id}-service-log-alarms"
}

resource "aws_sns_topic_subscription" "service_log_alarm_email" {
  count     = var.central_service_logs && var.alarm_email != "" ? 1 : 0
  topic_arn = aws_sns_topic.service_log_alarms[0].arn
  protocol  = "email"
  endpoint  = var.alarm_email
}

resource "aws_cloudwatch_log_metric_filter" "service_level" {
  for_each       = local.service_log_metrics
  name           = "${var.run_id}-${each.key}-lines"
  log_group_name = aws_cloudwatch_log_group.service[each.value.role].name
  pattern        = "{ $.level = \"${each.value.level}\" }"
  metric_transformation {
    namespace     = local.service_log_namespace
    name          = "${each.key}-lines"
    value         = "1"
    default_value = "0"
    unit          = "Count"
  }
}

resource "aws_cloudwatch_metric_alarm" "service_level" {
  for_each            = local.service_log_metrics
  alarm_name          = "${var.run_id}-${each.key}-rate"
  alarm_description   = "${each.value.role} logged at least ${each.value.threshold} ${each.value.level} lines in 5 minutes. Find the lines with: semafore_deploy.py logs --env ${var.run_id} --id <request or job ID>, or CloudWatch Logs Insights on ${aws_cloudwatch_log_group.service[each.value.role].name}."
  namespace           = local.service_log_namespace
  metric_name         = aws_cloudwatch_log_metric_filter.service_level[each.key].metric_transformation[0].name
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = each.value.periods
  datapoints_to_alarm = each.value.datapoints
  threshold           = each.value.threshold
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.service_log_alarms[0].arn]
  ok_actions          = [aws_sns_topic.service_log_alarms[0].arn]
}

output "service_log_alarm_topic" {
  value = var.central_service_logs ? aws_sns_topic.service_log_alarms[0].arn : ""
}
