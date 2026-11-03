// Package admission is the admission controller (ADR-004: conservative-then-learned).
//
// Wave 3 implements:
//   - per-model reservation ledger over measured p95 of M_session(t) (rolling window)
//   - alpha policy: memory budget α=0.80 · M_GPU; pack only on measured reservations (D7)
//   - admission frontier: P(SLO miss | model, gpu, transport) — logistic re-fit from CH traces,
//     stored as admission_frontier in the ledger
//
// Overload doctrine (plan 06 §1.5): reject-with-reason (retryable 409 `rejection_reason` in
// sessionpb.CreateSessionResponse) BEFORE an active session can violate its SLO. Never silent.
package admission
