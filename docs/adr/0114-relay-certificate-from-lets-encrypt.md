# ADR-114 Staging TURN relay certificate from Let's Encrypt

Status: accepted 2026-11-21 (user direction, after an unexpected ACM charge).

## Context

The staging TURN relay serves TURN-over-TLS on its own EC2 host (per-session UDP ports rule out a
load-balancer listener), so its certificate and key must be on the host. The `staging-turn`
module requested a new **exportable** ACM public certificate (`options.export = "ENABLED"`) for
every staging window. Exportable certificates are charged per issuance and renewal, unlike
ordinary ACM certificates; nine W0 windows on 2026-11-16/17 coincide with about $97 of ACM
charges reported by the user (the bill itself was not read: AWS sign-in had expired).

## Decision

- The relay obtains its certificate at boot from Let's Encrypt with a DNS-01 challenge:
  `sema-app acme-certificate` (pkg/acmecert, golang.org/x/crypto/acme) writes the challenge TXT
  record through the AWS CLI already on the relay, waits for Route 53 to serve it, removes it
  as soon as the name is proven, and writes the chain and key with mode 0600. The bootstrap
  still checks the chain against the system roots, the hostname and the key match.
- The relay's role may change only `_acme-challenge.<hostname>` TXT records in the run's zone
  (Route 53 normalized-name and record-type conditions) and read change status; the ACM export
  permission is gone.
- The relay hostname is per run (`<run_id>.<turn_hostname>`), so each window's certificate is a
  new name and stays clear of Let's Encrypt's five-duplicates-a-week limit.
- The API's load-balancer certificates stay ordinary (free) ACM certificates.

## Consequences

- No per-run certificate charge. Each window needs outbound HTTPS from the relay to Let's
  Encrypt (the relay already allows 443 out) and a successful public DNS check.
- The first live run exercises the real ACME exchange; locally it is covered by a fake ACME
  client, a fake `aws` CLI and the offline Terraform tests.
- Existing exportable certificates from earlier windows should be confirmed deleted once AWS
  sign-in works (an undeleted one would renew and be charged again).
