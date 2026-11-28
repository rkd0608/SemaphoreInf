# Plan 24 B2: robust baseline check on recycle (local) — 2026-11-27

Local only: no cloud, no paid run, nothing deployed. Part of
[plan 24](../plan/24-session-path-and-recycle.md) workstream B.

## Problem

Production GPU replicas never set `BaselineToleranceMiB`, so it was 0 MiB. Any driver memory
left after the engine exits made `awaitBaseline` poll for the full `BaselineWaitS` (60 s) and
then fail the recycle. B1 pinned that behavior in `pkg/agent/baseline_residue_test.go`.

## Change

- `pkg/agent/app_replica.go`: `DefaultBaselineToleranceMiB = 64`. A GPU replica with a zero
  tolerance gets this default; an explicit value is kept; CPU replicas are unchanged.
- `pkg/agent/engine_restart.go`: an optional `EngineSupervisor.Processes`
  (`ComputeProcessLister`). When set, release also needs **zero compute processes on every owned
  GPU**. GPU replicas that use the default nvidia-smi sampler get `NvidiaSMIComputeProcesses`
  (`--query-gpu=index,uuid` + `--query-compute-apps=gpu_uuid,pid`, mapped by index or UUID).
- The supervisor records the accepted residue (used minus baseline, per GPU) at each release:
  `EngineSupervisor.LastResidue()`. It is exported as `release_residue_mib` in the replica
  `ExecutionStatus` next to `idle_baseline_mib` (an additive key).
- The baseline failure error now names the tolerance and the sample error. A separate error
  names leftover compute processes.

**Why 64 MiB keeps isolation.** One CUDA context costs hundreds of MiB, so a leftover process of
ours still fails the memory check. The process-list check refuses it independently. GPUs are
allocated exclusively per replica slot, so any compute process on an owned GPU after stop is
unexpected.

**Not measured.** 64 MiB is provisional. Plan 24 asked for a value sized from a real L40S
sample, and no residue sample exists yet. The next paid run should read `release_residue_mib`
from the worker status and resize the constant. Inside a contained replica, nvidia-smi may not
list processes from other PID namespaces. There the process check can only weaken, never
block.

`cmd/sema-agent` and `cmd/sema-enginectl` build `EngineSupervisor` directly from a launch plan.
They are unchanged: no process lister, and the tolerance comes from the plan.

## Tests

`pkg/agent/baseline_residue_test.go` was flipped to the new expectation and extended:

- 2 MiB and 64 MiB residue release at once and record the residue; 400 MiB (a leftover
  context) fails.
- A leftover compute process blocks release even with memory inside tolerance; release
  succeeds once the process is gone.
- GPU replicas default to the tolerance and the process check; an explicit tolerance is kept.
- The nvidia-smi output parser counts by index or UUID, handles no processes, and refuses an
  unknown GPU.

## Gates (exit codes)

- `go build ./pkg/... ./cmd/...` and `go vet ./pkg/agent ./cmd/sema-app`: 0.
- `go test -race -count=1 -run 'Baseline|ComputeProcess|LeftoverCompute|GPUReplicaDefaults|Supervisor|Restart' ./pkg/agent`: 0.
- `go test -race -count=1 ./cmd/sema-app ./pkg/appcontrol`: 0.
- `go test -race -count=1 ./pkg/agent`: 1. All 12 failures are the pre-existing
  `echo source/spec drift` (apps/echo/server.py vs the apps/examples/echo.json command,
  unchanged since c87ee80). With the drift comparison bypassed in a temporary copy of
  `echoSpec`, the whole package passed (exit 0). The test file was then restored byte for byte
  (`git diff --quiet`).
- golangci-lint was not run. Its rebuilt binary path is under /private/tmp and was not checked.
