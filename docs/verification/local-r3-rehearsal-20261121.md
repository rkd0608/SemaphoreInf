# Local R3 rehearsal (Plan 22 MVP data), 2026-11-21

Local stack (`infra/localstack/stack.py run --workload r3`), the same workloads the AWS R3 row
runs. Local evidence only; it is not a staging result.

## Runs

| Run | Workloads | Result |
|---|---|---|
| 20261121-1546-6768 | r3 | stack never ready: edge probe refused the test certificate under Python 3.14 strict X.509 ("Missing Authority Key Identifier"); teardown verified |
| 20261121-1550-a5ec | check | same failure, reproduced without sign-in; teardown verified |
| 20261121-1554-89b2 | check | after the certificate fix: ready in 1 s, check passed; teardown verified |
| 20261121-1555-0728 | r3 | cold-start, cost 4/4, budget-alert 6/6, console-reads 5/5 passed; app-output 4/5 (one line in 60 s); teardown verified |
| 20261121-1610-d84e | app-output | 6/6 after the timing fix: 62 lines, 0 duplicates, 0 gaps, p95 932 ms (max 2177 ms), output started 1.1 s after switching on; teardown verified |

Each run was registered as a local job before it started and settled only after
`teardown.verified_empty`.

## Findings and fixes

- **Test certificate (local stack).** The edge certificate had no key identifiers and the CA no
  key usage; LibreSSL also wrote explicit EC parameters. Python 3.13+ verifies strictly, so the
  stack's readiness probe failed under the validation venv (3.14) while 3.11 passed. The stack now
  issues named-curve keys, a CA from an explicit config (critical basic constraints, key usage,
  subject key identifier) and an edge certificate with authority/subject key identifiers;
  verified with `openssl verify -x509_strict` for certificates issued by OpenSSL 1.1.1w,
  LibreSSL 3.3.6 and OpenSSL 3.6.3.
- **App output start.** While output is off, a replica's output follower pauses for a minute
  (`appdir` `offPause`), so output switched on just after deploy can take up to a minute to flow.
  The workload now waits up to 90 s for the first line (a check of its own) and measures 60 s
  from it; the follower is read on a thread so its deadline holds without output.
- **Local price.** The local controller runs with a nominal 23,000 micros/hour worker price
  (the staging t2.small's) so cost and budgets are exercised.

## Checks passed in the rehearsal

- cost: serving + idle = billed for totals and groups; a known price; cost minutes = usage.
- budget-alert: the alert level and 100 % arrive once each, in order, on the live stream; the
  budget records 100 %.
- console-reads: all eight reads 200 for the organization's key, 404 for another organization's,
  401 without a key; sessions list = settled usage; ClickHouse `session.ended` = PostgreSQL.
- app-output: as above.
