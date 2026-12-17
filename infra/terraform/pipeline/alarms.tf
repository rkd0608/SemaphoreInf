# Release failure alarms: a failed release build in either environment notifies the release
# alarm topic. The pipeline stops at a failed stage, so one failure is enough to page.

variable "alarm_email" {
  description = "Optional email address subscribed to release failure alarms. Each address must confirm the subscription email once."
  type        = string
  default     = ""
}

resource "aws_sns_topic" "release_alarms" {
  name = "semafore-release-alarms"
}

resource "aws_sns_topic_subscription" "release_alarm_email" {
  count     = var.alarm_email != "" ? 1 : 0
  topic_arn = aws_sns_topic.release_alarms.arn
  protocol  = "email"
  endpoint  = var.alarm_email
}

resource "aws_cloudwatch_metric_alarm" "release_failed" {
  for_each            = local.environments
  alarm_name          = "semafore-release-${each.key}-failed"
  alarm_description   = "A release build for ${each.key} failed, so the pipeline stopped and ${each.key} still runs the previous release. Read the build log in /semafore/release/${each.key} or the semafore-release pipeline, fix the cause and push again."
  namespace           = "AWS/CodeBuild"
  metric_name         = "FailedBuilds"
  dimensions          = { ProjectName = aws_codebuild_project.release[each.key].name }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.release_alarms.arn]
  ok_actions          = [aws_sns_topic.release_alarms.arn]
}

output "release_alarms" {
  value = [for alarm in aws_cloudwatch_metric_alarm.release_failed : alarm.alarm_name]
}
