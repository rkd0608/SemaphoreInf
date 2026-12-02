# semafore.app serves the landing page on its own, from a private S3 bucket behind CloudFront,
# so it stays up whether or not a console/API stack is running. The files are the console build
# (which shows only the landing page on this host; publish with deploy-site.sh). www redirects
# to the bare domain and /v1 goes to the console host, so no API call or session ever happens
# on semafore.app. get.semafore.app serves the CLI installer and releases from the bucket's
# get/ prefix (publish with publish-cli.sh). CloudFront terminates TLS with an ACM certificate
# (us-east-1).
variable "console_host" {
  description = "Host that serves sign-in, the console and the API's browser routes."
  type        = string
  default     = "console.semafore.app"
}

data "aws_caller_identity" "current" {}

locals {
  get_host       = "get.${var.domain}"
  redirect_hosts = [var.domain, "www.${var.domain}", local.get_host]
}

resource "aws_s3_bucket" "site" {
  bucket = "semafore-site-${data.aws_caller_identity.current.account_id}"
}

resource "aws_s3_bucket_public_access_block" "site" {
  bucket                  = aws_s3_bucket.site.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "site" {
  bucket = aws_s3_bucket.site.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "site" {
  bucket = aws_s3_bucket.site.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_cloudfront_origin_access_control" "site" {
  name                              = "semafore-site"
  origin_access_control_origin_type = "s3"
  signing_behavior                  = "always"
  signing_protocol                  = "sigv4"
}

# Only this distribution may read the bucket.
resource "aws_s3_bucket_policy" "site" {
  bucket = aws_s3_bucket.site.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "CloudFrontRead"
      Effect    = "Allow"
      Principal = { Service = "cloudfront.amazonaws.com" }
      Action    = "s3:GetObject"
      Resource  = "${aws_s3_bucket.site.arn}/*"
      Condition = { StringEquals = { "AWS:SourceArn" = aws_cloudfront_distribution.redirect.arn } }
    }]
  })
}

# The console's own security headers (pkg/webconsole), served with every landing page response.
resource "aws_cloudfront_response_headers_policy" "site" {
  name = "semafore-site-security"
  security_headers_config {
    content_security_policy {
      content_security_policy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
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

resource "aws_acm_certificate" "redirect" {
  domain_name               = var.domain
  subject_alternative_names = ["www.${var.domain}", local.get_host]
  validation_method         = "DNS"
  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_route53_record" "redirect_validation" {
  for_each = {
    for o in aws_acm_certificate.redirect.domain_validation_options : o.domain_name => o
  }
  zone_id = aws_route53_zone.public.zone_id
  name    = each.value.resource_record_name
  type    = each.value.resource_record_type
  records = [each.value.resource_record_value]
  ttl     = 300
}

resource "aws_acm_certificate_validation" "redirect" {
  certificate_arn         = aws_acm_certificate.redirect.arn
  validation_record_fqdns = [for r in aws_route53_record.redirect_validation : r.fqdn]
}

resource "aws_cloudfront_function" "redirect" {
  name    = "semafore-site-routing"
  runtime = "cloudfront-js-2.0"
  publish = true
  code    = <<-JS
    function query(r) {
      var q = [];
      for (var k in r.querystring) {
        var v = r.querystring[k];
        q.push(v.multiValue ? v.multiValue.map(function (m) { return k + "=" + m.value; }).join("&") : k + "=" + v.value);
      }
      return q.length ? "?" + q.join("&") : "";
    }
    function moved(code, location) {
      return { statusCode: code, statusDescription: code === 301 ? "Moved Permanently" : "Permanent Redirect", headers: { location: { value: location } } };
    }
    function handler(event) {
      var r = event.request, host = r.headers.host ? r.headers.host.value : "";
      // The installer host serves only stored files: /install, /latest and /<version>/...
      if (host === "${local.get_host}") {
        if (r.uri === "/") return { statusCode: 302, statusDescription: "Found", headers: { location: { value: "https://${var.domain}/" } } };
        r.uri = "/get" + r.uri;
        return r;
      }
      if (host === "www.${var.domain}") return moved(301, "https://${var.domain}" + r.uri + query(r));
      if (r.uri === "/v1" || r.uri.indexOf("/v1/") === 0) return moved(308, "https://${var.console_host}" + r.uri + query(r));
      // Client routes are the single page; files (with an extension) are served as stored.
      if (r.uri.split("/").pop().indexOf(".") === -1) r.uri = "/index.html";
      return r;
    }
  JS
}

resource "aws_cloudfront_distribution" "redirect" {
  enabled         = true
  aliases         = local.redirect_hosts
  comment         = "Landing page for ${var.domain}"
  price_class     = "PriceClass_100"
  is_ipv6_enabled = true

  origin {
    domain_name              = aws_s3_bucket.site.bucket_regional_domain_name
    origin_id                = "site"
    origin_access_control_id = aws_cloudfront_origin_access_control.site.id
  }

  default_cache_behavior {
    target_origin_id           = "site"
    viewer_protocol_policy     = "redirect-to-https"
    allowed_methods            = ["GET", "HEAD"]
    cached_methods             = ["GET", "HEAD"]
    compress                   = true
    cache_policy_id            = "658327ea-f89d-4fab-a63d-7e88639e58f6" # Managed-CachingOptimized: honours each object's Cache-Control
    response_headers_policy_id = aws_cloudfront_response_headers_policy.site.id
    function_association {
      event_type   = "viewer-request"
      function_arn = aws_cloudfront_function.redirect.arn
    }
  }

  restrictions {
    geo_restriction {
      restriction_type = "none"
    }
  }

  viewer_certificate {
    acm_certificate_arn      = aws_acm_certificate_validation.redirect.certificate_arn
    ssl_support_method       = "sni-only"
    minimum_protocol_version = "TLSv1.2_2021"
  }
}

resource "aws_route53_record" "redirect" {
  for_each = toset(flatten([for h in local.redirect_hosts : [for t in ["A", "AAAA"] : "${h}|${t}"]]))
  zone_id  = aws_route53_zone.public.zone_id
  name     = split("|", each.key)[0]
  type     = split("|", each.key)[1]
  alias {
    name                   = aws_cloudfront_distribution.redirect.domain_name
    zone_id                = aws_cloudfront_distribution.redirect.hosted_zone_id
    evaluate_target_health = false
  }
}
