# Runtime conformance transcripts

Language-neutral scripts for the Semafore Runtime reducer ([Plan 30](../../../docs/plan/30-semafore-runtime-sdk.md)).
Each step is a timed reducer event with the ordered wire `type`s it must send (`expect`) and,
optionally, the non-send effects it must produce (`expect_effects`). Every run also checks the
global invariants: no `output.delta` for a closed generation and a gap-free `server_seq`.

Rust runs them in `sdk/crates/semafore-core/tests/conformance.rs`. Python and TypeScript bindings
must pass the same files.
