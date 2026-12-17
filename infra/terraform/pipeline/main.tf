# The Semafore release pipeline: every push to main is built and released to stage, then
# waits for a manual approval before the same commit is released to prod.
#
#   Source (GitHub main) -> Stage (CodeBuild release) -> Approve -> Prod (CodeBuild release)
#
# After the first apply, open the CodeConnections connection in the AWS console once and
# authorize GitHub; it stays PENDING (and the pipeline cannot start) until then.
terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.17.0"
    }
  }
  backend "s3" {
    bucket       = "semafore-tfstate-014498623375"
    key          = "pipeline/terraform.tfstate"
    region       = "eu-north-1"
    encrypt      = true
    use_lockfile = true
  }
}

variable "account_id" {
  type    = string
  default = "014498623375"
}

variable "region" {
  type    = string
  default = "eu-north-1"
}

variable "repository" {
  type    = string
  default = "rkd0608/SemaphoreInf"
}

variable "branch" {
  type    = string
  default = "main"
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account_id]
  default_tags {
    tags = { "semaphore:environment" = "pipeline" }
  }
}

resource "aws_codestarconnections_connection" "github" {
  name          = "semafore-github"
  provider_type = "GitHub"
}

resource "aws_s3_bucket" "artifacts" {
  bucket_prefix = "semafore-pipeline-"
}

resource "aws_s3_bucket_public_access_block" "artifacts" {
  bucket                  = aws_s3_bucket.artifacts.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_lifecycle_configuration" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  rule {
    id     = "expire-source-artifacts"
    status = "Enabled"
    filter {}
    expiration {
      days = 30
    }
  }
}

# -- release builds -------------------------------------------------------------------------

locals {
  environments = toset(["stage", "prod"])
}

data "aws_iam_policy_document" "codebuild_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["codebuild.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "release" {
  for_each           = local.environments
  name               = "semafore-release-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.codebuild_trust.json
}

# Each environment's release role reaches only that environment's bucket, parameters and hosts.
data "aws_iam_policy_document" "release" {
  for_each = local.environments
  statement {
    sid       = "TerraformState"
    actions   = ["s3:GetObject", "s3:ListBucket"]
    resources = ["arn:aws:s3:::semafore-tfstate-${var.account_id}", "arn:aws:s3:::semafore-tfstate-${var.account_id}/envs/${each.key}/*"]
  }
  statement {
    sid       = "EnvironmentBucket"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"]
    resources = ["arn:aws:s3:::${each.key}-artifacts-*", "arn:aws:s3:::${each.key}-artifacts-*/*"]
  }
  statement {
    sid       = "PipelineArtifacts"
    actions   = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject"]
    resources = ["${aws_s3_bucket.artifacts.arn}/*"]
  }
  statement {
    sid       = "CloneSource"
    actions   = ["codestar-connections:UseConnection", "codeconnections:UseConnection"]
    resources = [aws_codestarconnections_connection.github.arn]
  }
  statement {
    sid       = "PublishAgent"
    actions   = ["s3:PutObject"]
    resources = ["arn:aws:s3:::semafore-site-${var.account_id}/get/agent/*"]
  }
  statement {
    sid       = "RuntimeParameters"
    actions   = ["ssm:GetParameter", "ssm:PutParameter"]
    resources = ["arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/${each.key}/*"]
  }
  statement {
    sid       = "ParameterEncryption"
    actions   = ["kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey"]
    resources = ["*"]
    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["ssm.${var.region}.amazonaws.com"]
    }
  }
  statement {
    sid       = "RunBootstrap"
    actions   = ["ssm:SendCommand"]
    resources = ["arn:aws:ec2:${var.region}:${var.account_id}:instance/*"]
    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/semaphore:environment"
      values   = [each.key]
    }
  }
  statement {
    sid       = "RunShellDocument"
    actions   = ["ssm:SendCommand"]
    resources = ["arn:aws:ssm:${var.region}::document/AWS-RunShellScript"]
  }
  statement {
    sid = "Observe"
    actions = [
      "ssm:GetCommandInvocation", "ssm:DescribeInstanceInformation",
      "elasticloadbalancing:DescribeTargetHealth", "ec2:DescribeInstances",
    ]
    resources = ["*"]
  }
  statement {
    sid       = "Logs"
    actions   = ["logs:CreateLogGroup", "logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["arn:aws:logs:${var.region}:${var.account_id}:log-group:/semafore/release/${each.key}*"]
  }
  # The release canary (ADR-145) reports its measurements; its keys and results already sit under
  # the environment's parameters and bucket above.
  statement {
    sid       = "CanaryMetrics"
    actions   = ["cloudwatch:PutMetricData"]
    resources = ["*"]
    condition {
      test     = "StringEquals"
      variable = "cloudwatch:namespace"
      values   = ["Semafore/Canary"]
    }
  }
}

