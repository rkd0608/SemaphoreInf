data "aws_iam_policy_document" "ec2_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

# Workers: Systems Manager only. The EC2 instance identity role used for enrollment is
# provided by EC2 itself and needs no policy here.
resource "aws_iam_role" "worker" {
  name_prefix        = "${var.run_id}-worker-"
  assume_role_policy = data.aws_iam_policy_document.ec2_assume.json
}

resource "aws_iam_role_policy_attachment" "worker_ssm" {
  role       = aws_iam_role.worker.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "worker" {
  name_prefix = "${var.run_id}-worker-"
  role        = aws_iam_role.worker.name
}

# Control plane: launch and terminate only this run's tagged workers, observe instances,
# pass only the worker role, and use only the run bucket. Used through the instance role.
resource "aws_iam_role" "control" {
  name_prefix        = "${var.run_id}-control-"
  assume_role_policy = data.aws_iam_policy_document.ec2_assume.json
}

resource "aws_iam_role_policy_attachment" "control_ssm" {
  role       = aws_iam_role.control.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

data "aws_iam_policy_document" "control" {
  statement {
    sid       = "LaunchTaggedWorkers"
    actions   = ["ec2:RunInstances"]
    resources = ["arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:instance/*"]
    condition {
      test     = "StringEquals"
      variable = "aws:RequestTag/semaphore:cluster"
      values   = [var.run_id]
    }
  }
  statement {
    sid     = "LaunchFromPinnedInputs"
    actions = ["ec2:RunInstances"]
    resources = [
      "arn:aws:ec2:${var.region}::image/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:subnet/${aws_subnet.worker.id}",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:security-group/${aws_security_group.worker.id}",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:network-interface/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:volume/*",
    ]
  }
  statement {
    sid     = "TagOnLaunch"
    actions = ["ec2:CreateTags"]
    # The root volume and network interface are tagged at launch so a leftover child can be found.
    resources = [
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:instance/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:volume/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:network-interface/*",
    ]
    condition {
      test     = "StringEquals"
      variable = "ec2:CreateAction"
      values   = ["RunInstances"]
    }
  }
  statement {
    sid       = "TerminateTaggedWorkers"
    actions   = ["ec2:TerminateInstances"]
    resources = ["arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:instance/*"]
    condition {
      test     = "StringEquals"
      variable = "ec2:ResourceTag/semaphore:cluster"
      values   = [var.run_id]
    }
  }
  statement {
    sid       = "ObserveInstances"
    actions   = ["ec2:DescribeInstances"]
    resources = ["*"]
  }
  statement {
    sid       = "ObserveOwnedChildren"
    actions   = ["ec2:DescribeVolumes", "ec2:DescribeNetworkInterfaces", "ec2:DescribeAddresses"]
    resources = ["*"]
  }
  statement {
    sid     = "DeleteTaggedChildren"
    actions = ["ec2:DeleteVolume", "ec2:DeleteNetworkInterface", "ec2:ReleaseAddress"]
    resources = [
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:volume/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:network-interface/*",
      "arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:elastic-ip/*",
    ]
    condition {
      test     = "StringEquals"
      variable = "ec2:ResourceTag/semaphore:cluster"
      values   = [var.run_id]
    }
  }
  statement {
    sid       = "PassOnlyTheWorkerRole"
    actions   = ["iam:PassRole"]
    resources = [aws_iam_role.worker.arn]
  }
  # The control plane runs the enrollment relay itself, so the admin token never leaves it.
  statement {
    sid       = "RelayToTaggedWorkers"
    actions   = ["ssm:SendCommand"]
    resources = ["arn:aws:ec2:${var.region}:${data.aws_caller_identity.current.account_id}:instance/*"]
    condition {
      test     = "StringEquals"
      variable = "ssm:resourceTag/semaphore:cluster"
      values   = [var.run_id]
    }
  }
  statement {
    sid       = "RelayDocument"
    actions   = ["ssm:SendCommand"]
    resources = ["arn:aws:ssm:${var.region}::document/AWS-RunShellScript"]
  }
  statement {
    sid       = "RelayResults"
    actions   = ["ssm:GetCommandInvocation"]
    resources = ["*"]
  }
  # The only user-supplied secret (the OIDC client secret) arrives as a run-scoped SecureString.
  statement {
    sid       = "RunParameters"
    actions   = ["ssm:GetParameter"]
    resources = ["arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter/semaphore/${var.run_id}/*"]
  }
  statement {
    sid       = "RunArtifacts"
    actions   = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject", "s3:ListBucket", "s3:ListBucketVersions", "s3:GetBucketVersioning"]
    resources = [aws_s3_bucket.artifacts.arn, "${aws_s3_bucket.artifacts.arn}/*"]
  }
  statement {
    sid       = "ArtifactQuotaVersionCleanup"
    actions   = ["s3:DeleteObjectVersion"]
    resources = ["${aws_s3_bucket.artifacts.arn}/release-artifacts/*", "${aws_s3_bucket.artifacts.arn}/quota-probes/*"]
  }
}

resource "aws_iam_role_policy" "control" {
  name_prefix = "${var.run_id}-control-"
  role        = aws_iam_role.control.id
  policy      = data.aws_iam_policy_document.control.json
}

resource "aws_iam_instance_profile" "control" {
  name_prefix = "${var.run_id}-control-"
  role        = aws_iam_role.control.name
}
