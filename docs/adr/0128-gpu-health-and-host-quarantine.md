# ADR-128 — GPU health signals and host quarantine

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M1). Not built.

## Context

The agent checks GPU memory against a baseline on recycle (`awaitBaseline`,
`pkg/agent/engine_restart.go`), running `nvidia-smi` three times per pass with a 1 s poll. That
step takes 4.46 s p50 and is a +2.5 s regression whose cause is unverified (Phase 2b). Nothing
else watches GPU health.

At fleet scale GPUs fail quietly: driver errors (Xid), uncorrectable ECC errors, retired or
pending pages, thermal or power throttling, a context that never releases, falling off the bus.
A session on a bad GPU fails or degrades and the replica is recreated on the same device.

## Decision

1. **The agent reads NVML directly** (no `nvidia-smi` subprocess) for the release check and for
   health. The release check keeps its rule: memory at baseline and no compute processes before
   reuse.
2. **Health signals** are sampled every few seconds and on every recycle: Xid events, ECC counts,
   retired and pending pages, throttle reasons, temperature, power, and PCIe link state.
3. **Classify and act:**
   - *Fatal* (Xid classes that need a reset, uncorrectable ECC, pending page retirement, lost
     device): mark the GPU unschedulable at once, let held sessions end, and release the
     allocation for replacement.
   - *Degraded* (throttling, rising correctable ECC): keep serving, stop new admissions to it
     after a threshold, and report.
   - *Release failure* (baseline not reached within its bound twice): quarantine.
4. **A per-host and per-GPU record** in the directory keeps every quarantine with its signal, so a
   provider host that keeps failing is excluded from placement.
5. **Typed end reasons** gain `gpu_fault` so a session ended by a bad GPU is billed and reported
   correctly.

## Gates

- `device_baseline` ≤0.5 s p50 on a hosted recycle cohort, with the release rule unchanged.
- A fault-injected fatal signal quarantines the GPU before a second session reaches it.
- No healthy GPU is quarantined over a full soak.

## Consequences

- The agent links NVML (the driver's library), already present on GPU images.
- Thresholds for the degraded class are set from soak data, not guessed.
