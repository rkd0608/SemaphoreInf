# Wave 2 local integration evidence — 2026-11-03

Status: local/mock integration implemented and verified. This is not a production or GPU gate pass.
The inherited unfinished work was repaired and integrated in the shared checkout; nothing was deployed.

## Reproduce

```sh
make setup-wave2
make test-wave2
make lint
# Optional real Postgres parity exerciser, against an isolated disposable database:
SEMA_TEST_PG='<test database URL>' make test-wave2
```

The verification run used a disposable postgres:16-alpine container on localhost:15432, a dedicated
`wave2` database, CPython 3.14.2 and Go 1.25 on Apple M2 Pro. CI adds CPython 3.12 verification.
CI workflow changes are prepared locally; no remote CI execution is claimed.

## Results

- Python: **32 passed** (20 adapter/runner tests and 12 benchmark catalog tests).
- Go: `go test -race ./...` passed with Postgres enabled and `SEMA_TEST_PYTHON` set, including
  actual Go → Python child-process protobuf integration (not skipped).
- Postgres parity: same invariant exerciser as memory, including 32 simultaneous contenders,
  exactly one successful CAS, future-epoch rejection, heartbeat/expiry and explicit reassignment.
- G1-G7 local conformance: **7 passed**. GPU variants: **7 explicitly skipped**. `--require-gpu`
  fails until hardware qualification exists; a fake result never qualifies an actual model.
- Lint/format: golangci-lint, Ruff, protobuf lint and `git diff --check` pass. Depguard enforces
  directory-only database clients, pure placement and the gateway/agent import boundary.
- Both language bindings regenerated successfully with `buf generate`.
- Small-event local gateway perimeter: **p99 4.375 microseconds** over 10,000 samples.
  Benchmark: **569.5 ns/op, 472 B/op, 8 allocations/op**. These are local perimeter measurements,
  not end-to-end GPU, network, Postgres hot-path or production-tail qualification.
- Runnable command smoke test: real localhost WS → Go gateway → Python fake runner → engine
  output → playback.ack → authorized second-client resume at epoch 2; clean shutdown passed.

## Correctness changes

Gateway runner traffic cannot mint ownership. Resume preserves runner identity, checks authorization,
waits for rebind and retains the clock. Replay is bounded; unavailable cursors fail explicitly;
unheard audio is cancelled. Gateway emission receipts let runner playback ledgers bind to actual
sequence numbers. Metering is fenced and sent to a dedicated ingest seam.

Buffers share a fixed capacity; eviction does not overflow a lane or reorder accepted events.
Protected saturation fails explicitly. Reconnect caps apply per session and per tenant.

Go/Python emission gates reject expired leases, including a previously live process resuming after a
pause. Checkpoint failure cannot bypass park. Local snapshots fsync data before atomic manifest
publication, verify integrity/schema, preserve heard-history and reject older-owner publication.

The Postgres CAS guard now requires equality with the current epoch; unique-conflict races map to
stale-epoch errors. Exact lease expiry is consistently expired in memory and SQL.

## Remaining qualification and integration

See [GPU gate](../../adapters/GPU.md). Real MiniCPM-o execution, model/hardware measurements, real
checkpoint/pause hooks, encrypted object-store upload, authenticated production directory/gRPC,
WebRTC media and provider deployment remain open. The real duplex binding and runner are tested
against a real local WebSocket server implementing the documented wire, not against GPU inference.
Local file snapshots are not presented as KMS-encrypted tenant storage.

Wave 3 may use the verified local contracts/mocks while those production gates remain open. This
report does not claim all six system invariants or all 30 chaos scenarios are proven end-to-end.
