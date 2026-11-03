// Package placement is the PURE placement/scheduling core (ADR-001).
//
// Contract: a pure function over (FleetSnapshot, SessionRequests) -> Decisions. NO I/O is allowed
// in this package — inputs are snapshots, outputs are decisions; all transport lives in callers.
// This is what makes scheduler evolution observable in simulated-fleet property tests (plan 08 §2
// Wave-3 Sim; 05 §2) instead of on real fleets.
//
// Wave 3 implements: packer (Shape A engine-container budgets; Shape B process packing with
// Σ M_reserved,i + M_model < α·M_GPU), best-fit address-aware packing at admission only.
package placement
