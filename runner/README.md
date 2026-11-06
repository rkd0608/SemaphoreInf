# sema-runner

The normal entry point runs the pinned **real-engine sidecar**, using generated protobuf envelopes.
It starts unarmed and opens the native session only after its authenticated supervising agent supplies
a live directory lease and matching model pin. It never renews its own lease.

```sh
uv sync --project runner --locked
runner/.venv/bin/sema-runner --session SESSION --runner RUNNER --epoch 1 \
  --engine-config /absolute/path/engine.json
```

This is a supervised process protocol, not an interactive user command: its stdin/stdout belong to the
agent. See [real configuration, agent mode and readiness limits](../docs/verification/real-runner-readiness.md).
`process.py` handles the bounded real bridge and idle watchdog; `lease.py` defines engine-neutral lease
contracts; `sidecar.py` maps generated native output to verified gateway receipts and bounded playback.

Checkpoint export/import/pause remain unavailable in the pinned real binding. Healthy stop requires
session.closed for the exact native identity with literal resources_released=true, then child reap.
The current upstream image can emit a terminal after failed cleanup and lacks that stronger signal;
the [experimental patch](../engine/README.md) has not been built into a candidate image. Legacy/failed
signals, a closed socket or a dead worker retain capacity pending independent verification. These are
production boundaries; the entry point is not itself a GPU or production qualification.

Deterministic test execution is explicit:

```sh
runner/.venv/bin/python -m semaphore_runner.testing --fake --session demo
```

`testing.py` and `runtime.py` use the FakeEngine fixture for fault/conformance checks. Production imports
neither. `make dev-session` selects test execution explicitly; `make test-wave2` verifies it separately.