resource "aws_iam_role_policy" "release" {
  for_each = local.environments
  role     = aws_iam_role.release[each.key].id
  policy   = data.aws_iam_policy_document.release[each.key].json
}

resource "aws_cloudwatch_log_group" "release" {
  for_each          = local.environments
  name              = "/semafore/release/${each.key}"
  retention_in_days = 90
}

resource "aws_codebuild_project" "release" {
  for_each     = local.environments
  name         = "semafore-release-${each.key}"
  description  = "Build the Semafore release and roll it out to ${each.key}"
  service_role = aws_iam_role.release[each.key].arn
  # Build (~30 min), host rolls with soak windows (~20), the release canary at its worst case
  # (every deadline of a CPU app on two CLIs and an 8B model on an H100: ~232 min) and a full
  # rollback (~25) must all fit, so a timeout never cuts a rollback in half. A timeout mid-canary
  # leaves its apps to the hourly sweeper (canary.tf).
  build_timeout = 360

  source {
    type      = "CODEPIPELINE"
    buildspec = "infra/pipeline/buildspec.yml"
  }
  artifacts {
    type = "CODEPIPELINE"
  }
  environment {
    compute_type = "BUILD_GENERAL1_LARGE"
    image        = "aws/codebuild/standard:7.0"
    type         = "LINUX_CONTAINER"
    # The canary's CPU app is the `sema-app init` starter, built with Docker like a customer's.
    privileged_mode = true
    environment_variable {
      name  = "SEMAFORE_ENV"
      value = each.key
    }
    environment_variable {
      name  = "SEMAFORE_CANARY_GPU"
      value = contains(var.canary_gpu_environments, each.key) ? "1" : "0"
    }
  }
  logs_config {
    cloudwatch_logs {
      group_name = aws_cloudwatch_log_group.release[each.key].name
    }
  }
}

# -- pipeline -------------------------------------------------------------------------------

data "aws_iam_policy_document" "pipeline_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["codepipeline.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "pipeline" {
  name               = "semafore-pipeline"
  assume_role_policy = data.aws_iam_policy_document.pipeline_trust.json
}

data "aws_iam_policy_document" "pipeline" {
  statement {
    actions   = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject", "s3:GetBucketVersioning", "s3:ListBucket"]
    resources = [aws_s3_bucket.artifacts.arn, "${aws_s3_bucket.artifacts.arn}/*"]
  }
  statement {
    actions   = ["codestar-connections:UseConnection", "codeconnections:UseConnection"]
    resources = [aws_codestarconnections_connection.github.arn]
  }
  statement {
    actions   = ["codebuild:StartBuild", "codebuild:BatchGetBuilds"]
    resources = [for project in aws_codebuild_project.release : project.arn]
  }
}

resource "aws_iam_role_policy" "pipeline" {
  role   = aws_iam_role.pipeline.id
  policy = data.aws_iam_policy_document.pipeline.json
}

resource "aws_codepipeline" "release" {
  name           = "semafore-release"
  role_arn       = aws_iam_role.pipeline.arn
  pipeline_type  = "V2"
  execution_mode = "QUEUED"

  artifact_store {
    location = aws_s3_bucket.artifacts.bucket
    type     = "S3"
  }

  trigger {
    provider_type = "CodeStarSourceConnection"
    git_configuration {
      source_action_name = "GitHub"
      push {
        branches {
          includes = [var.branch]
        }
      }
    }
  }

  stage {
    name = "Source"
    action {
      name             = "GitHub"
      category         = "Source"
      owner            = "AWS"
      provider         = "CodeStarSourceConnection"
      version          = "1"
      output_artifacts = ["source"]
      configuration = {
        ConnectionArn    = aws_codestarconnections_connection.github.arn
        FullRepositoryId = var.repository
        BranchName       = var.branch
        # A full clone, so the release is named after its exact commit.
        OutputArtifactFormat = "CODEBUILD_CLONE_REF"
      }
    }
  }

  stage {
    name = "Stage"
    action {
      name            = "ReleaseToStage"
      category        = "Build"
      owner           = "AWS"
      provider        = "CodeBuild"
      version         = "1"
      input_artifacts = ["source"]
      configuration = {
        ProjectName = aws_codebuild_project.release["stage"].name
      }
    }
  }

  stage {
    name = "ApproveProd"
    action {
      name     = "Approve"
      category = "Approval"
      owner    = "AWS"
      provider = "Manual"
      version  = "1"
      configuration = {
        CustomData = "Stage is running this commit. Approve to release the same commit to prod."
      }
    }
  }

  stage {
    name = "Prod"
    action {
      name            = "ReleaseToProd"
      category        = "Build"
      owner           = "AWS"
      provider        = "CodeBuild"
      version         = "1"
      input_artifacts = ["source"]
      configuration = {
        ProjectName = aws_codebuild_project.release["prod"].name
      }
    }
  }
}

output "connection_arn" {
  value = aws_codestarconnections_connection.github.arn
}

output "pipeline" {
  value = aws_codepipeline.release.name
}
