# HTTP stream lifecycle remediation — December 15, 2026 ET

The first bounded source-audit remediation slice is implemented and locally verified.
This does not establish hosted, GPU, customer-workload or payment qualification.
Existing retained-host/on-premises changes and the root binary were preserved.

The HTTP upstream request now has a body lifetime separate from its setup deadline.
The setup deadline still bounds dial, upload and response headers; successful setup
stops its cancellation bridge without canceling a continuing response stream.
Escaped customer path suffixes retain their original encoding; encoded platform
prefixes are refused before admission. Allowed browser origins receive CORS headers
on both normal answers and early refusals, with platform session/timing headers exposed.
Admission-wait milliseconds are range-checked before duration multiplication.

Relay cleanup cancels blocked channel sends, interrupts upstream reads, closes the body
and joins its reader. Client writes and flushes have deadlines bounded by idle/maximum
session duration and a ten-second write ceiling. Cancellation callbacks are joined
before deadlines are cleared. This prevents callback writes after handler return.

An added real-socket stalled-upload regression failed with a three-second client read
timeout: canceling the outgoing transport did not interrupt its read of the incoming
request body. The fix applies a setup read deadline to that socket and interrupts it
on upstream cancellation, with callback synchronization before reset. The regression
now passes. Another regression and an existing duration test exposed write-timeout
classification: net/http cancels the request context on socket write timeout. A typed
socket timeout at the session bound now retains the idle/maximum-duration ending.

## Verification

Final run: `sema-stream-regressions-3oxc0hk7`, Go 1.27.4 darwin/arm64,
credential-free test environment, module downloads disabled. Local loopback listeners
required sandbox escalation; no external service or cloud resource was used.

- Focused gateway stream/admission race checks: 20 passed.
- Full `go test -race -count=1 -timeout=180s ./pkg/gateway`: 144 passed, 2 skipped.
- `go vet ./pkg/gateway` and `git diff --check`: passed.
- Skips: `TestSDKRuntimeBehindGatewayWebRTC`, `TestPythonRunnerIntegration`;
  their optional Python/native runtime environments were not provided for this run.
- The local harness job was settled after all child processes exited. No active jobs remain.

The regression file covers a response continuing beyond setup, missing response headers,
stalled incoming upload, escaped suffix/prefix integrity, allowed/refused CORS,
reader cancellation and a slow socket consumer unable to hold the lease past maximum.
The existing suite also checks incremental streaming, first-byte accounting, empty/error
answers, credential stripping, disconnect, idle/maximum bounds and controller integration.
Raw log and source SHA-256 identities are in the adjacent JSON evidence manifest.

Next bounded audit remediation: worker ingress certificate renewal while retaining the
current authority epoch. Cached CLI issuance after revoke, credit/stream expiry, SSE
rechecks and retained-storage policy remain separate pending items.
