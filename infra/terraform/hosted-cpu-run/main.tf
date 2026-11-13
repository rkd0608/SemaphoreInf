terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.80"
    }
  }
}

provider "aws" {
  region = var.region
  default_tags {
    tags = { "semaphore:run" = var.run_id }
  }
}

data "aws_availability_zones" "available" {
  state = "available"
}

data "aws_caller_identity" "current" {}

data "aws_ssm_parameter" "al2023" {
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64"
}

locals {
  azs = slice(data.aws_availability_zones.available.names, 0, 2)
}

# Network: public subnets hold only the load balancers and the NAT gateway. The control plane
# egresses through NAT; the worker subnet has no route to the internet at all.
resource "aws_vpc" "run" {
  cidr_block           = "10.42.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true
}

resource "aws_internet_gateway" "run" {
  vpc_id = aws_vpc.run.id
}

resource "aws_subnet" "public" {
  count             = 2
  vpc_id            = aws_vpc.run.id
  availability_zone = local.azs[count.index]
  cidr_block        = cidrsubnet(aws_vpc.run.cidr_block, 8, count.index)
}

resource "aws_subnet" "control" {
  count             = 2
  vpc_id            = aws_vpc.run.id
  availability_zone = local.azs[count.index]
  cidr_block        = cidrsubnet(aws_vpc.run.cidr_block, 8, 10 + count.index)
}

resource "aws_subnet" "worker" {
  vpc_id                  = aws_vpc.run.id
  availability_zone       = local.azs[0]
  cidr_block              = cidrsubnet(aws_vpc.run.cidr_block, 8, 20)
  map_public_ip_on_launch = false
}

resource "aws_eip" "nat" {
  domain = "vpc"
}

resource "aws_nat_gateway" "run" {
  allocation_id = aws_eip.nat.id
  subnet_id     = aws_subnet.public[0].id
  depends_on    = [aws_internet_gateway.run]
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.run.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.run.id
  }
}

resource "aws_route_table" "control" {
  vpc_id = aws_vpc.run.id
  route {
    cidr_block     = "0.0.0.0/0"
    nat_gateway_id = aws_nat_gateway.run.id
  }
}

# No default route: the worker reaches only VPC-local targets and the endpoints below.
resource "aws_route_table" "worker" {
  vpc_id = aws_vpc.run.id
}

resource "aws_route_table_association" "public" {
  count          = 2
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

resource "aws_route_table_association" "control" {
  count          = 2
  subnet_id      = aws_subnet.control[count.index].id
  route_table_id = aws_route_table.control.id
}

resource "aws_route_table_association" "worker" {
  subnet_id      = aws_subnet.worker.id
  route_table_id = aws_route_table.worker.id
}

resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.run.id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.worker.id, aws_route_table.control.id]
}

resource "aws_vpc_endpoint" "interface" {
  for_each            = toset(["ssm", "ssmmessages", "ec2messages"])
  vpc_id              = aws_vpc.run.id
  service_name        = "com.amazonaws.${var.region}.${each.key}"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = [aws_subnet.worker.id]
  security_group_ids  = [aws_security_group.endpoints.id]
  private_dns_enabled = true
}
