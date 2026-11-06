# Experimental engine cleanup signal and platform safety

2026-11-04. Source-isolated CPU tests, real local Python/WebSocket processes and Postgres only.
No GPU allocation, image build, source upload, upstream publication or change to the budget ledger.

**Superseded sufficiency statement:** the cleanup-only patch described below is historical. Further
source review found queued best-effort transfer reclamation. The complete patch series now requires
independent worker/transfer absence, retained runner teardown and successful stage reopen before
native admission release. The production verifier defaults to false and is not implemented. See
[ADR-028](../adr/0028-engine-state-foundation.md) and [current evidence](engine-state-foundation.md).
Apply the entire series; patch 1 alone is not a supported candidate or hardware release proof.

## Failure established

A fresh public v0.32.0 checkout resolves to the configured base commit
`5917730a4b02aedb44d374173cdc1b10484ccd52`. In `DuplexSessionManager._close_runner`,
`session.closed` is emitted from `finally` after `_finalize_pending_cleanup`, including when stage
cleanup raises. The `_closing` reservation remains until the reaper succeeds. An isolated test executes
those **original source methods** with a failing stage collaborator and observes both the emitted
terminal and the retained slot. The event has no successful-release field.

This corrects the earlier ADR-025 assumption: exact terminal identity plus Python process reap is not
enough to establish native resource reclamation. Source:
[pinned manager](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/session/manager.py).

## Change and verified scope

- The experimental engine patch adds a conservative `resources_released` boolean to closed/expired
  events. Only completed runner teardown, submitted/reserved stage cleanup and slot release permit
  true. Stage failure, slot failure, runner teardown failure, cancellation and a racing runtime terminal
  cannot produce positive proof. Reaper success after an earlier negative terminal still needs an
  independent query/reconciliation path; that path is not implemented by this patch.
- The real sidecar accepts a stop proof only for its exact native ID with literal boolean true.
  Legacy/missing/false/string values cannot free capacity. No current unpatched image is silently
  assumed to implement the extension. Pins remain unchanged.
- Local Postgres plus the supervised real-runner transport confirms that an explicit successful
  resource signal releases the reservation, while disconnect, legacy close and cleanup-failed close
  retain the reservation and DRAINING state. Admission inputs and native peers are test fixtures,
  not measured GPU capacity or model output.
- All paid GPU launcher modes now reject the current missing release contract before budget
  reservation, cloud authentication, image creation or upload. Offline plan mode remains available.

Artifacts: [patch and manifest](../../engine/README.md), [ADR-027](../adr/0027-experimental-engine-extension.md)
and [scale plan](../plan/09-engine-and-platform-scale.md). Patch/base/patched file digests and a clean
reapplication test make the temporary source checkout reproducible. No candidate image exists yet.

## Validation and limits

- 10 isolated source-method tests pass, including reproduction of original failure and byte-for-byte
  patch reapplication. These compile selected actual methods/classes with collaborator mocks; they
  do not import or test the full vLLM runtime or CUDA.
- 64 adapter/bench tests and 43 validation tests pass. Repository Ruff checks/format and diff checks pass.
- Targeted local Go race tests pass for supervised real sidecar/handshake and Postgres native-close
  reservation behavior. The entire upstream engine suite, current-change full Go suite, GPU execution,
  logical slot reuse on hardware and a candidate image build have not been performed.

The disposable regression database was removed and the owned local Postgres server stopped after
verification. Native fixtures and child processes exited; no test services were left running.

Pause, complete state export/import, private context inspection and session allocator profiling remain
unimplemented. No full Wave-2 seal is claimed. The larger engine/platform architecture is a staged plan;
its capability and scale gates require their own implementation and evidence.
