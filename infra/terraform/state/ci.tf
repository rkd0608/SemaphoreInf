# GitHub Actions deploys stage and prod with short-lived credentials from GitHub's OIDC
# provider; no AWS keys are stored in GitHub. The role can read Terraform outputs, upload
# releases, publish the worker agent and run the host bootstrap over SSM; it cannot change
# infrastructure (Terraform applies stay with an operator).
variable "github_repository" {
  type    = string
  default = "rkd0608/SemaphoreInf"
}

resource "aws_iam_openid_connect_provider" "github" {
  url            = "https://token.actions.githubusercontent.com"
  client_id_list = ["sts.amazonaws.com"]
}

data "aws_iam_policy_document" "deploy_trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [aws_iam_openid_connect_provider.github.arn]
    }
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }
    # Only the main branch (stage) and the protected prod environment can deploy.
    condition {
      test     = "StringLike"
      variable = "token.actions.githubusercontent.com:sub"
      values = [
        "repo:${var.github_repository}:ref:refs/heads/main",
        "repo:${var.github_repository}:environment:stage",
        "repo:${var.github_repository}:environment:prod",
      ]
    }
  }
}

resource "aws_iam_role" "deploy" {
  name                 = "semafore-github-deploy"
  assume_role_policy   = data.aws_iam_policy_document.deploy_trust.json
  max_session_duration = 3600
}

data "aws_iam_policy_document" "deploy" {
  statement {
    sid       = "TerraformState"
    actions   = ["s3:GetObject", "s3:ListBucket"]
    resources = [aws_s3_bucket.state.arn, "${aws_s3_bucket.state.arn}/envs/*"]
  }
  statement {
    sid     = "EnvironmentBuckets"
    actions = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"]
    resources = [
      "arn:aws:s3:::stage-artifacts-*", "arn:aws:s3:::stage-artifacts-*/*",
      "arn:aws:s3:::prod-artifacts-*", "arn:aws:s3:::prod-artifacts-*/*",
    ]
  }
  statement {
    sid       = "PublishAgent"
    actions   = ["s3:PutObject"]
    resources = ["arn:aws:s3:::semafore-site-${var.account_id}/get/agent/*"]
  }
  statement {
    sid     = "RuntimeParameters"
    actions = ["ssm:GetParameter", "ssm:PutParameter"]
    resources = [
      "arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/stage/*",
      "arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/prod/*",
    ]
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
      values   = ["stage", "prod"]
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
}

resource "aws_iam_role_policy" "deploy" {
  role   = aws_iam_role.deploy.id
  policy = data.aws_iam_policy_document.deploy.json
}

output "deploy_role_arn" {
  value = aws_iam_role.deploy.arn
}
