variable "tenant_domain" {
  description = "Auth0 tenant host, for example semafore.us.auth0.com. Used for the issuer without a custom domain."
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9.-]+\\.auth0\\.com$", var.tenant_domain))
    error_message = "tenant_domain must be an auth0.com tenant host without scheme or slash."
  }
}

variable "public_origin" {
  description = "Origin that serves the console and API."
  type        = string
  default     = "https://console.semafore.app"
  validation {
    condition     = can(regex("^https://[a-z0-9.-]+$", var.public_origin))
    error_message = "public_origin must be an https origin without a path or trailing slash."
  }
}

variable "custom_domain" {
  description = "Optional Auth0 custom domain, for example auth.semafore.app. Empty uses the tenant host."
  type        = string
  default     = ""
}

variable "email_from" {
  description = "Sender for email sign-in codes. Needs a verified custom email provider in Auth0."
  type        = string
  default     = "Semafore <no-reply@semafore.app>"
}

variable "google_client_id" {
  description = "Google OAuth client ID. Empty leaves the Google connection out."
  type        = string
  default     = ""
}

variable "google_client_secret" {
  type      = string
  default   = ""
  sensitive = true
}

variable "github_client_id" {
  description = "GitHub OAuth app client ID. Empty leaves the GitHub connection out."
  type        = string
  default     = ""
}

variable "github_client_secret" {
  type      = string
  default   = ""
  sensitive = true
}
