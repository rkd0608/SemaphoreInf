# The release canary's schedules, alarms and dashboard (ADR-145, docs/operations/release-canary.md).
#
# - An hourly sweeper per environment deletes canary apps a crashed run left behind. It never
#   deploys anything; it is on by default and exits at once while the canary is not enabled.
# - A nightly canary run per environment, created DISABLED: it rents machines, so turning it on
#   (canary_nightly_environments) is a deliberate, priced decision. GPU apps need
#   canary_gpu_environments as well.
# - Alarms on a failed run, an unconfirmed teardown and service keys about to expire.

variable "canary_nightly_environments" {
  description = "Environments whose nightly canary schedule is enabled (it costs money when it runs)."
  type        = set(string)
  default     = []
}

variable "canary_gpu_environments" {
  description = "Environments where release and nightly canaries may rent an H100 for the 8B app."
  type        = set(string)
  default     = []
}

variable "canary_sweeper_enabled" {
  type    = bool
  default = true
}

variable "canary_alert_email" {
  description = "Optional address subscribed to canary alarms (confirm the subscription email once)."
  type        = string
  default     = ""
}

locals {
  canary_namespace = "Semafore/Canary"
}

resource "aws_iam_role" "canary" {
  for_each           = local.environments
  name               = "semafore-canary-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.codebuild_trust.json
}

# The scheduled canary acts only through its own service keys; AWS-wise it reads its keys, the
# environment's Terraform outputs, and writes results under canary/ in the environment's bucket.
data "aws_iam_policy_document" "canary" {
  for_each = local.environments
  statement {
    sid       = "TerraformOutputs"
    actions   = ["s3:GetObject", "s3:ListBucket"]
    resources = ["arn:aws:s3:::semafore-tfstate-${var.account_id}", "arn:aws:s3:::semafore-tfstate-${var.account_id}/envs/${each.key}/*"]
  }
  statement {
    sid       = "CanaryResults"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = ["arn:aws:s3:::${each.key}-artifacts-*/canary/*"]
  }
  statement {
    sid       = "ListCanaryResults"
    actions   = ["s3:ListBucket"]
    resources = ["arn:aws:s3:::${each.key}-artifacts-*"]
    condition {
      test     = "StringLike"
      variable = "s3:prefix"
      values   = ["canary/*"]
    }
  }
  statement {
    sid       = "CanaryKeys"
    actions   = ["ssm:GetParameter"]
    resources = ["arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/${each.key}/canary/*"]
  }
  statement {
    sid       = "KeyDecryption"
    actions   = ["kms:Decrypt"]
    resources = ["*"]
    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["ssm.${var.region}.amazonaws.com"]
    }
  }
  statement {
    sid       = "CanaryMetrics"
    actions   = ["cloudwatch:PutMetricData"]
    resources = ["*"]
    condition {
      test     = "StringEquals"
      variable = "cloudwatch:namespace"
      values   = [local.canary_namespace]
    }
  }
  statement {
    sid = "ConnectionListActions"
    # CodeBuild also calls list-level connection actions when it validates a CODECONNECTIONS
    # source. They accept no resource ARN, so a statement scoped to the connection never matches.
    actions = [
      "codestar-connections:ListConnections", "codestar-connections:ListInstallationTargets",
      "codestar-connections:ListTagsForResource", "codeconnections:ListConnections",
      "codeconnections:ListInstallationTargets", "codeconnections:ListTagsForResource",
    ]
    resources = ["*"]
  }
  statement {
    sid = "CloneSource"
    # CodeBuild checks the service role for GetConnectionToken when a project's source uses
    # CODECONNECTIONS auth; without it CreateProject fails with OAuthProviderException.
    actions = [
      "codestar-connections:UseConnection", "codeconnections:UseConnection",
      "codestar-connections:GetConnectionToken", "codeconnections:GetConnectionToken",
      "codestar-connections:GetConnection", "codeconnections:GetConnection",
      "codestar-connections:PassConnection", "codeconnections:PassConnection",
    ]
    resources = [aws_codestarconnections_connection.github.arn]
  }
  statement {
    sid       = "Logs"
    actions   = ["logs:CreateLogGroup", "logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["arn:aws:logs:${var.region}:${var.account_id}:log-group:/semafore/canary/${each.key}*"]
  }
}

