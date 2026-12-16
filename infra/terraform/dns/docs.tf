# docs.semafore.app serves the docs site (docs-site/, static HTML and a Pagefind search index)
# from its own private bucket behind its own CloudFront distribution. Nothing here touches the
# landing page's bucket, certificate or distribution (site.tf), so a docs change cannot affect
# semafore.app or get.semafore.app. Publish with deploy-docs.sh.
locals {
  docs_host = "docs.${var.domain}"
}

resource "aws_s3_bucket" "docs" {
  bucket = "semafore-docs-${data.aws_caller_identity.current.account_id}"
}

resource "aws_s3_bucket_public_access_block" "docs" {
  bucket                  = aws_s3_bucket.docs.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "docs" {
  bucket = aws_s3_bucket.docs.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "docs" {
  bucket = aws_s3_bucket.docs.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_cloudfront_origin_access_control" "docs" {
  name                              = "semafore-docs"
  origin_access_control_origin_type = "s3"
  signing_behavior                  = "always"
  signing_protocol                  = "sigv4"
}

# Only the docs distribution may read the bucket. ListBucket lets S3 answer 404, not 403, for
# a missing page, so CloudFront can serve the site's own 404 page.
resource "aws_s3_bucket_policy" "docs" {
  bucket = aws_s3_bucket.docs.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "CloudFrontRead"
      Effect    = "Allow"
      Principal = { Service = "cloudfront.amazonaws.com" }
      Action    = ["s3:GetObject", "s3:ListBucket"]
      Resource  = [aws_s3_bucket.docs.arn, "${aws_s3_bucket.docs.arn}/*"]
      Condition = { StringEquals = { "AWS:SourceArn" = aws_cloudfront_distribution.docs.arn } }
    }]
  })
}

# The landing page's headers, with two differences the docs need: syntax highlighting colours
# code with inline style attributes, and search runs Pagefind's WebAssembly. Inline scripts
# stay blocked, and the pages make no request to another origin.
resource "aws_cloudfront_response_headers_policy" "docs" {
  name = "semafore-docs-security"
  security_headers_config {
    content_security_policy {
      content_security_policy = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
      override                = true
    }
    content_type_options {
      override = true
    }
    frame_options {
      frame_option = "DENY"
      override     = true
    }
    referrer_policy {
      referrer_policy = "no-referrer"
      override        = true
    }
    strict_transport_security {
      access_control_max_age_sec = 31536000
      include_subdomains         = false
      override                   = true
    }
  }
}

resource "aws_acm_certificate" "docs" {
  domain_name       = local.docs_host
  validation_method = "DNS"
  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_route53_record" "docs_validation" {
  for_each = {
    for o in aws_acm_certificate.docs.domain_validation_options : o.domain_name => o
  }
  zone_id = aws_route53_zone.public.zone_id
  name    = each.value.resource_record_name
  type    = each.value.resource_record_type
  records = [each.value.resource_record_value]
  ttl     = 300
}

resource "aws_acm_certificate_validation" "docs" {
  certificate_arn         = aws_acm_certificate.docs.arn
  validation_record_fqdns = [for r in aws_route53_record.docs_validation : r.fqdn]
}

# The site is built as one file per page (/cli is cli.html). Clean URLs map to those files;
# a trailing slash redirects to the URL without it.
resource "aws_cloudfront_function" "docs" {
  name    = "semafore-docs-routing"
  runtime = "cloudfront-js-2.0"
  publish = true
  code    = <<-JS
    function handler(event) {
      var r = event.request, uri = r.uri;
      if (uri === "/") { r.uri = "/index.html"; return r; }
      if (uri.length > 1 && uri.charAt(uri.length - 1) === "/") {
        return { statusCode: 301, statusDescription: "Moved Permanently", headers: { location: { value: uri.slice(0, -1) } } };
      }
      if (uri.split("/").pop().indexOf(".") === -1) r.uri = uri + ".html";
      return r;
    }
  JS
}

resource "aws_cloudfront_distribution" "docs" {
  enabled             = true
  aliases             = [local.docs_host]
  comment             = "Docs for ${var.domain}"
  price_class         = "PriceClass_100"
  is_ipv6_enabled     = true
  http_version        = "http2and3"
  default_root_object = "index.html"

  origin {
    domain_name              = aws_s3_bucket.docs.bucket_regional_domain_name
    origin_id                = "docs"
    origin_access_control_id = aws_cloudfront_origin_access_control.docs.id
  }

  default_cache_behavior {
    target_origin_id           = "docs"
    viewer_protocol_policy     = "redirect-to-https"
    allowed_methods            = ["GET", "HEAD"]
    cached_methods             = ["GET", "HEAD"]
    compress                   = true
    cache_policy_id            = "658327ea-f89d-4fab-a63d-7e88639e58f6" # Managed-CachingOptimized: honours each object's Cache-Control
    response_headers_policy_id = aws_cloudfront_response_headers_policy.docs.id
    function_association {
      event_type   = "viewer-request"
      function_arn = aws_cloudfront_function.docs.arn
    }
  }

  custom_error_response {
    error_code            = 404
    response_code         = 404
    response_page_path    = "/404.html"
    error_caching_min_ttl = 60
  }

  restrictions {
    geo_restriction {
      restriction_type = "none"
    }
  }

  viewer_certificate {
    acm_certificate_arn      = aws_acm_certificate_validation.docs.certificate_arn
    ssl_support_method       = "sni-only"
    minimum_protocol_version = "TLSv1.2_2021"
  }
}

resource "aws_route53_record" "docs" {
  for_each = toset(["A", "AAAA"])
  zone_id  = aws_route53_zone.public.zone_id
  name     = local.docs_host
  type     = each.key
  alias {
    name                   = aws_cloudfront_distribution.docs.domain_name
    zone_id                = aws_cloudfront_distribution.docs.hosted_zone_id
    evaluate_target_health = false
  }
}

output "docs_bucket" {
  description = "Private bucket that holds docs.semafore.app."
  value       = aws_s3_bucket.docs.bucket
}

output "docs_distribution_id" {
  value = aws_cloudfront_distribution.docs.id
}
