# SDK session primitives and Python release candidate

2026-12-11 ET. The user requested reusable platform capabilities, then explicitly authorized
PyPI publication if ready and making only `semafore-inc/semafore-sdk` public with reviewer gates.
The Python distribution and import are `semafore`; candidate version is `0.1.0`.

## Change and architecture boundary

These are generic SDK architectural extensions, independent of any game/model/provider:
negotiated explicit `app.events`, native typed model-provider session/output attribution, and
browser microphone device-end/abort handling. No game state, scoring, capture tickets, model
selection or customer-specific payload interpretation enters platform code. The black-box
container tier remains unchanged; these capabilities are opt-in SDK features.

The exact public contract is [the API note](../plan/sdk-app-events-20261211.md). Both Python and
TypeScript runtime handles expose explicit publication. Context stays private; only a supplied
public JSON value is sent. Topic, payload and complete negotiated frame limits, bounded inbox,
replay sequence, task dependencies/deadline/turn state and responsive-generation fences remain.
Provider attribution is not authorization and is not inserted into built-in remote request bodies
or prompts. Existing speech `synthesize` implementations retain their path; contextual providers
can implement `synthesize_with_context`. All examples/tests are synthetic local fixtures.

## Local evidence

- Rust workspace all features: **253 passed**, zero failed/ignored; Clippy all features and
  published defaults passed. Schema regeneration/drift and20 shared conformance transcripts pass.
- Python native extension: **73 passed,1 skipped** (optional SQLAlchemy server-database integration
  without SEMAFORE_TEST_SQLALCHEMY_URL). Focused real native two-session/provider tests:17 pass.
- Browser client: **43 passed**, including once-only unexpected microphone end, quiet explicit
  close/live abort, late permission cleanup and setup-failure cleanup; TypeScript check passed.
- Node runtime: **17 passed**, including explicit events/native identity through actual bindings;
  TypeScript check passed. Rust handle tests cover full/closed publication inbox refusal.
- A local macOS arm64 debug wheel was installed via **pip into a fresh virtual environment**,
  outside the source import path: version0.1.0,20 conformance transcripts passed. Wheel SHA-256
  `417f3b73f1b1fb0689bda941c9beebc24bf63f032bf98f2e55ecc693c1148b5e`.
  This is a local candidate, not a published release wheel or multi-platform CI evidence.
- Targeted source/history audit checked452 SDK historical blobs and259 working paths for private
  key/GitHub/OpenAI token patterns with zero matches. This is a limited pattern audit, not proof
  that every possible secret or legal concern is absent.

Credential-free receipts are in `/tmp/sema-sdk-release-candidate-20261211/`; registered local
check logs: `sema-sdk-y5vkah_3`, `sema-sdk-pitjjywh`, `sema-sdk-j_bsg27q` and final focused rerun
`sema-sdk-n7jjer_5` under the native temporary directory. Wrappers settle only after child exit.
No paid cloud, model download, GPU run, runtime permission or resource teardown occurred.

## Publication gates and trigger ownership

The SDK repository is now public. Readback verified reviewer `rkd0608` on `pypi`, `github`, `npm`
and `crates-io`; existing tag deployment policies were preserved. Human environment approval
remains. `.github/release-targets.json` selects **PyPI only**; source-controlled selection is
validated, including malformed/duplicate/empty refusal. Manual dispatch remains rehearsal-only.
All original CI, platform wheel install/conformance, kernel build/smoke, version/tag, OIDC and
reviewer gates remain. npm/crates publication is skipped; their tokens are not prerequisites.

This dedicated platform chat owns the single source split/tag/workflow trigger. The coordinating
Reality Quest chat will install the resulting published wheel and verify application integration.
The tag/CI/registry result must be recorded separately after actual readback; no publication or
hosted/GPU proof is claimed by this candidate receipt. Plan34 provider work remains a separate,
unpublished change set and is excluded from the SDK source split.
