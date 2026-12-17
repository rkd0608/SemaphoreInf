resource "aws_db_subnet_group" "staging" {
  name_prefix = "${var.run_id}-"
  subnet_ids  = aws_subnet.services[*].id
}

resource "aws_security_group" "database" {
  name_prefix = "${var.run_id}-db-"
  description = "Staging PostgreSQL"
  vpc_id      = aws_vpc.staging.id
}

locals {
  database_clients = {
    api        = aws_security_group.control["api"].id
    controller = aws_security_group.control["controller"].id
    gateway    = aws_security_group.gateway.id
  }
}

resource "aws_vpc_security_group_ingress_rule" "database" {
  for_each                     = local.database_clients
  security_group_id            = aws_security_group.database.id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_vpc_security_group_egress_rule" "database" {
  for_each                     = local.database_clients
  security_group_id            = each.value
  referenced_security_group_id = aws_security_group.database.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_db_parameter_group" "staging" {
  count       = var.postgres_diagnostics ? 1 : 0
  name        = "${var.run_id}-db"
  family      = "postgres17"
  description = "Staging D6 connection limits and diagnostics"
  parameter {
    name         = "max_connections"
    value        = tostring(var.postgres_max_connections)
    apply_method = "pending-reboot"
  }
  parameter {
    name         = "shared_preload_libraries"
    value        = "pg_stat_statements"
    apply_method = "pending-reboot"
  }
  parameter {
    name         = "track_activities"
    value        = "1"
    apply_method = "immediate"
  }
  parameter {
    name         = "track_io_timing"
    value        = "1"
    apply_method = "immediate"
  }
}

resource "aws_db_instance" "staging" {
  identifier                            = "${var.run_id}-db"
  snapshot_identifier                   = var.database_snapshot
  engine                                = "postgres"
  engine_version                        = var.postgres_version
  instance_class                        = var.postgres_instance_class
  parameter_group_name                  = var.postgres_diagnostics ? aws_db_parameter_group.staging[0].name : null
  database_insights_mode                = "standard"
  performance_insights_enabled          = var.postgres_diagnostics
  performance_insights_retention_period = var.postgres_diagnostics ? 7 : null
  allocated_storage                     = 20
  storage_type                          = "gp3"
  storage_encrypted                     = true
  db_name                               = "sema"
  username                              = "sema"
  manage_master_user_password           = true
  db_subnet_group_name                  = aws_db_subnet_group.staging.name
  vpc_security_group_ids                = [aws_security_group.database.id]
  publicly_accessible                   = false
  multi_az                              = var.database_multi_az
  backup_retention_period               = var.database_backup_days
  auto_minor_version_upgrade            = false
  copy_tags_to_snapshot                 = true
  deletion_protection                   = var.persistent
  skip_final_snapshot                   = !var.persistent
  final_snapshot_identifier             = var.persistent ? "${var.run_id}-db-final" : null

  lifecycle {
    precondition {
      condition     = !var.postgres_diagnostics || can(regex("^db\\.[mr][a-z0-9]+\\.[a-z0-9]+$", var.postgres_instance_class))
      error_message = "D6 requires a non-burstable db.m* or db.r* instance class."
    }
  }
}
