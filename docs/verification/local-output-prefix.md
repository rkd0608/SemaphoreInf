# Local output-prefix drain: source and CPU evidence

2026-11-05. [ADR-044](../adr/0044-local-output-prefix-drain.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **18 patches** replay into a clean pinned checkout; **46 files** match the manifest. The full CPU
suite passes **733 checks**, including **21 new output-prefix checks**. All **42 candidate Python
files** compile and pass engine Ruff/formatting; platform engine tests/tools pass Ruff/formatting and
diff whitespace checks. Omni checks **79 owners / 874 fields**; vLLM stays **21 owners / 305 fields**.
Declaration coverage and source hashes are not a complete runtime object graph or image attestation.

The CPU environment adds PyZMQ **27.2.0** with libzmq **4.3.5**, installed offline from the existing
local cache. These versions are checked by the CPU target; direct test dependencies are recorded in
infra/engine/cpu-requirements.txt. No production dependency, image or enabled deployment flag changes.

## What executes

Tests run the actual new transport with real queues, threads, Future cancellation and MessageTracker
events. Real in-process ZeroMQ sockets send CPU tensor frames through the selected pinned
`MsgpackEncoder` and `tensor_data` code. The case sends a 512-KiB tensor above the default zero-copy
threshold with socket copying disabled, plus an inline tensor message; received frames/bytes and
engine-index metadata match. This executes local ZeroMQ transport, not TCP/IPC network or GPU serving.
The selected serializer is loaded without full vLLM initialization; its globals/configuration are
supplied by the CPU harness and insecure serialization is disabled.

Weak references establish that the previous output and array no longer survive into a confirmed
prefix. Every multipart frame is individually tracked, including coordinator frames. A completed
header with a deliberately held payload tracker refuses confirmation until that payload settles.
Header/frame owners are dropped before serializer-buffer reuse; a confirmed prefix clears retained
reusable buffers. Later queue messages are explicitly outside the earlier receipt.

Tests cover partial send/encoding failure, unobservable trackers, retained encoder auxiliary buffers,
capacity refusal, invalid destinations, cancellation and the 64-marker bound. Failures keep uncertain
owners and deny new confirmations. A full native class test checks that transport initialization
precedes the inherited thread start, and the default delegates to the legacy implementation. Selected
native utility methods reach the actual transport; output failure signals the core failure channel.
Configuration types and native live-scheduler refusal are checked.

The source serving contract documents the opt-in setting, receipts, bounds and failure behavior.
Self-review found no new Python example, inference tensor copy, third-party production dependency or
core-thread blocking wait. Trackers are waited on the output thread; native utility dispatch returns
a Future. Broad exceptions preserve uncertainty and rethrow. The transport remains opt-in because
tracking/retention and pressure limits need deployment measurements. Full upstream runtime/pre-commit
suites and hardware checks remain unrun. This is not an upstream PR review or production seal.

## Remaining ownership and qualification

A local prefix receipt proves only local buffer release for earlier queue messages. It does not
prove that the client received the data, playback occurred, every producer stopped or the queue tail
is empty. The utility reply is itself a later queued output. Cancelled/timed-out calls cannot be used
as completion evidence. Known pending trackers may settle before a new explicit confirmation; an
uncertain failed transport has no reset/retry path.

Executor Future results/exceptions/callbacks, inherited core delivery/result state, encoder callback
internals, other processes, fixed batch/device buffers and remaining model/connector aliases still
need coverage. The independent whole-session verifier still defaults false, and admission remains
held. Complete typed export/import/activation/continuation, private next-input heard proof, measured
profiles, exact integrated image/dependencies, faults and the continuous hour remain open. Local
ZeroMQ evidence cannot qualify those runtime/GPU or customer/economic claims.

No GPU, cloud action, image build, source upload, new reservation or publication occurred.

## Reproduce

Install the direct CPU pins (including PyZMQ), use the exact source revisions in engine/README.md, and
apply the entire ordered patch series:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

Focused CPU checks after preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_output_prefix.py -q
```
