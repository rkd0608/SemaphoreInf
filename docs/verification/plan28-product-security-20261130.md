# Plan 28 local product and security rehearsal

2026-11-30 ET. Run `GMQxot` passed all eight local `P28-PRODUCT` checks and
all three local `P28-SEC` checks. All 904 source identities matched at completion.
The disposable PostgreSQL database stopped, the Docker container inventory for
the quickstart matched its initial inventory, and the local job settled.

| Scope | Verified behavior |
| --- | --- |
| CLI | The installed CLI ran the Docker starter, built and pushed to a password-protected local registry, deployed and saved completed timing phases through readiness, connected through the gateway, showed status and usage, followed logs, minted a session grant and deleted the app. A stand-in worker served the deployed slot. |
| Import commands | The installed CLI inspected a queued job and cancelled it. The fixture forwarded both operations to its durable PostgreSQL store and checked the persisted state. A separate deploy-flow test verified source selection for pinned public weights without local files. |
| Console | All 13 Console runner tests passed with simulated WebSocket, HTTP stream and WebRTC responses. |
| Organization and app lifecycle | PostgreSQL fixtures verified try-key scope, TTL, expiry and creator-only revocation, registry ownership and cap policy, deletion and repository retirement, organization archive and name reuse. The registry issuer and storage usage were simulated where required. |
| Security | The local KMS fixture exercised context checks and foreign-identity refusal. Loopback worker links exercised mutual TLS identity, discovery, epoch rejection and rotation. |

Browser sign-in and organization selection used the documented CI environment
path. Independent onboarding, the hosted Console, live KMS, and the hosted
worker network and egress checks remain open. All 13 hosted campaign verdicts
are blocked in the draft.

The earlier run `CvfeBj` caught missing import commands in the command inventory
and a second starter deployment triggered by the optional public-weights example.
Run `Z2dWMx` reached the newly covered status step and caught a missing `ok`
field in the fixture response envelope. Both runs settled after cleanup. Run
`GMQxot` confirmed the corrected fixture and verified the starter timing report.

The retained report is `/private/tmp/p28-product-01a22df4-b/campaign-report.json`,
SHA-256 `8163ce3bf31bb174978c3b020f5a242b1e56badb9a432abb73eef1ad0dea7982`.
It binds the draft, raw test logs and cleanup receipts. The source inventory
SHA-256 is `029352b834460665659ea2ed8caa355dda18b6dc06b384d82ac42121e798fcf1`.

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-product /tmp/p28-product-rehearsal
```

[Campaign draft](../plan/28-campaign-draft-20261130.json) and [developer quickstart](../quickstart.md).
