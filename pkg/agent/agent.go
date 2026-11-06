// Package agent is the sema-agent core: runner supervision (Shape B: one process per session),
// the runner registry, the revive self-fence protocol, and the gray-failure watchdog
// (plan 02 §3 sema-agent row, §11; plan 06 §1.7, F8/F9/F11/F24).
//
// Everything here is logic-only and clock-injected: process forking, snapshot IO, and fleet
// RPCs enter through narrow seams (ProcessRuntime, CheckpointFlusher, Parker, HealthSource,
// CordonSink) so tests stay pure, deterministic, and race-clean (plan 05 §2; F27 wall-clock
// independence). The authority for ownership stays pkg/directory — this package only holds a
// Ledger CLIENT handle (adr-001 single-writer rule; no session tables touched here).
//
// The Wall-2 contract spellings (ADR-013): emissions are gated per session; revived runners
// must refresh-lease-then-emit (I4), and a fenced runner can never emit again (I1 defense
// in depth, runner-side Python twin in runner/src/semaphore_runner).
package agent
