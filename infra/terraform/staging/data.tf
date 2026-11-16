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

resource "aws_db_instance" "staging" {
  identifier                  = "${var.run_id}-db"
  engine                      = "postgres"
  engine_version              = var.postgres_version
  instance_class              = var.postgres_instance_class
  allocated_storage           = 20
  storage_type                = "gp3"
  storage_encrypted           = true
  db_name                     = "sema"
  username                    = "sema"
  manage_master_user_password = true
  db_subnet_group_name        = aws_db_subnet_group.staging.name
  vpc_security_group_ids      = [aws_security_group.database.id]
  publicly_accessible         = false
  multi_az                    = true
  backup_retention_period     = 1
  auto_minor_version_upgrade  = false
  copy_tags_to_snapshot       = true
  skip_final_snapshot         = true
}
