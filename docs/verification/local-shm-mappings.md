# Connector-local SHM mappings: source and CPU evidence

2026-11-05. [ADR-037](../adr/0037-local-shm-mapping-ownership.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

The eleven-patch candidate reconstructs from the pinned engine base with **35 matching files**.
The complete CPU suite passes **442 checks**, including **46 mapping checks**. All **33 candidate
Python files** compile and pass engine Ruff/formatting; the platform engine tests/tools also pass
Ruff/formatting and diff whitespace checks. The Omni ledger checks **64 owners / 663 fields**, and
the dependency ledger remains **17 owners / 288 fields**. These are source regression and drift
checks, not complete runtime coverage, image attestation or hardware qualification.

The new checks load the actual mapping-owner module and selected connector, runtime, worker and
native control methods. Linux lockfile paths, serialization, scheduler inspection and RPC transport
are isolated collaborators. Native-to-worker dispatch invokes the actual selected worker/runtime/
connector methods with the real output registry and payload fences, real threads and POSIX mappings.
This is not full vLLM process initialization or a deployed cross-process RPC test.

## Reproduced failure and regression coverage

The pinned stage_utils read function returns copied bytes after swallowing a real BufferError while
an exported view keeps its mapping open. The candidate reader refuses success, retains the same
mapping owner, refuses confirmation while the view remains, and permits confirmed close only after
view release. Unlink alone leaves that view readable. Local mapping confirmation also leaves another
reader and a still-present POSIX name alone; neither is represented as globally absent.

Other checks exercise successful metadata/key reads and key replacement; partial write/name cleanup;
strict unlink/probe mappings; invalid read lengths; missing/existing-name construction; injected
failures after real constructor allocation; uncertain close before/after actual close; active-I/O and
64-owner bounds; stopped owners; and concurrent retirement excluding new opens. Unknown constructor
or close results remain retained and are never retried as if they were known exported-view failures.
Test-owned resources and threads are explicitly cleaned up.

The runtime refuses pending maps, active mappings, unknown connector layouts and nonboolean controls.
The native path validates scoped ACKs, refuses false/missing/extra/overclaiming fields and late
scheduler ownership, and the worker detects replacement during observation. Existing default
payload-idle, output, feedback, disabled-KV and earlier source regressions also pass.

The checks run on macOS CPython 3.12.6 using the pinned CPU environment. Darwin rounds SHM sizes;
key-only checks preserve and account for that physical-size behavior. Byte serialization is isolated,
so they do not certify Linux msgpack/tensor framing or throughput. Changed native basic-connector
test fixtures have not been run under a fully initialized upstream dependency environment. No full
upstream, model, CUDA or GPU test was run.

## Remaining boundary

Only connector-local mappings are covered. Peer processes/connector instances, decoded heap/tensor
payloads, shared FIFO resources and remaining model/codec/output/batch/device owners need independent
verification. The full release verifier, typed all-stage export/import/activation and coherent delivery/
heard state remain unfinished. Private heard-context/allocator probes, exact integrated image/runtime
checks and full GPU proof remain open. No paid-run gate or production support flag changed.

No cloud action, source upload, image build, GPU allocation, new reservation or publication occurred.

## Reproduce

Apply all eleven patches using the pinned sources and CPU environment from engine/README.md:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

For the focused regression after exact preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_shm_mapping_ownership.py -q
```
