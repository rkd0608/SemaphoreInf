# ADR-067: Diagnostics: scrubbed tails, opt-in app output, typed events (OPS-03)

- **Status:** Accepted 2026-11-15. Blueprint item OPS-03, second item of the STAGE build order
  (user: "Yes next steps").

## What existed

- Typed phase events: the replica and allocation timelines (migrations 0035, 0036) record fixed
  codes keyed by revision, allocation and generation. Only operators can read them.
- Startup failure reports with a bounded output tail, readable per revision by
  `logs:read`. Tails are bounded and made valid UTF-8, but not redacted.
- App output: every replica's latest output is shipped every eighth agent tick, always on, kept
  with no retention, not redacted, and shipped inside the agent's reconcile loop (up to five
  seconds per replica), which can delay starts and recycles.
- Apps with runtime secrets run with `--log-driver none`, so their output is never captured.
- No report at all for a failed recycle or cleanup.

## Decision

1. **Redaction at the single write point.** Every stored tail (app output, startup failure and
   recycle failure) passes one redactor before it is bounded and stored. It replaces the
   platform's own credentials (`sg_`, `wa_`, `at_`, `sk_`, `svc_`, `cli_` tokens), bearer
   tokens, JSON Web Tokens, AWS access key IDs, credentials in URLs, PEM private key blocks, and
   the values of `password`, `secret`, `token`, `api_key`, `access_key` and similar `key=value`
   or `key: value` pairs. It is pattern-based: it reduces accidental leaks and does not make
   app output safe. Runtime secret values are still never captured, because those apps run
   without a log driver.
2. **App output is untrusted and opt-in.** An organization app collects no output until a
   `deploy:write` actor sets a retention of 1 to 720 hours (audited). A database trigger
   (migration 0039) refuses to store output for an organization replica whose app has not opted
   in, so every writer is covered. Reads return only output inside the retention window. A
   periodic purge deletes expired or disabled output. Legacy tenant apps (local development)
   are unchanged.
3. **Shipping never delays the agent.** Output shipping moves to its own goroutine with its own
   ticker; the reconcile loop no longer waits on it.
4. **Plain text rendering** escapes control and terminal escape sequences (newline and tab
   kept), so output cannot rewrite an operator's terminal.
5. **Typed events and failure reports for tenants (slice 2).** A recycle that fails records its
   last step, a fixed reason and a bounded, redacted tail, like a startup failure. A tenant
   diagnostics endpoint (`logs:read`) returns the app's platform events (fixed codes, keyed by
   revision, allocation, replica and generation) and its startup and recycle failure reports.
   App output is kept in a separate, marked field. It is available as JSON and as plain text,
   with a CLI view.

## Slices

1. Redaction, opt-in output with retention and purge, shipping off the reconcile loop, plain
   text rendering of output.
2. Recycle failure reports, the tenant diagnostics endpoint with events and failures, and its
   CLI view.

OPS-03 is checked when both slices pass. General replayable logs remain Phase 2.
