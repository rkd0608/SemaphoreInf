# ADR-119 KMS envelope encryption for organization secret versions

Status: **accepted** 2026-11-29 by the user (proposed the same day for Plan 26 M3 / Plan 18
CORE-02e). **Built locally** the same day
([evidence](../verification/plan26-m3-kms-secrets-20261129.md)). A hosted proof in an approved
staging window is still required before any customer secret is stored with it.

## Context

Organization secret versions (API keys and tokens an app reads at start) are sealed with
AES-256-GCM under one static operator key, `SEMA_APP_ORG_SECRET_KEY`, bound to the version's
identity (organization, app, secret name, version). Delivery to a prepared worker opens them in
the control plane and mounts them in a per-container read-only tmpfs.

One static key in the API's environment means anyone who reads that environment, or a copy of
it, can open every organization's secrets offline, there is no audit trail of who opened what,
and rotating it means rewriting every stored version. Plan 18 CORE-02e requires KMS-backed,
organization- and app-bound versions before customer code with secrets runs (M3).

## Decision

1. **Envelope encryption, one data key per version.** On create, the API calls KMS
   `GenerateDataKey` (AES-256) for the run's key, seals the value with the data key exactly as
   before (AES-GCM with the identity as associated data), stores
   `SMK1 | length | wrapped data key | nonce | ciphertext`, and clears the plaintext key. On
   delivery it calls `Decrypt` on the wrapped key and opens the value.
2. **The identity is the KMS encryption context:** `sema:organization`, `sema:app`,
   `sema:secret`, `sema:version`. KMS refuses a `Decrypt` under any other identity, CloudTrail
   records the identity of every open, and key policy can condition on it.
3. **A canonical key ARN, never an alias,** so repointing an alias cannot redirect decryption.
   `SEMA_APP_ORG_SECRET_KMS_KEY_ARN` selects it; `SEMA_SECRET_KMS_CREDENTIALS` (keys or
   instance-role) supplies credentials, as for the platform's other AWS roles.
4. **Key policy:** only the API role may call `GenerateDataKey` and `Decrypt`, and only with all
   four context keys present and no others. Automatic yearly rotation is on (old versions keep
   opening; KMS keeps prior key material).
5. **Migration without rewriting:** versions sealed before KMS keep opening with the static key,
   which stays configured only as the legacy reader. New versions always use KMS. A version is
   never re-sealed in place.
6. **The local-only organization path** (`SEMA_APP_LOCAL_ORG_SECRET_KEY`, loopback) keeps the
   static key: it never holds customer secrets.

## Consequences

- An open needs the API role and leaves an audit record; a leaked database or environment alone
  no longer opens new versions.
- Each create and each delivery costs one KMS call (single attempt, no SDK retry, like the
  checkpoint envelope in ADR-023). A KMS outage blocks new secret versions and starts of apps
  that have secrets; serving existing sessions is unaffected.
- The static key remains a risk for versions created before KMS until they are replaced by new
  versions. Retiring it (re-creating old versions, then removing the key) is a later step.
- Not covered: per-organization keys (one key per run today; the context binds each version),
  KMS custody of the ingress CA key, explicit environment delivery (CORE-02e's other option).
