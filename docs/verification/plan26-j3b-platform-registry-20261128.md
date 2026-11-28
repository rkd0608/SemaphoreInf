# Plan 26 J3b: platform-run registry with short-lived push credentials, local, 2026-11-28

Local build only. No AWS call, staging window or new authorization. It implements
[ADR-118](../adr/0118-platform-registry-push.md), which the user accepted on 2026-11-28. It
completes the "no registry setup" step of [Plan 26](../plan/26-developer-journey.md).

## What was built

- **`pkg/appregistry`**
  - `Layout` names the platform registry and prefix and builds `<prefix>/<org>/<app>`.
  - `Layout.CheckOwner` refuses an image in the platform registry outside the deploying
    organization's repositories. It compares the host case-insensitively and with `:443`
    removed, so `HOST:443/...` cannot get past it. Images in any other registry pass.
  - `ECRIssuer` handles the first request for an app as follows:
    - It creates the app's repository: immutable tags, scan on push, AES-256 encryption, tags,
      and a 7-day expiry for untagged images. An existing repository is left unchanged.
    - It assumes the push role for 900 s with an inline session policy. The policy allows the
      five push actions plus the two read actions on that one repository ARN, plus
      `GetAuthorizationToken`.
    - It requests the ECR token with that scoped session and reports the earlier of the token's
      and the session's expiry.
  - `StaticIssuer` returns the local stack's fixed login, and only for a loopback registry.
- **Directory: `AuthorizeRegistryPush`.** It requires `deploy:write`, audits each issuance as
  `registry.push_credential`, and allows 10 per app per minute. The app does not have to exist
  yet, because the first deploy pushes before the app is created.
- **API**
  - `POST /v1/orgs/{org}/apps/{app}/registry-credentials`: no caching, and 429 past the rate.
    An issuer failure is logged on the server, and the client gets a generic 502.
  - Organization deploy and stage refuse with 403 an image in another organization's platform
    repository (`parseOrgDeployment`).
  - `sema-app api` reads `SEMA_PLATFORM_REGISTRY` and `_PREFIX`. It then takes either
    `SEMA_REGISTRY_PUSH_ROLE_ARN` with `SEMA_REGISTRY_*` AWS credentials (ECR), or a loopback
    registry login (local).
- **CLI**
  - In a project with a `Dockerfile`, `sema-app deploy` builds by default. With no `--registry`
    it asks for a push credential, pushes with it in memory (`authn.FromConfig`, never Docker's
    configuration), collects the image proof from the same registry, and pins the digest into
    `app.json`.
  - `--registry` still publishes to the developer's own registry.
  - `--no-build` deploys `app.json`'s image as is.
  - A Semaphore without a platform registry gets a message naming both of those flags.
- **Staging Terraform (`infra/terraform/staging/registry_push.tf`)**
  - A `registry-push` role that the API role can assume, with a ceiling policy over
    `repository/<run>-sema/*`.
  - API permission to assume it and to create, tag and set lifecycle rules on repositories under
    the prefix.
  - Worker and controller pull permission on the prefix.
  - An output naming the registry, prefix and role.

## Evidence

| Check | Result |
| --- | --- |
| `pkg/appregistry` (`-race`): layout names and refusals; owner check (11 cases, including another org, an org-ID prefix, the org root, a non-prefix platform repo, upper-case host and `:443`); static issuer and its loopback-only rule; ECR issuer session policy (only the 8 expected actions, push actions limited to the one repository ARN), 900 s session, session name length, token requested with the scoped session, earlier expiry reported, repository created immutable with a lifecycle rule, existing repository left untouched, AssumeRole failure surfaced, non-ECR hosts refused | pass |
| `TestPgRegistryPushAuthorization` (PostgreSQL 17.6): owner and `deploy:write` key allowed; outsider `ErrNotFound`; usage-only key `ErrForbidden`; invalid app refused; exactly the successful issuances audited; the 11th request in a minute refused for that app only | pass |
| `TestPgRegistryPushCredentialAndOwnership` (HTTP API on PostgreSQL): credential for `sema/<org>/my-app` with `Cache-Control: no-store`; outsider 404; read-only key 403; deploying another organization's platform image 403 with an explanation; the organization's own platform image and a public image deploy | pass |
| `TestPgDockerDeployBuildsIntoThePlatformRegistry` (real BuildKit, PostgreSQL, a password-protected in-process OCI registry): `sema-app deploy` with no flags got a credential, built `FROM scratch` for linux/amd64, pushed with the credential, pinned `<registry>/sema/<org>/built-echo@sha256:…` into `app.json`, saved the proof, and the API resolved that exact reference; `~/.docker/config.json` unchanged; the password never printed | pass |
| Deploy flow tests (13): default platform-registry build, own registry without a credential, `--no-build`, missing platform registry guidance, plus the J3a cases | pass |
| `TestRegistryPushConfig`: off when unset, local and ECR issuers chosen correctly, five misconfigurations refused without echoing a credential | pass |
| `go test -race ./cmd/sema-app ./pkg/appapi ./pkg/appregistry ./pkg/directory/appdir` | pass (127.1 s, 5.4 s, cached, 4.5 s) |
| `terraform validate` and `terraform test` (staging root, offline mocks) | valid; 7 passed, 0 failed |

## Dependency change

Adding `github.com/aws/aws-sdk-go-v2/service/sts v1.53.2` raised these modules by patch releases:
- `aws-sdk-go-v2` v1.48.0 → v1.48.2
- `smithy-go` v1.28.9 → v1.28.11
- the SDK's internal `configsources`, `endpoints/v2`, `v4a`, `accept-encoding` and `presigned-url`

The full suites above pass on the new versions.

## Limits and open items

- **No AWS run.** The ECR issuer is tested against fakes of STS and ECR. These need the approved
  staging window:
  - a real scoped push;
  - refusal by another repository and by `DeleteImage`;
  - whether a token outlives its 900 s session (ADR-118's unverified point);
  - a worker pulling the image and serving;
  - the Nebius mirror.
- **Not built yet:**
  - the per-organization storage cap (ADR-118 §6);
  - deleting repositories on app delete or organization archive, which waits for J3c;
  - teardown of API-created repositories by prefix in the staging teardown, needed before J8;
  - the staging API runtime parameters (`SEMA_PLATFORM_REGISTRY`, role ARN), which the run
    launcher must set at J8.
- **The local issuer cannot scope** a credential to one repository. Only ECR proves that.
- **Starter projects** now build their `Dockerfile` on deploy, but the starter's `app.json` still
  runs an inline `python -c` command that overrides the image's `CMD`. J4 must make the starter
  run `/app/server.py` from the image, so that editing `server.py` changes what deploys.
