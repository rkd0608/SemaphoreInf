# ADR-098 — The CLI signs in through the console, with a short code

Accepted, 2026-11-18 (user direction, [Plan 21](../plan/21-hosted-product-experience.md) P21-1).
Related: [ADR-092](0092-long-lived-cli-sessions.md), [ADR-096](0096-console-served-by-the-api.md),
[ADR-097](0097-hosted-session-revocation.md).

## Context

`sema-app auth login` started a listener on `127.0.0.1`, opened the identity provider, and
waited for the browser to be redirected back to that listener. On a remote machine, over SSH
or in a container, the browser runs somewhere else and can never reach it. Modal and the GitHub
CLI instead show a short code and let the person approve it in their browser; the CLI asks the
server until it is approved (OAuth 2.0 device authorization, RFC 8628).

## Decision

**The flow**
1. `POST /v1/auth/cli/device` with an optional device label returns a secret polling code, a
   user code such as `HJKD-QWPT`, the approval URL (`/cli/authorize?code=HJKD-QWPT` on the
   API's origin), a 10-minute expiry and a 5-second polling interval.
2. The CLI opens that URL when it can and always prints it with the code, so it works where no
   browser can open.
3. The console's approval page needs a signed-in browser session. If there is none, sign-in
   returns to the same page afterwards. The page shows the code, the device label and when it
   was requested, and asks the person to approve only a code their own terminal shows.
4. `POST /v1/auth/cli/device/decide` (same-origin, browser session) approves or denies it.
5. The CLI polls `POST /v1/auth/cli/device/token` with the secret code. While pending it gets
   `pending`; polling sooner than the interval gets HTTP 429 and must wait. Once approved it
   receives, once, a CLI session for the approving person (ADR-092 lifetimes, labelled as in
   ADR-097). Denied is 403, expired or already used is 410. An approval
   made just before expiry can still be redeemed for one minute.

**Safety**
- The polling code is 32 random bytes, stored only as a hash. The user code is 8 characters
  from a 20-character alphabet without vowels or look-alikes (about 2.6 × 10^10 codes), shown with a dash,
  compared without case or dash, single use, and valid for 10 minutes.
- Only a signed-in person can approve, only through a same-origin request with the browser
  session, and only for themselves: the CLI session is issued to the approver.
- A code is decided once. Approving a code from a link someone else sent you is the known risk
  of this flow; the page says so, shows the device label and the request time, and the code
  expires quickly.
- Sign-in's return target must be a path on the same origin (it starts with one `/`, has no
  backslash or scheme, and is not under `/v1/`); anything else returns to `/`.

**What stays**
- The loopback endpoints stay for older CLIs; the new CLI no longer uses them.
- Service keys remain the way automation authenticates.

Migration 0058 adds `app_cli_device_logins` and the sign-in return path.

## Consequences

- Sign-in works anywhere a person has a browser, including a different machine.
- One more click than before: the person approves in the console.
- The local and staging harnesses sign in the same way, through their Chrome profiles.
