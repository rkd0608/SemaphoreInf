output "oidc_issuer" {
  description = "SEMA_OIDC_ISSUER, with the trailing slash Auth0 puts in tokens."
  value       = local.issuer
}

output "oidc_client_id" {
  description = "SEMA_OIDC_CLIENT_ID."
  value       = auth0_client.console.client_id
}

output "oidc_client_secret" {
  description = "SEMA_OIDC_CLIENT_SECRET. Inject into the API process; never commit it."
  value       = auth0_client_credentials.console.client_secret
  sensitive   = true
}

output "oidc_connections" {
  description = "SEMA_OIDC_CONNECTIONS: console provider name to Auth0 connection name."
  value       = jsonencode(local.connections)
}

output "custom_domain_verification" {
  description = "DNS record Auth0 needs before the custom domain serves sign-in."
  value       = try(auth0_custom_domain.login[0].verification, null)
}
