# ADR-118 Platform-run registry with short-lived push credentials

Status: **accepted** by the user 2026-11-28 for Plan 26 J3b. **Built locally** the same day:
the issuers, the credential API, the deploy-time ownership check, the CLI push and the staging
Terraform ([evidence](../verification/plan26-j3b-platform-registry-20261128.md)). Open: the
hosted proof in an approved staging window, the storage cap, and repository deletion with J3c.

## Context

`sema-app deploy` (Plan 26 J3a) builds a project's `Dockerfile` only when the developer names a
registry they own (`--registry`). That is the one step of the five-command journey where a new
developer must set something up outside Semaphore. Reactor builds remotely and Modal needs no
image at all, so neither asks for a registry.

The platform already runs a registry. Staging has a private ECR repository
(`infra/terraform/staging/registry.tf`) that AWS workers pull from with their instance role, and
ADR-112's image mirroring copies an exact digest from it into each placement's registry (Nebius
Container Registry), so a Nebius worker never holds AWS credentials. What is missing is a way for
a **customer** to push into it. Organization deploys today accept only prebuilt public images
(`app deploy --org` refuses `--registry-*`).

AWS facts this design rests on (AWS documentation, read 2026-11-28):

- An ECR authorization token (`GetAuthorizationToken`) is valid for 12 hours and reaches any ECR
  registry the issuing IAM principal can access.
- An `AssumeRole` session lasts from 900 s up to the role's maximum session duration, and role
  chaining limits it to 1 hour. An inline session policy narrows the role's permissions for that
  session.
- Pushing needs `ecr:GetAuthorizationToken` (resource `*`) plus `BatchCheckLayerAvailability`,
  `InitiateLayerUpload`, `UploadLayerPart`, `CompleteLayerUpload` and `PutImage` on the
  repository.
- ECR can create repositories on push from a repository creation template (December 2025).

**Unverified:** whether a token issued from a session shorter than 12 hours stops working when
that session ends. The design assumes the worst case, a token usable for 12 hours, but only for
one repository.

## Decision

1. **One repository per organization app**, named `sema/<org_id>/<app>` in the platform's ECR
   registry, in the control plane's region. Tags are immutable. The API creates the repository on
   the first credential request, with tags, encryption and a lifecycle rule. We do **not** use
   create-on-push, because it would require giving the pusher `ecr:CreateRepository`.

2. **A credential API.**
   `POST /v1/orgs/{org}/apps/{app}/registry-credentials` takes the `deploy:write` permission and
   is audited. It returns
   `{repository, registry, username, password, expires_at}` once, with no caching. The control
   plane does this in three steps:
   - It assumes a dedicated `registry-push` role for 15 minutes (the minimum) with an inline
     session policy. That policy allows only the five push actions plus `BatchGetImage` and
     `GetDownloadUrlForLayer` on that one repository ARN, plus `GetAuthorizationToken`.
   - It calls `GetAuthorizationToken` with that session.
   - It returns the decoded user and password.

   The `expires_at` it reports is the earlier of the token's expiry and the session's.
   Deny-by-default extras: no `DeleteImage`, no `CreateRepository`, no access to another
   repository. The control plane never stores the password.

3. **Tenant isolation at deploy.** Workers can pull every `sema/*` repository, so the control
   plane must refuse any revision whose image is in the platform registry but outside
   `sema/<that org>/`. Otherwise organization B could run organization A's image by digest. This
   check sits beside `resolveOrgImage`. It is a required test, not a review note: a deploy that
   names another organization's repository must fail before any record is written.

4. **The CLI uses it with no flags.** When `sema-app deploy` finds a `Dockerfile` and no
   `--registry` or `SEMA_REGISTRY`, it requests a credential, builds with BuildKit as today, and
   pushes with go-containerregistry using that credential in memory. It **never** writes to
   `~/.docker/config.json`. It then collects the image proof from the same registry and pins the
   digest into `app.json` exactly as J3a does. `--registry` keeps working for developers who want
   their own registry.

5. **Workers and placements are unchanged.** AWS workers pull `sema/*` with their instance role,
   whose pull policy widens from the fixtures repository to the `sema/*` prefix. Nebius workers get
   the image through ADR-112's mirror, which reads the source with the platform's credentials. The
   digest the worker runs is still checked against the revision.

6. **Lifecycle and limits.**
   - **Retention:** images referenced by a non-retired revision are kept. The ADR-112 cleanup job
     deletes images of retired revisions after a retention period. An ECR lifecycle rule only
     expires untagged images older than 7 days; the CLI always tags.
   - **Quota:** the credential API refuses past a per-organization storage cap (summed from
     `DescribeImages`) and a per-app issuance rate.
     Built 2026-11-29: default 100 GiB (user decision), per-organization override through
     `PUT /v1/operator/orgs/{org}/registry-limit`, summed per known app repository so the API
     role needs only `ecr:DescribeImages` on the platform repositories; an unreadable usage
     refuses (503). ECR's per-image sizes count shared layers per image, so the sum can only
     overstate. The local test registry has no cap. It is a soft cap: it is checked when a credential is issued, so pushes
     with credentials already out (15 minutes each) can pass it; a hard bound needs a
     limit on outstanding credentials or a registry-side backstop.
   - **Retirement:** app delete (J3c) and organization archive delete the repositories after
     drain and retention.

7. **Local stack.** The Plan 20 local stack keeps its authenticated local OCI registry, and an
   issuer behind the same API returns that registry's test credential. That proves the CLI and
   API path, but **not** per-repository scoping, which only the ECR issuer provides. The issuer is
   an interface (`RegistryCredentialIssuer`) with ECR and local implementations, so a later
   token-auth registry (the OCI distribution token protocol, signed by the API) can add scoping
   off AWS without changing the CLI.

## Alternatives considered

- **A platform-run OCI registry with its own token server**, such as CNCF distribution on S3. It
  gives full control of token lifetime and works the same on every cloud, but it is one more
  stateful service to run and secure. It's kept as the off-AWS path behind the issuer interface.
- **Upload an image tarball through the API**, which then pushes it. This needs no registry
  credential on the developer's machine, but it double-handles multi-GB images through the
  control plane and repeats the artifact upload path for layers that registries already
  deduplicate.
- **Remote builds (Plan 18 BUILD-01).** Later. A remote builder would use this same per-app
  repository and credential, so this ADR is a step toward it, not a detour.

## Consequences

- The five-command journey needs no registry setup: `deploy` builds and pushes into Semaphore.
- **New AWS surface:**
  - one IAM role (`registry-push`) that the API role can assume;
  - ECR repositories created by the API;
  - a widened worker pull policy.

  All of it is defined in Terraform in the staging root.
- **Blast radius of a leaked credential:** push to one app's repository for up to 12 hours (worst
  case, unverified). Immutable tags and digest pinning mean a revision already deployed cannot be
  changed by it.
- **Storage cost** grows with pushed images. The quota and retention rules bound it. Prices must
  be checked against the AWS price list at freeze time.

## Verification plan

- **Unit and PostgreSQL:**
  - permission and audit checks on the credential API;
  - refusal of another organization's repository at deploy (the isolation test);
  - quota and rate refusals;
  - the CLI never writing Docker config;
  - the local issuer end to end in the local stack (a real push, deploy and live session).
- **Staging, approved window:**
  - a credential pushes to its own repository and is refused by another app's repository and by
    `DeleteImage`;
  - measure whether the token outlives its 15-minute session (resolving the unverified point);
  - a worker pulls the pushed digest and serves a session;
  - a Nebius placement receives it through the mirror;
  - teardown deletes the run's repositories.
