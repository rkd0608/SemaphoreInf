# Semafore sign-in on Auth0

This module sets up hosted sign-in for the console at `https://console.semafore.app`. Semafore uses three hosts: `semafore.app` for the landing page, `console.semafore.app` for sign-in and the console, and `api.semafore.app` for the CLI and API. One server process serves `console.` and `api.`.

- One **Regular Web Application**, used as the API's OIDC client. It uses the authorization code flow with PKCE S256 for Google and GitHub, and the **Passwordless OTP** grant for email codes. Its callback is `https://console.semafore.app/v1/auth/callback`.
- A **Google** connection (`google-oauth2`) and a **GitHub** connection (`github`). Each is created only when its OAuth client ID is set.
- A **passwordless email** connection (`email`) that sends a 6-digit code, valid for 5 minutes.
- An optional **custom domain** such as `auth.semafore.app`.

Nothing in this directory has been applied. Creating Auth0 resources, OAuth apps or a custom domain needs the owner's go-ahead.

## How sign-in works

Auth0 stays underneath: people only ever see Semafore's pages, and Google's or GitHub's consent screen.

1. The console's `/login` and `/signup` pages ask `GET /v1/auth/providers`. That endpoint lists the keys of `SEMA_OIDC_CONNECTIONS` and nothing else; no secrets. With an `email` key it also answers `emailCode: true`.
2. **Google and GitHub.** Each button links to `/v1/auth/login?provider=<key>[&intent=signup]`. The API redirects to Auth0 with `connection=<name>`, and Auth0 forwards straight to Google or GitHub without showing its own screen. They come back through `/v1/auth/callback`, where the API checks the ID token, requires `email_verified`, sets `__Host-sema-session` and returns to the console.
3. **Email codes.** The console posts the address to `POST /v1/auth/email/start`; the API calls Auth0's `/passwordless/start` with the client secret, and Auth0 emails a 6-digit code. The person types it on the console's own "Enter the code" page, which posts to `POST /v1/auth/email/verify`. The API trades the code at Auth0's token endpoint (Passwordless OTP grant), checks the ID token the same way as step 2, and sets the session cookie. Both endpoints require the console's `Origin`, and the API limits each address to 3 codes and 6 guesses per 10 minutes and each client address to 30 calls, on top of Auth0's own limits.
4. A new address is a sign-up: Auth0 creates the user on the first verified code. With `SEMA_OIDC_OPEN_SIGNUP=true` that person can then create an organization.

If `SEMA_OIDC_CONNECTIONS` is unset, the console shows a single "Continue to sign in" button, which opens Auth0's own login page. That is a fallback only.

### Existing tenant, set up by hand

If the tenant was made in the Auth0 dashboard rather than this module, set the same things there:

- Applications → the Semafore app → Advanced Settings → Grant Types: tick **Authorization Code** and **Passwordless OTP**.
- Authentication → Passwordless → **Email**: on, code length 6, and the Semafore app enabled under Applications.
- Authentication → Social → **google-oauth2** and **github**: the Semafore app enabled.

## Apply

```bash
export AUTH0_DOMAIN=<tenant>.us.auth0.com AUTH0_CLIENT_ID=… AUTH0_CLIENT_SECRET=…   # M2M management app
export TF_VAR_tenant_domain=$AUTH0_DOMAIN
export TF_VAR_google_client_id=… TF_VAR_google_client_secret=…
export TF_VAR_github_client_id=… TF_VAR_github_client_secret=…
terraform init && terraform plan && terraform apply
```

Then start the API with these values. Inject the secret into the process only; never commit it.

| Variable | Source |
| --- | --- |
| `SEMA_OIDC_ISSUER` | `terraform output -raw oidc_issuer` (keep the trailing slash) |
| `SEMA_OIDC_CLIENT_ID` | `terraform output -raw oidc_client_id` |
| `SEMA_OIDC_CLIENT_SECRET` | `terraform output -raw oidc_client_secret` |
| `SEMA_OIDC_CONNECTIONS` | `terraform output -raw oidc_connections`, for example `{"email":"email","github":"github","google":"google-oauth2"}` |
| `SEMA_OIDC_OPEN_SIGNUP` | `true` lets anyone who signs up create an organization; unset keeps it to `SEMA_OIDC_PILOT_SUBJECTS` |
| `SEMA_PUBLIC_ORIGIN` | `https://console.semafore.app` (the browser origin: sign-in, cookie, callback) |
| `SEMA_API_ORIGIN` | `https://api.semafore.app` (console pages and browser sign-in on this host redirect to the console) |

For staging, put `oidc_connections` (a JSON object) in the freeze config. The staging boot passes it to the API as `SEMA_OIDC_CONNECTIONS`, and the bootstrap checks it there.

## Things to get right

- **Google OAuth client**: authorized redirect URI `https://<auth host>/login/callback`, where the auth host is the tenant or the custom domain.
- **GitHub OAuth app**: callback URL is the same `/login/callback`. The connection requests the user's email. Without a verified email the API refuses the sign-in.
- **Email codes** need a custom email provider in Auth0, such as SES, Postmark or SendGrid, with `semafore.app` verified for the `email_from` sender. Auth0's built-in test provider is rate limited and not meant for production.
- **Issuer**: tokens carry `https://<host>/` with a trailing slash. `SEMA_OIDC_ISSUER` must match it exactly.
- **Custom domain**: add the CNAME from `custom_domain_verification`, wait for verification, then switch `SEMA_OIDC_ISSUER` to the custom domain.
- **Who can create an organization**: only subjects in `SEMA_OIDC_PILOT_SUBJECTS` can. Anyone else who signs up can sign in and join by invitation, but gets *forbidden* when creating an organization. Open self-serve sign-up is a separate product decision.
- **Sign-out** clears the Semafore session. The Auth0 session stays, so the next sign-in may skip the Auth0 prompt.
