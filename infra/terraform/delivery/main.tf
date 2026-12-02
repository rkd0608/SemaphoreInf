terraform {
  required_version = ">= 1.7"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "= 6.17.0"
    }
  }
}

variable "environment" {
  type = string
  validation {
    condition     = contains(["staging", "production"], var.environment)
    error_message = "Select staging or production."
  }
}

variable "repository" { type = string }
variable "connection_arn" { type = string }
variable "artifact_bucket" { type = string }
variable "pipeline_role_arn" { type = string }
variable "build_role_arn" { type = string }
variable "api_url" { type = string }
variable "download_url" { type = string }

variable "deployment_projects" {
  description = "Existing environment-scoped CodeBuild deploy projects for each component."
  type = object({
    frontend = string
    backend  = string
    cli      = string
  })
}

locals {
  prefix = "semaphore-${var.environment}"
  lanes = {
    frontend = ["frontend"]
    backend  = ["backend"]
    cli      = ["cli"]
    all      = ["backend", "frontend", "cli"]
  }
  tags = { "semaphore:environment" = var.environment }
}

resource "aws_cloudwatch_log_group" "build" {
  name              = "/semaphore/${var.environment}/delivery/build"
  retention_in_days = var.environment == "production" ? 90 : 30
  tags              = local.tags
}

resource "aws_codebuild_project" "package" {
  name          = "${local.prefix}-package"
  service_role  = var.build_role_arn
  build_timeout = 45
  tags          = local.tags

  source {
    type      = "CODEPIPELINE"
    buildspec = "infra/delivery/buildspec.yml"
  }
  artifacts {
    type = "CODEPIPELINE"
  }
  environment {
    compute_type = "BUILD_GENERAL1_MEDIUM"
    image        = "aws/codebuild/standard:7.0"
    type         = "LINUX_CONTAINER"
  }
  logs_config {
    cloudwatch_logs {
      status     = "ENABLED"
      group_name = aws_cloudwatch_log_group.build.name
    }
  }
}

resource "aws_codepipeline" "release" {
  for_each       = local.lanes
  name           = "${local.prefix}-${each.key}"
  role_arn       = var.pipeline_role_arn
  pipeline_type  = "V2"
  execution_mode = "QUEUED"
  tags           = local.tags

  artifact_store {
    location = var.artifact_bucket
    type     = "S3"
  }

  dynamic "variable" {
    for_each = contains(each.value, "cli") ? [1] : []
    content {
      name        = "ReleaseVersion"
      description = "SemVer with a leading v for the CLI publication."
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
      namespace        = "Source"
      output_artifacts = ["Source"]
      configuration = {
        ConnectionArn        = var.connection_arn
        FullRepositoryId     = var.repository
        BranchName           = "main"
        DetectChanges        = "false"
        OutputArtifactFormat = "CODE_ZIP"
      }
    }
  }

  stage {
    name = "Package"
    dynamic "action" {
      for_each = toset(each.value)
      content {
        name             = "Build-${action.value}"
        category         = "Build"
        owner            = "AWS"
        provider         = "CodeBuild"
        version          = "1"
        input_artifacts  = ["Source"]
        output_artifacts = ["Package-${action.value}"]
        configuration = {
          ProjectName = aws_codebuild_project.package.name
          EnvironmentVariables = jsonencode([
            { name = "COMPONENT", value = action.value, type = "PLAINTEXT" },
            { name = "SOURCE_COMMIT", value = "#{Source.CommitId}", type = "PLAINTEXT" },
            { name = "RELEASE_VERSION", value = action.value == "cli" ? "#{variables.ReleaseVersion}" : "unused", type = "PLAINTEXT" },
            { name = "API_URL", value = var.api_url, type = "PLAINTEXT" },
            { name = "DOWNLOAD_URL", value = var.download_url, type = "PLAINTEXT" }
          ])
        }
      }
    }
  }

  dynamic "stage" {
    for_each = var.environment == "production" ? [1] : []
    content {
      name = "Approve"
      action {
        name     = "ApproveProduction"
        category = "Approval"
        owner    = "AWS"
        provider = "Manual"
        version  = "1"
        configuration = {
          CustomData = "Review the packages built from #{Source.CommitId} before deploying to production."
        }
      }
    }
  }

  stage {
    name = "Deploy"
    dynamic "action" {
      for_each = toset(each.value)
      content {
        name            = "Deploy-${action.value}"
        category        = "Build"
        owner           = "AWS"
        provider        = "CodeBuild"
        version         = "1"
        run_order       = each.key == "all" && action.value != "backend" ? 2 : 1
        input_artifacts = ["Package-${action.value}"]
        configuration = {
          ProjectName = var.deployment_projects[action.value]
          EnvironmentVariables = jsonencode([
            { name = "TARGET_ENVIRONMENT", value = var.environment, type = "PLAINTEXT" },
            { name = "COMPONENT", value = action.value, type = "PLAINTEXT" },
            { name = "SOURCE_COMMIT", value = "#{Source.CommitId}", type = "PLAINTEXT" },
            { name = "PIPELINE_EXECUTION_ID", value = "#{codepipeline.PipelineExecutionId}", type = "PLAINTEXT" }
          ])
        }
      }
    }
  }
}

output "pipelines" {
  value = { for component, pipeline in aws_codepipeline.release : component => pipeline.name }
}
