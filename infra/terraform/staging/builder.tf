resource "aws_security_group" "builder" {
  count = var.build_worker_ami ? 1 : 0

  name_prefix = "${var.run_id}-build-"
  description = "Disposable staging worker image builder"
  vpc_id      = aws_vpc.staging.id
}

resource "aws_vpc_security_group_egress_rule" "builder_https" {
  count = var.build_worker_ami ? 1 : 0

  security_group_id = aws_security_group.builder[0].id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_iam_role" "builder" {
  count = var.build_worker_ami ? 1 : 0

  name_prefix        = "${var.run_id}-build-"
  assume_role_policy = local.ec2_trust
}

resource "aws_iam_role_policy_attachment" "builder_ssm" {
  count = var.build_worker_ami ? 1 : 0

  role       = aws_iam_role.builder[0].name
  policy_arn = local.ssm_core
}

resource "aws_iam_role_policy" "builder" {
  count = var.build_worker_ami ? 1 : 0

  role = aws_iam_role.builder[0].id
  name = "ReadWorkerBinary"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "s3:GetObject"
      Resource = "${aws_s3_bucket.artifacts.arn}/bootstrap/sema-app"
      }, {
      Effect   = "Deny"
      Action   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"]
      Resource = "*"
    }]
  })
}

resource "aws_iam_instance_profile" "builder" {
  count = var.build_worker_ami ? 1 : 0

  name_prefix = "${var.run_id}-build-"
  role        = aws_iam_role.builder[0].name
}

resource "aws_instance" "builder" {
  count = var.build_worker_ami ? 1 : 0

  ami                         = var.relay_ami
  instance_type               = var.builder_instance_type
  subnet_id                   = aws_subnet.services[0].id
  vpc_security_group_ids      = [aws_security_group.builder[0].id]
  iam_instance_profile        = aws_iam_instance_profile.builder[0].name
  associate_public_ip_address = false

  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  root_block_device {
    encrypted             = true
    delete_on_termination = true
    volume_type           = "gp3"
  }
}

output "builder_instance_id" {
  value = one(aws_instance.builder[*].id)
}
