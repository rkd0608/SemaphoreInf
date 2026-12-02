# The public DNS zone for semafore.app. The domain is registered at GoDaddy; point its
# nameservers at the four in the `nameservers` output. The zone outlives every test stack.
terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.17.0"
    }
  }
}

provider "aws" {
  region = "us-east-1"
  default_tags {
    tags = { "semafore:component" = "dns" }
  }
}

variable "domain" {
  description = "Apex domain."
  type        = string
  default     = "semafore.app"
}

resource "aws_route53_zone" "public" {
  name    = var.domain
  comment = "Semafore public zone (registrar GoDaddy)"

  lifecycle {
    prevent_destroy = true
  }
}

output "zone_id" {
  value = aws_route53_zone.public.zone_id
}

output "nameservers" {
  description = "Set these as custom nameservers at GoDaddy."
  value       = aws_route53_zone.public.name_servers
}

output "site_bucket" {
  description = "Private bucket that holds the semafore.app landing page."
  value       = aws_s3_bucket.site.bucket
}

output "site_distribution_id" {
  value = aws_cloudfront_distribution.redirect.id
}
