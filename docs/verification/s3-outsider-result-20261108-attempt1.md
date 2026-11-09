# S3.1 independent onboarding: attempt 1 result (2026-11-08)

**Status: INCOMPLETE. Not an independent pass.** Recorded by Claude from the tester's own answers
on 2026-11-08 and the [preserved database and process observations](s3-outsider-observations-20261108.json).
No keys, environment dumps or headers are included.

## Tester

- **Who:** the user (product owner).
- **Declared role:** "Directed, didn't code". They set direction and reviewed results through
  agents, but did not write or read the platform code.
- **Independence:** the tester did not implement the platform. They do know its design and
  intent, which an outside customer would not, so this attempt is weaker evidence of
  discoverability than a true outsider would give. Recorded as declared, not upgraded.
- **Quickstart:** `docs/quickstart.md` sha256
  `8d44f302c0908e377846286ff2dbf6944993a7aafebe5393b66a23e525f857cc`. It is unchanged since
  attempt 1; attempt 2 re-binds the hash it actually uses.

## What the tester reports doing

The tester selected all four step groups:
- deployed echo;
- status or logs;
- connected a client;
- usage or delete.

The last option combined two steps, a flaw in how the question was written, so it does not tell
us whether the tester ran `app delete`.

**Command history:** not available. The shell used `HISTFILE=/dev/null` and the tester did not
keep a transcript.

**First sticking point:** the tester gave no answer ("No preference"). None was declared.

**How the tester left the shell:** "Not sure".

## What the directory shows (preserved before cleanup)

| Requirement | Observed | Met? |
|---|---|---|
| Deploy echo | `echo` version 1, active | Yes |
| Status and logs | Not observable after the fact (the tester reports doing it) | Tester-reported only |
| Two distinct sessions | **One** session (`136b309e…`, ended `closed`) | **No** |
| Two metered sessions | **One** usage row (about 2.4 ms) | **No** |
| Delete | App still `active` at observation time | **No** |
| Exit cleans up | Shell **still alive** after the reported exit; owner-assisted `SIGHUP` was needed, then normal cleanup | **No, assisted** |

The single session lasted about 2.4 ms. This is consistent with a client that sends one message,
reads the echo and closes. It is not a fault by itself, but only one session happened.

## Sticking point identified from the evidence (S3.2)

Cleanup starts only when the exact onboarding shell exits. That shell was a plain `zsh -f`,
whose prompt looks like any other terminal. The tester could not tell whether they were still
in it: they are "not sure" how they left, and the shell was still running afterwards.

**Smallest correction (assistance, recorded):**
- the onboarding shell now shows the prompt `[sema-onboarding] …`;
- the start banner says to type `exit` at that prompt, not in another tab.

These are in `infra/validation/s3_onboarding.py`. A focused check,
`infra/validation/tests/test_s3_onboarding.py`, verifies the marker renders in the exact shell
launched and that no operator secret reaches it. That check is engineering evidence only; it
does not close independent acceptance.

## What attempt 2 must show (S3.1 acceptance, unchanged)

- The tester declares their role again and binds the quickstart hash.
- Deploy, status or logs, **two** distinct session IDs, **two** usage rows, **delete**, and
  `exit` at the `[sema-onboarding]` prompt that cleans up **without help**.
- The tester notes each command, its result, and where they hesitated.

Attempt 1 stays on record as is. The fix above is assistance, and attempt 2 is a separate attempt.