resource "aws_iam_role_policy" "canary" {
  for_each = local.environments
  role     = aws_iam_role.canary[each.key].id
  policy   = data.aws_iam_policy_document.canary[each.key].json
}

resource "aws_cloudwatch_log_group" "canary" {
  for_each          = local.environments
  name              = "/semafore/canary/${each.key}"
  retention_in_days = 90
}

resource "aws_codebuild_project" "canary" {
  for_each = local.environments
  name     = "semafore-canary-${each.key}"
  # The role's connection permissions must exist before CodeBuild validates the source.
  depends_on   = [aws_iam_role_policy.canary]
  description  = "Release canary for ${each.key}: hourly sweep, nightly run"
  service_role = aws_iam_role.canary[each.key].arn
  # Longer than the longest canary run at its worst case (~232 min) plus set-up.
  build_timeout = 300

  source {
    type            = "GITHUB"
    location        = "https://github.com/${var.repository}.git"
    git_clone_depth = 1
    buildspec       = "infra/pipeline/canary-buildspec.yml"
    auth {
      type     = "CODECONNECTIONS"
      resource = aws_codestarconnections_connection.github.arn
    }
  }
  source_version = var.branch
  artifacts {
    type = "NO_ARTIFACTS"
  }
  environment {
    compute_type    = "BUILD_GENERAL1_SMALL"
    image           = "aws/codebuild/standard:7.0"
    type            = "LINUX_CONTAINER"
    privileged_mode = true
    environment_variable {
      name  = "SEMAFORE_ENV"
      value = each.key
    }
    environment_variable {
      name  = "CANARY_GPU"
      value = contains(var.canary_gpu_environments, each.key) ? "1" : "0"
    }
  }
  logs_config {
    cloudwatch_logs {
      group_name = aws_cloudwatch_log_group.canary[each.key].name
    }
  }
}

data "aws_iam_policy_document" "scheduler_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["scheduler.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "canary_scheduler" {
  name               = "semafore-canary-scheduler"
  assume_role_policy = data.aws_iam_policy_document.scheduler_trust.json
}

resource "aws_iam_role_policy" "canary_scheduler" {
  role = aws_iam_role.canary_scheduler.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["codebuild:StartBuild"]
      Resource = [for project in aws_codebuild_project.canary : project.arn]
    }]
  })
}

resource "aws_scheduler_schedule" "canary_sweep" {
  for_each            = local.environments
  name                = "semafore-canary-sweep-${each.key}"
  schedule_expression = "cron(17 * * * ? *)"
  state               = var.canary_sweeper_enabled ? "ENABLED" : "DISABLED"
  flexible_time_window {
    mode = "OFF"
  }
  target {
    arn      = "arn:aws:scheduler:::aws-sdk:codebuild:startBuild"
    role_arn = aws_iam_role.canary_scheduler.arn
    input = jsonencode({
      ProjectName                  = aws_codebuild_project.canary[each.key].name
      EnvironmentVariablesOverride = [{ Name = "CANARY_COMMAND", Value = "sweep", Type = "PLAINTEXT" }]
    })
  }
}

resource "aws_scheduler_schedule" "canary_nightly" {
  for_each            = local.environments
  name                = "semafore-canary-nightly-${each.key}"
  schedule_expression = "cron(0 3 * * ? *)"
  state               = contains(var.canary_nightly_environments, each.key) ? "ENABLED" : "DISABLED"
  flexible_time_window {
    mode = "OFF"
  }
  target {
    arn      = "arn:aws:scheduler:::aws-sdk:codebuild:startBuild"
    role_arn = aws_iam_role.canary_scheduler.arn
    input = jsonencode({
      ProjectName                  = aws_codebuild_project.canary[each.key].name
      EnvironmentVariablesOverride = [{ Name = "CANARY_COMMAND", Value = "run", Type = "PLAINTEXT" }]
    })
  }
}

# -- alarms and dashboard ---------------------------------------------------------------------

