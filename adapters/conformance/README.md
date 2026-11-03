# Adapter Conformance Suite (G1–G7) — the Gate-D machine

A model is onboarded ONLY when its adapter passes the full suite on GPU CI (plan 05 §4):

- G1 protocol correctness (vocabulary + capability negotiation; never model-name branching)
- G2 checkpoint/restore roundtrip incl. crash-during-checkpoint (CH-30)
- G3 fencing-under-crash (adapter respects I1/I4)
- G4 corrupt-snapshot + schema-mismatch behavior (I5)
- G5 pause-capability semantics (D8 lead hysteresis)
- G6 memory-policy ladder (CH-14)
- G7 restore-vs-cold cost declaration accuracy vs measured times

Implementation lands with the Adapter wave (Wave 2); suite types are shared with bench/.
