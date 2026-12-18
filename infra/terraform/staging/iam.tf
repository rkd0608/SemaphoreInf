locals {
  ec2_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
  ssm_core         = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
  parameter_prefix = "arn:aws:ssm:${var.region}:${var.account_id}:parameter/semaphore/${var.run_id}"
  ec2_prefix       = "arn:aws:ec2:${var.region}:${var.account_id}"
}

resource "aws_iam_role" "worker" {
  name_prefix        = "${var.run_id}-worker-"
  assume_role_policy = local.ec2_trust
}

resource "aws_iam_role_policy_attachment" "worker_ssm" {
  role       = aws_iam_role.worker.name
  policy_arn = local.ssm_core
}

resource "aws_iam_role_policy" "worker" {
  role = aws_iam_role.worker.id
  name = "DenyParameterAccess"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Deny"
      Action   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"]
      Resource = "*"
    }]
  })
}

resource "aws_iam_instance_profile" "worker" {
  name_prefix = "${var.run_id}-worker-"
  role        = aws_iam_role.worker.name
}

resource "aws_iam_role" "service" {
  for_each           = local.service_roles
  name_prefix        = "${var.run_id}-${each.key}-"
  assume_role_policy = local.ec2_trust
}

resource "aws_iam_role_policy_attachment" "service_ssm" {
  for_each   = aws_iam_role.service
  role       = each.value.name
  policy_arn = local.ssm_core
}

resource "aws_iam_instance_profile" "service" {
  for_each    = aws_iam_role.service
  name_prefix = "${var.run_id}-${each.key}-"
  role        = each.value.name
}

locals {
  service_parameter_arns = {
    for role in local.service_roles : role => concat(
      ["${local.parameter_prefix}/${role}-runtime"],
      role == "gateway" ? ["${local.parameter_prefix}/turn-control-token"] : [],
      # A fleet run's boot reads the Nebius service account, launch key and per-run store key
      # from one parameter on the API and controller hosts (R6).
      contains(["api", "controller"], role) ? ["${local.parameter_prefix}/nebius-runtime"] : []
    )
  }
}

resource "aws_iam_role_policy" "service_bootstrap" {
  for_each = aws_iam_role.service
  role     = each.value.id
  name     = "StagingServiceBootstrap"
  policy = jsonencode({
    Version = "2012-10-17"
    # The analytics host never reads the database secret.
    Statement = concat([{
      Effect   = "Allow"
      Action   = "s3:GetObject"
      Resource = "${aws_s3_bucket.artifacts.arn}/bootstrap/*"
      }], each.key != "analytics" ? [] : [{
      # Hardening E16: the daily ClickHouse backup, written only under its own prefix.
      Effect   = "Allow"
      Action   = ["s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"]
      Resource = "${aws_s3_bucket.artifacts.arn}/clickhouse-backups/*"
      }], each.key == "analytics" ? [] : [{
      Effect   = "Allow"
      Action   = "secretsmanager:GetSecretValue"
      Resource = aws_db_instance.staging.master_user_secret[0].secret_arn
      }], [{
      Effect      = "Deny"
      Action      = ["ssm:GetParameter", "ssm:GetParameters"]
      NotResource = local.service_parameter_arns[each.key]
      }, {
      Effect   = "Deny"
      Action   = "ssm:GetParametersByPath"
      Resource = "*"
    }])
  })
}

resource "aws_iam_role_policy" "api" {
  role = aws_iam_role.service["api"].id
  name = "StagingAPI"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"]
      Resource = "${aws_s3_bucket.artifacts.arn}/*"
      }, {
      Effect   = "Allow"
      Action   = ["s3:ListBucket", "s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:ListBucketMultipartUploads"]
      Resource = aws_s3_bucket.artifacts.arn
      }, {
      Effect   = "Allow"
      Action   = ["ec2:DescribeInstances", "ssm:GetCommandInvocation"]
      Resource = "*"
      }, {
      Effect    = "Allow"
      Action    = "ssm:SendCommand"
      Resource  = "${local.ec2_prefix}:instance/*"
      Condition = { StringLike = { "ssm:resourceTag/semaphore:cluster" = [var.run_id, "${var.run_id}-*"] } }
      }, {
      Effect   = "Allow"
      Action   = "ssm:SendCommand"
      Resource = "arn:aws:ssm:${var.region}::document/AWS-RunShellScript"
      }, {
      # Fenced payload cleanup and quota capability probes delete exact versions.
      Effect   = "Allow"
      Action   = ["s3:DeleteObjectVersion"]
      Resource = ["${aws_s3_bucket.artifacts.arn}/release-artifacts/*", "${aws_s3_bucket.artifacts.arn}/quota-probes/*"]
    }]
  })
}

resource "aws_iam_role_policy" "controller" {
  role = aws_iam_role.service["controller"].id
  name = "StagingWorkerLifecycle"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["ec2:DescribeInstances", "ec2:DescribeVolumes", "ec2:DescribeNetworkInterfaces", "ec2:DescribeAddresses", "ec2:DescribeImages", "ec2:DescribeInstanceTypes", "ec2:DescribeInstanceTypeOfferings"]
      Resource = "*"
      }, {
      Effect   = "Allow"
      Action   = "servicequotas:GetServiceQuota"
      Resource = [for quota in ["L-1216C47A", "L-DB2E81BA", "L-417A185B"] : "arn:aws:servicequotas:${var.region}:${var.account_id}:ec2/${quota}"]
      }, {
      Effect    = "Allow"
      Action    = "ec2:RunInstances"
      Resource  = "${local.ec2_prefix}:instance/*"
      Condition = { StringLike = { "aws:RequestTag/semaphore:cluster" = [var.run_id, "${var.run_id}-*"] } }
      }, {
      Effect = "Allow"
      Action = "ec2:RunInstances"
      Resource = [
        "arn:aws:ec2:${var.region}::image/*",
        "${local.ec2_prefix}:subnet/${aws_subnet.workers[0].id}",
        "${local.ec2_prefix}:security-group/${aws_security_group.worker.id}",
        "${local.ec2_prefix}:network-interface/*",
        "${local.ec2_prefix}:volume/*"
      ]
      }, {
      Effect    = "Allow"
      Action    = "ec2:CreateTags"
      Resource  = [for kind in ["instance", "volume", "network-interface"] : "${local.ec2_prefix}:${kind}/*"]
      Condition = { StringEquals = { "ec2:CreateAction" = "RunInstances" } }
      }, {
      Effect    = "Allow"
      Action    = ["ec2:TerminateInstances", "ec2:DeleteVolume", "ec2:DeleteNetworkInterface", "ec2:ReleaseAddress"]
      Resource  = [for kind in ["instance", "volume", "network-interface", "elastic-ip"] : "${local.ec2_prefix}:${kind}/*"]
      Condition = { StringLike = { "ec2:ResourceTag/semaphore:cluster" = [var.run_id, "${var.run_id}-*"] } }
      }, {
      Effect    = "Allow"
      Action    = "iam:PassRole"
      Resource  = aws_iam_role.worker.arn
      Condition = { StringEquals = { "iam:PassedToService" = "ec2.amazonaws.com" } }
      }, {
      # Placement copies read the receipt-pinned platform bundle and mirror the fixture image.
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:GetObjectVersion"]
      Resource = "${aws_s3_bucket.artifacts.arn}/release-artifacts/*"
      }, {
      Effect   = "Allow"
      Action   = "ecr:GetAuthorizationToken"
      Resource = "*"
      }, {
      Effect   = "Allow"
      Action   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
      Resource = aws_ecr_repository.fixtures.arn
    }]
  })
}
