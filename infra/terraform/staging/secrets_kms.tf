# Organization secret versions are sealed with envelope encryption under this key (Plan 18
# CORE-02e). The API asks for one data key per secret version, bound to the version's identity
# in the KMS encryption context, and stores only the wrapped key. Only the API role may use the
# key, and only for requests that carry all four identity keys and no others.

locals {
  org_secret_context_keys = ["sema:organization", "sema:app", "sema:secret", "sema:version"]
}

resource "aws_kms_key" "org_secrets" {
  description             = "${var.run_id} organization secret versions (CORE-02e)"
  key_usage               = "ENCRYPT_DECRYPT"
  enable_key_rotation     = true
  deletion_window_in_days = 7
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "AccountAdministration"
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::${var.account_id}:root" }
      Action    = "kms:*"
      Resource  = "*"
      }, {
      Sid       = "ApiSealsAndOpensSecretVersions"
      Effect    = "Allow"
      Principal = { AWS = aws_iam_role.service["api"].arn }
      Action    = ["kms:GenerateDataKey", "kms:Decrypt"]
      Resource  = "*"
      Condition = {
        # Every key in the request's context must be one of ours...
        "ForAllValues:StringEquals" = { "kms:EncryptionContextKeys" = local.org_secret_context_keys }
        # ...and the context must not be empty (ForAllValues alone allows an empty set).
        Null = {
          "kms:EncryptionContext:sema:organization" = "false"
          "kms:EncryptionContext:sema:app"          = "false"
          "kms:EncryptionContext:sema:secret"       = "false"
          "kms:EncryptionContext:sema:version"      = "false"
        }
      }
    }]
  })
}

output "org_secret_kms_key_arn" {
  description = "Canonical ARN of the organization secret key (SEMA_APP_ORG_SECRET_KMS_KEY_ARN)."
  value       = aws_kms_key.org_secrets.arn
}
