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

## First tag refused, bounded release correction

The SDK-only source `c75f245717a805230de3900f6d00917e16c4b2f1` (platform6da6b85,
SDK tree`da0b53194174afd06490e784a39c08bb0e0d8072`) was tagged `v0.1.0` once.
[Release run48869311526](https://github.com/semafore-inc/semafore-sdk/actions/runs/48869311526)
kept publication closed: `ci / deny` failed because the Serde1.0.229 family was yanked and
serde_json1.0.154 had RUSTSEC-2026-0649/0650/0659. The macOS job had `runner_id:0`, empty steps,
`conclusion:cancelled` and annotation `The configuration 'macos-14-arm64-us-default' is not supported`.
No registry publication or human-gate approval occurred. The old tag/source is retained unchanged.

The corrected candidate is0.1.1. Only Serde/JSON dependency floors+lockfile, package versions and
native supported macOS15 runner labels change. Serde1.0.230 and JSON1.0.157 pass the unchanged
full cargo-deny policy locally. JSON1.0.157 is the patched floor for
[0649](https://rustsec.org/advisories/RUSTSEC-2026-0649) and
[0650](https://rustsec.org/advisories/RUSTSEC-2026-0650), and also covers
[0659](https://rustsec.org/advisories/RUSTSEC-2026-0659).
The [current runner matrix](https://github.com/actions/runner-images/blob/main/README.md)
lists `macos-15` for ARM and `macos-15-intel` for x64. Both native targets now install/test
wheels and kernels. Release wheel/kernel builds explicitly require the frozen lockfile. No check/audit/reviewer gate is removed or waived. The user supplied explicit
release approval again after the first blocker was reported; successful exact-source checks
remain mandatory. Final corrected-source verification/publication receipts follow actual results.

Corrected0.1.1 local rerun `sema-sdk-efcjke2k` passed: Rust253, Python73/1 optional external
SQL server skip, browser43, Node17, version/tag check and full cargo-deny policy. The lockfile
record comparison confirms only eight workspace package versions and the four Serde/JSON
records changed. All existing SDK runtime feature/boundary tests remain unchanged and pass.
No0.1.1 tag or registry result is inferred from these local checks.

## Published and independently installed from PyPI

**Published0.1.1, 2026-12-11 21:01:55 UTC.**
[PyPI package](https://pypi.org/project/semafore/0.1.1/),
[GitHub release](https://github.com/semafore-inc/semafore-sdk/releases/tag/v0.1.1),
[successful release workflow](https://github.com/semafore-inc/semafore-sdk/actions/runs/48870914671).
Platform source`76f63957af7e002b6a06b59c0dddbfdf1eb333aa`; SDK-only source
`a12c1189a4e70beb4b0ff3a73acf51cef2294bc5`; SDK tree
`b37f83e9474a063c4afcd7befda42132fe0137fa`. The tag/source remained immutable.

All required CI, five Python wheel native installation/conformance checks, sdist and five runtime
kernels passed. One macOS ARM kernel job was cancelled before runner assignment (`runner_id:0`,
no steps) with GitHub's explicit hosted-runner-capacity annotation; retrying only that job and its
dependents on the same source succeeded. No source/check/tag change or gate bypass was used.
The user's explicit approval was applied through the existing `pypi` and `github` reviewer gates
only after required checks succeeded. PyPI/GitHub jobs completed successfully; npm/crates jobs
were skipped as selected. All four required-reviewer protections/tag policies remain configured.

A **fresh pip installation from the public PyPI index** (not a local/editable/GitHub wheel) then
passed20 conformance transcripts and two native loopback sessions with synthetic chat/speech
providers. Sessions had distinct IDs; chat/speech matched native session/generation/output IDs;
explicit app events negotiated/delivered. No real model/GPU/hosted inference was exercised.
The installed macOS ARM wheel's SHA-256 matches the exact GitHub release checksum:
`df359608a141abcca8776356ec580ba4f6209a102aa4389d0432917c3bceaf64`.

Install the Python distribution with `python -m pip install semafore==0.1.1` and import
`semafore`. The SDK repository is public; npm/crates were not published. The coordinating
application chat owns installing/repinning its application and browser assets; no application
checkout was edited here. Credential-free terminal/pip receipts are in the existing temporary
candidate directory, including `v0.1.1-final-run.json`, `published-wheel-verification.json`,
`v0.1.1-github-release.json` and `github-assets/SHA256SUMS`.
