# S3 independent onboarding — tester pack (2026-11-08)

**Tester:** the user volunteered to perform the independent test. The tester must not have
implemented the platform. The agent has prepared operator setup and documentation; it has not
performed or passed the independent customer test. The result is **NOT RUN**.

## Start the disposable CPU environment

On this same Mac, open a terminal and run:

```sh
cd /Users/rakshitdwivedi/SemaphoreInf
python3 -m infra.validation.s3_onboarding
```

This is operator provisioning, not customer onboarding. It starts its own loopback Postgres,
API, durable gateway and one CPU Docker agent; creates a disposable tenant; then opens a clean
shell with the CLI on PATH and connection settings in process environment. It does not deploy
an app or perform a customer step. The tenant key is not printed or written to a file. No GPU
or Modal credentials are needed or passed to the shell. The cached digest-pinned CPU image is
available. Prerequisites checked here: Docker Desktop, local PostgreSQL 17 tools and native
`/tmp/sema-s3-native` executable. These are operator prerequisites, not an install experience
proof for a different machine.

Inside that shell, follow only [the quickstart](../quickstart.md), starting with the CPU echo
example. Do not use `s3_job.py` or another validation launcher to deploy for you. Finish by exiting
the shell. The operator wrapper stops owned process groups and its database, removes only
containers with its unique agent label, and resolves its resource record after cleanup. There
is a two-hour session timeout. If cleanup reports uncertainty, stop and retain the exact printed
resource identity for reconciliation; do not remove unrelated Docker containers or the dev DB.

## Record the independent result

Record the following, without keys, environment dumps or raw headers:

- Tester/date and confirmation that the tester did not implement the platform.
- Quickstart revision (the operator will bind its hash when recording the result).
- Time started and time stopped; where the tester first hesitated or got stuck.
- For each step: the command attempted, expected result, actual result, and whether help was
  requested. Omit credential values. Keep session IDs and sanitized status/usage/error output.
- Whether the tester independently deployed echo, found status/logs, connected twice, found two
  usage records and deleted it; whether exiting confirmed cleanup.
- Any assistance from the implementer. A corrected second attempt must remain distinct from the
  original attempt; do not erase a sticking point because it is subsequently fixed.

If stuck, record the exact step and error before asking for help. The agent can then diagnose it,
but must retain that assistance in the evidence and cannot label that step unaided.

## Acceptance boundary still open

The literal [plan-12 S3 requirement](../plan/12-scoped-roadmap.md) asks an independent person to
deploy **both echo and a GPU model** from the quickstart without help. This CPU session proves
only the independent echo part if completed successfully. The agent-operated Moshi technical
proof is separate evidence, not an independent GPU onboarding result.

Both approved S3 GPU attempts are consumed. No third GPU run, standing service or S4 allocation
is authorized here. After the CPU result, the user must explicitly decide how to handle the
remaining independent GPU requirement within or by revising plan 12's two-attempt scope. Until
that is resolved, S3 stays active and S4 does not start. Nothing in this pack silently waives the
GPU requirement or spends another GPU envelope.

## Operator engineering checks (not the independent result)

- The setup wrapper's `--operator-check` mode passed with real isolated Postgres, API, durable
  gateway and CPU Docker agent. It used the tenant CLI to list an empty registry; no app was
  deployed. Owned processes/database/containers were cleaned up afterward.
- The supplied echo client passed a direct CPU WebSocket fixture with exact text/binary payloads.
  This fixture had no platform-generated session ID; it is client validation, not a gateway proof.
- The echo image was confirmed cached by its exact digest. Python lint/format checks pass.
- No cloud/GPU job or budget change occurred in this preparation. Cumulative reserved compute
  remains $212.809999, not billed spend. No tester result is asserted.

## Partial user-run observations at handover, 2026-11-08

The user started the operator shell and later reported exiting it. Before disposing of the
remaining environment, [credential-free database/process observations](s3-outsider-observations-20261108.json)
were preserved: echo version 1 active, one ended session and one usage record. Two sessions,
customer deletion, command history, tester eligibility and whether help was needed are not yet
established. This is **partial evidence**, not an independent pass and no longer simply an unrun
environment. Earlier NOT RUN statements describe pack preparation only.

The registered child shell remained alive after the user's reported exit and ignored SIGTERM.
The current owner closed that exact shell by SIGHUP; its wrapper then performed normal cleanup.
Independent checks confirmed the wrapper/registered processes gone, no exact-labelled containers,
removed isolated database directory and a resolved resource registry. No unrelated resources
were stopped. Do not call automatic exit/cleanup unaided success from this episode. The next
owner should collect the user's actual commands/sticking point before diagnosing or rerunning.

## Attempt 1 recorded; attempt 2 pending (2026-11-08)

The tester's account and a gap analysis are in [attempt 1](s3-outsider-result-20261108-attempt1.md).
**INCOMPLETE:** one session and one usage row; delete not observed; exit needed assistance.

Correction applied as recorded assistance: the onboarding shell's prompt now starts with
`[sema-onboarding]`, and the banner says to type `exit` at that prompt to clean up. Attempt 2
follows the same steps above and must show two sessions, two usage rows, delete, and an unaided
exit with cleanup.
