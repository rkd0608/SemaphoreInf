# Explicit native lookup targets complement tag discovery at retained closeout.
output "retained_inventory_scope" {
  value = {
    database_identifier = aws_db_instance.staging.identifier
    artifact_bucket     = aws_s3_bucket.artifacts.id
    fixture_repository  = aws_ecr_repository.fixtures.name
    app_registry_prefix = local.platform_registry_prefix
    load_balancer_arns = concat(
      [for lb in aws_lb.api : lb.arn],
      aws_lb.worker_links[*].arn
    )
  }
}
