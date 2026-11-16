resource "aws_ecr_repository" "fixtures" {
  name                 = "${var.run_id}-fixtures"
  image_tag_mutability = "IMMUTABLE"
  force_delete         = true
}

resource "aws_vpc_endpoint" "registry" {
  for_each            = toset(["ecr.api", "ecr.dkr"])
  vpc_id              = aws_vpc.staging.id
  service_name        = "com.amazonaws.${var.region}.${each.key}"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = aws_subnet.services[*].id
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
}

resource "aws_iam_role_policy" "worker_pull" {
  role = aws_iam_role.worker.id
  name = "ReadStagingFixtures"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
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

output "fixture_repository" {
  value = aws_ecr_repository.fixtures.repository_url
}