resource "aws_sns_topic" "canary" {
  name = "semafore-canary-alerts"
}

resource "aws_sns_topic_subscription" "canary_email" {
  count     = var.canary_alert_email == "" ? 0 : 1
  topic_arn = aws_sns_topic.canary.arn
  protocol  = "email"
  endpoint  = var.canary_alert_email
}

resource "aws_cloudwatch_metric_alarm" "canary_failed" {
  for_each            = local.environments
  alarm_name          = "semafore-canary-failed-${each.key}"
  alarm_description   = "A ${each.key} canary run failed or was refused. See docs/operations/release-canary.md."
  namespace           = local.canary_namespace
  metric_name         = "RunSucceeded"
  dimensions          = { Environment = each.key }
  statistic           = "Minimum"
  period              = 3600
  evaluation_periods  = 1
  comparison_operator = "LessThanThreshold"
  threshold           = 1
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.canary.arn]
}

resource "aws_cloudwatch_metric_alarm" "canary_teardown" {
  for_each            = local.environments
  alarm_name          = "semafore-canary-teardown-${each.key}"
  alarm_description   = "A ${each.key} canary could not confirm its apps were deleted: machines may still be rented."
  namespace           = local.canary_namespace
  metric_name         = "TeardownFailed"
  dimensions          = { Environment = each.key }
  statistic           = "Maximum"
  period              = 300
  evaluation_periods  = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  threshold           = 1
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.canary.arn]
}

resource "aws_cloudwatch_metric_alarm" "canary_keys" {
  for_each            = local.environments
  alarm_name          = "semafore-canary-keys-${each.key}"
  alarm_description   = "The ${each.key} canary's service keys expire within 5 days: run canary.py rotate-keys."
  namespace           = local.canary_namespace
  metric_name         = "CredentialDaysLeft"
  dimensions          = { Environment = each.key }
  statistic           = "Minimum"
  period              = 86400
  evaluation_periods  = 1
  comparison_operator = "LessThanThreshold"
  threshold           = 5
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.canary.arn]
}

resource "aws_cloudwatch_dashboard" "canary" {
  dashboard_name = "semafore-canary"
  dashboard_body = jsonencode({
    widgets = concat(
      [for index, env in tolist(local.environments) : {
        type   = "metric"
        x      = index * 12
        y      = 0
        width  = 12
        height = 6
        properties = {
          title   = "${env}: time to first ready (s)"
          region  = var.region
          view    = "timeSeries"
          stat    = "Maximum"
          period  = 3600
          metrics = [for key in ["cpu", "gpu-8b"] : [local.canary_namespace, "ReadySeconds", "Environment", env, "App", key, "Cli", "candidate"]]
        }
      }],
      [for index, env in tolist(local.environments) : {
        type   = "metric"
        x      = index * 12
        y      = 6
        width  = 12
        height = 6
        properties = {
          title   = "${env}: 8B GPU start by phase (s)"
          region  = var.region
          view    = "bar"
          stat    = "Maximum"
          period  = 86400
          metrics = [for phase in ["preparation", "machine_boot", "weight_download", "image_pull", "app_start", "gateway_probe"] : [local.canary_namespace, "PhaseSeconds", "Environment", env, "App", "gpu-8b", "Cli", "candidate", "Phase", phase]]
        }
      }],
      [for index, env in tolist(local.environments) : {
        type   = "metric"
        x      = index * 12
        y      = 12
        width  = 12
        height = 6
        properties = {
          title  = "${env}: runs passed, teardown failures, first request (s)"
          region = var.region
          view   = "timeSeries"
          period = 3600
          metrics = [
            [local.canary_namespace, "RunSucceeded", "Environment", env, { stat = "Minimum" }],
            [local.canary_namespace, "TeardownFailed", "Environment", env, { stat = "Maximum" }],
            [local.canary_namespace, "FirstRequestSeconds", "Environment", env, "App", "gpu-8b", "Cli", "candidate", { stat = "Maximum" }],
          ]
        }
      }]
    )
  })
}

output "canary_alert_topic" {
  value = aws_sns_topic.canary.arn
}
