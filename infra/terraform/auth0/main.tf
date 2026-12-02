# Semafore sign-in on Auth0: one regular web application for the API's OIDC client, and
# Google, GitHub and email-code connections enabled on it. The API names these connections
# through SEMA_OIDC_CONNECTIONS (see outputs). Provider credentials come from the environment:
# AUTH0_DOMAIN, AUTH0_CLIENT_ID and AUTH0_CLIENT_SECRET of a machine-to-machine management app.
terraform {
  required_version = ">= 1.6"
  required_providers {
    auth0 = {
      source  = "auth0/auth0"
      version = "~> 1.7"
    }
  }
}

provider "auth0" {}

locals {
  callback = "${var.public_origin}/v1/auth/callback"
  issuer   = var.custom_domain == "" ? "https://${var.tenant_domain}/" : "https://${var.custom_domain}/"
  # Console provider name => Auth0 connection name. Only enabled connections are listed.
  connections = merge(
    var.google_client_id == "" ? {} : { google = auth0_connection.google[0].name },
    var.github_client_id == "" ? {} : { github = auth0_connection.github[0].name },
    { email = auth0_connection.email.name },
  )
}

resource "auth0_client" "console" {
  name                = "Semafore"
  description         = "Semafore API and web console sign-in (authorization code with PKCE, email codes)."
  app_type            = "regular_web"
  oidc_conformant     = true
  is_first_party      = true
  callbacks           = [local.callback]
  allowed_logout_urls = [var.public_origin]
  web_origins         = [var.public_origin]
  # The passwordless OTP grant lets the API trade an emailed code for an ID token, so email
  # sign-in happens on the console's own pages and Auth0's login screen is never shown.
  grant_types        = ["authorization_code", "http://auth0.com/oauth/grant-type/passwordless/otp"]
  initiate_login_uri = "${var.public_origin}/login"

  jwt_configuration {
    alg = "RS256"
  }
}

resource "auth0_client_credentials" "console" {
  client_id             = auth0_client.console.id
  authentication_method = "client_secret_post"
}

resource "auth0_connection" "google" {
  count    = var.google_client_id == "" ? 0 : 1
  name     = "google-oauth2"
  strategy = "google-oauth2"
  options {
    client_id     = var.google_client_id
    client_secret = var.google_client_secret
    scopes        = ["email", "profile"]
  }
}

# GitHub must share the user's email; without it Auth0 cannot mark it verified and the API
# refuses the sign-in.
resource "auth0_connection" "github" {
  count    = var.github_client_id == "" ? 0 : 1
  name     = "github"
  strategy = "github"
  options {
    client_id     = var.github_client_id
    client_secret = var.github_client_secret
    scopes        = ["email", "profile"]
  }
}

resource "auth0_connection" "email" {
  name     = "email"
  strategy = "email"
  options {
    name                   = "email"
    from                   = var.email_from
    subject                = "Your Semafore sign-in code"
    syntax                 = "liquid"
    template               = file("${path.module}/templates/email-code.html")
    disable_signup         = false
    brute_force_protection = true
    totp {
      time_step = 300
      length    = 6
    }
  }
}

resource "auth0_connection_clients" "google" {
  count           = length(auth0_connection.google)
  connection_id   = auth0_connection.google[0].id
  enabled_clients = [auth0_client.console.id]
}

resource "auth0_connection_clients" "github" {
  count           = length(auth0_connection.github)
  connection_id   = auth0_connection.github[0].id
  enabled_clients = [auth0_client.console.id]
}

resource "auth0_connection_clients" "email" {
  connection_id   = auth0_connection.email.id
  enabled_clients = [auth0_client.console.id]
}

# Optional branded login host, such as auth.semafore.app. Auth0 returns the CNAME record to add.
resource "auth0_custom_domain" "login" {
  count  = var.custom_domain == "" ? 0 : 1
  domain = var.custom_domain
  type   = "auth0_managed_certs"
}
