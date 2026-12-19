# Review instructions

This is the Semafore Runtime SDK: one Rust runtime (`crates/`) with Python (`python/`) and
TypeScript (`typescript/`) bindings, a versioned wire protocol (`protocol/v1`) and conformance
transcripts (`protocol/conformance`). It is public, Apache-2.0, and published to PyPI, npm and
crates.io. Users build on its public API and wire protocol, so breaking either is costly.

The public repository is generated from the platform monorepo's `sdk/` directory by
`scripts/split-repo.sh` (a `git subtree split`). Change it there, not in the public repository.

## What Important means here

Mark a finding Important when it would do any of the following once merged:

- Break the wire protocol or a published public API without a version change.
- Put a secret into the repository, a log line, an error or a published package.
- Make the bindings behave differently from the Rust runtime on a conformance transcript.
- Add a dependency whose license is not allowed by `deny.toml`.
- Publish from a path that skips the release workflow's environment reviewers.

Style, naming and refactoring suggestions are Nit at most. Report at most five Nits per review.

## Always check

- **Protocol.** `semafore-protocol` types are the source of truth for `protocol/v1/*.schema.json`.
  A change to those types must come with regenerated schemas (`make schemas`) and, if it changes
  what goes on the wire, a version negotiation change. Removing or renaming a field, changing a
  field's type or meaning, or making an optional field required is breaking.
- **Conformance.** A behavior change in the runtime needs matching updates in every binding and a
  transcript in `protocol/conformance` that covers it.
- **Public API.** Removing or changing a public Rust item, a Python name exported from `semafore`,
  or an export of `@semafore-inc/runtime` or `@semafore-inc/client` is breaking and needs a
  version change and a release note.
- **Concurrency.** The runtime owns turn taking, interrupts and the output fence. Flag races,
  unbounded queues or channels, blocking calls on async tasks, and lock orderings that can
  deadlock. `unsafe` blocks need a safety comment that holds.
- **Secrets.** No API keys or tokens in code, examples, tests or templates. Model provider
  credentials come from the caller or the environment, are never logged, and never appear in
  errors.
- **Dependencies.** New dependencies must have a license allowed by `deny.toml` and no wildcard
  versions.
- **Releases.** Publishing runs only from `.github/workflows/release.yml` on a `v*` tag, through the
  `pypi`, `npm`, `crates-io` and `github` environments with a required reviewer. Flag workflow
  changes that publish on another trigger, remove those environments, add long-lived registry
  tokens where trusted publishing is in place, or reuse a published version for changed source.
- **Versions.** Crate, wheel and npm versions move together through `scripts/versions.py`.

## Do not report

- Anything CI already enforces: `cargo fmt`, clippy, `cargo deny`, ruff, TypeScript type checks.
- `Cargo.lock`, `package-lock.json` and other lockfiles, and generated schemas under
  `protocol/v1` when the PR regenerated them with `make schemas`.
- Example and template code style, beyond secrets and correctness.
