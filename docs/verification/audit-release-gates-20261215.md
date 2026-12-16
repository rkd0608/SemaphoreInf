# Audit remediation release/customer gates — December 15, 2026 ET

This is the review and qualification checklist for the current local candidate, not a hosted
freeze, deployment approval or production-ready label. Selected source/log/build identities
are in [the remediation manifest](audit-remediation-20261215.json); behavior and local proof
are in [the report](audit-remediation-20261215.md). The base checkout and earlier host/on-premises
changes remain dirty. An actual supported release must pin the complete delivery source and
configuration through the existing release/freeze workflow before any launch.

| Gate | Concrete input and observable acceptance | Current result |
| --- | --- | --- |
| Local source candidate | Selected diff review; race checks for stream lifetime, certificate renewal and directory fencing; partial-delivery credit settlement; SSE revocation; fresh CLI builds and vet. | Passed for the selected paths; optional environments remain explicit skips in the manifest. |
| Matched API/worker rollout | Freeze API and worker binaries together, CA fingerprint/expiry, gateway credential, route mode, allocation identity and lease settings. Prove refresh across the first renewal window and reconnect without a new epoch, artifact revalidation or session reassignment. | Local HTTP/PostgreSQL, fresh TLS and outbound-link proofs pass. No hosted renewal/rollout or twelve-hour soak was executed. |
| Hosted admission/recovery | Re-run the failed M0 admission latency, post-database-failover grant issuance and later gateway-refusal cases on an exact reviewed freeze. Review the overloaded P5 measurement separately from capacity queueing. | Open. The [M0 campaign](m0-campaign-20261214.md) records P8 latency and P7 grant failures, a later gateway HTTP 502, and the invalid team identity run. Local fixes do not supersede those hosted outcomes. |
| Customer host/runtime | Pin provider/resource/image, whole GPU inventory, probe image, network, controller/host assignment and matching binaries. Execute GPU ownership, isolation, restart/baseline and host-loss rows. | Open. [Retained-host preparation](retained-host-registration-20261215.md) provides a bounded packet and leaves all hardware rows pending; no live inputs or paid launch were supplied here. |
| Actual customer model/application | Use the accepted model/precision, immutable image/weights, supported transport and real useful-response assertion, including Reality Quest's actual service footprint. Include voice deployment scratch/storage headroom after M0 ENOSPC. | Open. [Customer-win preparation](customer-win-preparation-20261215.md) and M0 record the remaining application/economics and voice-delivery gates. Echo/TLS/ledger tests are not application acceptance. |
| Payment and usage | Real scoped payment/webhook input, exactly-once grant, delivered charge, interrupted-response release, replay/reconciliation and usage readback. | Local PostgreSQL ledger and test webhook checks pass. Real-payment acceptance remains open. |
| Independent developer | Someone who did not build the platform follows the published CLI journey on the exact supported release; retain failures and cleanup receipts. | Open: BASE-04/REL-06/J9 cannot be closed by the builder's tests or a stand-in run. |
| Customer-local/on-premises support | Exact customer connectivity, identity/storage/key custody, upgrade/backup/restore and scoped-gateway authority requirements. | Planning only under [Plan 36](../plan/36-customer-gpu-and-onprem-deployment.md); no customer installation or scoped gateway qualification claimed. |

Retained repositories continue to count against storage until removal is recorded; app deletion
does not immediately release that capacity. Existing registry push credentials make the cap soft,
as already documented in [ADR-118](../adr/0118-platform-registry-push.md). No new retention or
hard-quota claim is made by this candidate.

Before paid execution, obtain exact reviewed source/configuration inputs and fresh concrete
approval through the existing project gate. Resource ownership and retention must be recorded;
there is no automatic teardown or renewed compute authorization in this packet.
