# Platform-run registry for customer pushes (ADR-118). The API creates one repository per
# organization app under the run's prefix and issues 15-minute push credentials by assuming the
# push role with a session policy narrowed to that one repository. Repositories are created by
# the API, not Terraform, so teardown deletes them by prefix (see the README).

locals {
  platform_registry_prefix = "${var.run_id}-sema"
  platform_repositories    = "arn:aws:ecr:${var.region}:${var.account_id}:repository/${local.platform_registry_prefix}/*"
}

resource "aws_iam_role" "registry_push" {
  name_prefix          = "${var.run_id}-registry-push-"
  max_session_duration = 3600
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = aws_iam_role.service["api"].arn }
      Action    = "sts:AssumeRole"
    }]
  })
}

# The ceiling for every push session. Each session's inline policy narrows it to one repository.
resource "aws_iam_role_policy" "registry_push" {
  role = aws_iam_role.registry_push.id
  name = "PushPlatformRepositories"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "ecr:GetAuthorizationToken"
      Resource = "*"
      }, {
      Effect = "Allow"
      Action = [
        "ecr:BatchCheckLayerAvailability", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart",
        "ecr:CompleteLayerUpload", "ecr:PutImage", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer",
      ]
      Resource = local.platform_repositories
    }]
  })
}

# The API creates each app's repository (with tags and a lifecycle rule), assumes the push role,
# deletes a repository once its app's delete is confirmed (Plan 26 J3c), and reads image sizes for
# the per-organization storage cap (ADR-118 §6).
resource "aws_iam_role_policy" "api_registry" {
  role = aws_iam_role.service["api"].id
  name = "StagingPlatformRegistry"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "sts:AssumeRole"
      Resource = aws_iam_role.registry_push.arn
      }, {
      Effect   = "Allow"
      Action   = ["ecr:CreateRepository", "ecr:TagResource", "ecr:PutLifecyclePolicy", "ecr:DeleteRepository", "ecr:DescribeImages"]
      Resource = local.platform_repositories
    }]
  })
}

# AWS workers pull platform images, and the controller mirrors them to other placements (ADR-112).
resource "aws_iam_role_policy" "worker_platform_pull" {
  role = aws_iam_role.worker.id
  name = "PullPlatformRepositories"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
      Resource = local.platform_repositories
    }]
  })
}

resource "aws_iam_role_policy" "controller_platform_pull" {
  role = aws_iam_role.service["controller"].id
  name = "MirrorPlatformRepositories"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
      Resource = local.platform_repositories
    }]
  })
}

output "platform_registry" {
  value = {
    registry      = "${var.account_id}.dkr.ecr.${var.region}.amazonaws.com"
    prefix        = local.platform_registry_prefix
    push_role_arn = aws_iam_role.registry_push.arn
  }
}
