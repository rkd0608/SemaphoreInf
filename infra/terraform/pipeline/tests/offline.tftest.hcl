# Offline checks for the release pipeline: no AWS calls, run with `terraform test`.
mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::014498623375:role/semafore-release" }
  }
  mock_resource "aws_sns_topic" {
    defaults = { arn = "arn:aws:sns:eu-north-1:014498623375:semafore-release-alarms" }
  }
  mock_resource "aws_codestarconnections_connection" {
    defaults = { arn = "arn:aws:codeconnections:eu-north-1:014498623375:connection/00000000-0000-0000-0000-000000000000" }
  }
  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::semafore-pipeline-test" }
  }
  mock_resource "aws_codebuild_project" {
    defaults = { arn = "arn:aws:codebuild:eu-north-1:014498623375:project/semafore-release" }
  }
  mock_resource "aws_cloudwatch_log_group" {
    defaults = { arn = "arn:aws:logs:eu-north-1:014498623375:log-group:/semafore/release" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
}

run "release_failures_alarm_per_environment" {
  command = apply
  variables {
    alarm_email = "oncall@example.test"
  }
  assert {
    condition     = toset(keys(aws_cloudwatch_metric_alarm.release_failed)) == toset(["stage", "prod"])
    error_message = "Each environment's release build has its own failure alarm."
  }
  assert {
    condition = alltrue([for env, alarm in aws_cloudwatch_metric_alarm.release_failed :
      alarm.namespace == "AWS/CodeBuild" && alarm.metric_name == "FailedBuilds" &&
      alarm.dimensions.ProjectName == "semafore-release-${env}" && alarm.threshold == 1 &&
    alarm.treat_missing_data == "notBreaching" && alarm.alarm_actions == toset([aws_sns_topic.release_alarms.arn])])
    error_message = "One failed release build notifies the release alarm topic; no builds is not a failure."
  }
  assert {
    condition     = length(aws_sns_topic_subscription.release_alarm_email) == 1
    error_message = "The alarm address is subscribed when given."
  }
}

run "no_email_without_an_address" {
  command = plan
  # terraform.tfvars names the real address; this case checks the empty default.
  variables {
    alarm_email        = ""
    canary_alert_email = ""
  }
  assert {
    condition     = length(aws_sns_topic_subscription.release_alarm_email) == 0
    error_message = "No subscription without an address."
  }
}
