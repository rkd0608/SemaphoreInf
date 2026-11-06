# semaphore-adapters

Capability-driven model profiles, fake-engine semantics, playback history, manifest-last snapshots,
and a real asynchronous vLLM-Omni duplex WebSocket binding. Generated protobuf lives in `protocol/`.

```sh
uv sync --project runner
make test-wave2
runner/.venv/bin/python -m semaphore_adapters.conformance
```

The harness emits one JSON line per group/variant with status, checks, invariant IDs, chaos IDs,
`gpu_required` and duration. All G1-G7 local checks execute; GPU variants explicitly skip.
`--require-gpu` exits nonzero until real qualification is implemented. See [GPU.md](GPU.md).

`adapter.py` and `fake_engine.py` are the deterministic plant; `sidecar.py` is the real wire client.
`FileSnapshotStore` provides fsync + atomic manifest publication and old-owner rejection locally;
object-store encryption/upload remains a deployment concern. `ModelProfile` never contains model
identity: decisions branch on declared capabilities, checked by the static name-branching guard.
