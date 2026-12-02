variable "central_service_logs" {
  description = "Forward staging API, controller and gateway journals to run-scoped CloudWatch logs."
  type        = bool
  default     = false
}

locals {
  logged_service_roles = var.central_service_logs ? toset(["api", "controller", "gateway"]) : toset([])
}

resource "aws_cloudwatch_log_group" "service" {
  for_each          = local.logged_service_roles
  name              = "/semaphore/staging/${var.run_id}/${each.key}"
  retention_in_days = 30
}

resource "aws_iam_role_policy" "cloudwatch_service_logs" {
  for_each = aws_cloudwatch_log_group.service
  role     = aws_iam_role.service[each.key].id
  name     = "PublishServiceJournal"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "arn:aws:logs:${var.region}:${var.account_id}:log-group:${each.value.name}:log-stream:*"
      },
      {
        Effect   = "Allow"
        Action   = ["logs:DescribeLogStreams"]
        Resource = "arn:aws:logs:${var.region}:${var.account_id}:log-group:${each.value.name}"
      }
    ]
  })
}

output "service_log_groups" {
  value = { for role, group in aws_cloudwatch_log_group.service : role => group.name }
}
