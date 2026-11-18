// Package directory is the single authoritative accessor for session and epoch state (ADR-001).
// All durable session/epoch writes and reads go through this package; nothing else touches the
// session tables directly — CI-arch-enforced (depguard).
//
// Wave 1 implements (plan 02 §9, 05 §1):
//   - append-only session_epochs ledger: CAS insert, UNIQUE (session_id, lease_epoch), strictly
//     increasing lease_epoch (invariants I2)
//   - lease heartbeats + expiry sweeper with reason-coded transitions (session_events)
//   - three-layer enforcement backing: gateway filter + runner self-fence + metering validation (I1)
//
// Invariants I1–I6 and chaos mapping: docs/plan/05-testing.md §1, §3.
package directory
