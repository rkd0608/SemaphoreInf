# ADR-087 Provider create outcomes

Accepted 2026-11-16 for PROV-06. The allocator retains separate outcomes
for a usable receipt, a definite rejection and ambiguity. Providers can
return the fixed reasons capacity unavailable, provider quota, invalid
profile, rejected, or ambiguous.

Definite rejection uses the existing `ErrNotCreated` contract and releases
reservations. Unknown wire or server outcomes stay ambiguous, keep the
allocation charged, and require reconciliation. The scaler can use the
remaining slot for another app after a definite rejection. It records
successful allocation only when a receipt arrived. An ambiguous intent
counts toward supply and cluster headroom while ownership is uncertain.
Provider quota is counted separately from the platform's organization
quota. The ledger detail and Prometheus labels use fixed reasons.

The EC2 adapter maps allowlisted RunInstances request rejections to the
matching type. A server response with a familiar rejection code and an
unusable success receipt both stay ambiguous. Existing machine identity,
reconciliation, and release requirements continue to apply.
