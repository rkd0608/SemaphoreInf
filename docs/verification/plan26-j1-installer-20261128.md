# Plan 26 J1: installer and `sema-app upgrade`, local, 2026-11-28

Local build only. No cloud, no public download origin, no new authorization. It implements
[Plan 26](../plan/26-developer-journey.md) J1, the Reactor-style one-line install.

## What was built

- **`tools/install.sh`** (POSIX sh, run with `curl -fsSL <origin>/install | bash`). It detects
  macOS and Linux on amd64 and arm64, preferring the native build under Rosetta, and refuses
  other systems with a pointer to WSL2. It resolves `/latest` (or `SEMA_VERSION`), validates the
  version string, downloads `SHA256SUMS` and the binary, and refuses on a checksum mismatch or a
  missing platform. It runs the binary's `version` before installing. It installs atomically to
  `~/.local/bin` (`SEMA_INSTALL_DIR`) and adds that directory to the shell startup file once
  (zsh, bash, fish or `.profile`; `SEMA_NO_MODIFY_PATH=1` opts out). It uses curl, or wget when
  curl is missing. It requires https except on loopback, and everything runs inside `main`, so
  a truncated download does nothing. It ends with "Next: sign in with `sema-app auth login`".
- **`sema-app upgrade [--check] [--version vX.Y.Z]`** (`cmd/sema-app/upgrade.go`). It uses the
  same origin layout and rules. It stages the binary next to the running executable, checks it
  against `SHA256SUMS`, runs its `version`, and only then renames it into place, so any failure
  leaves the installed binary unchanged. The origin comes from `SEMA_DOWNLOAD_URL` or the value
  baked into the build. A build with neither explains how to set one.
- **`tools/build_cli_release.py --download-url URL [--latest]`** bakes the origin into all four
  binaries (`-X main.cliDownloadURL`) and writes `install.sh` into the release. With `--latest`
  it also writes the origin root's `latest` and `install`. The origin is validated (https, or
  loopback http; no credentials, query or shell characters).

Origin layout: `/install`, `/latest`, `/<version>/SHA256SUMS`, `/<version>/install.sh`,
`/<version>/sema-app-<version>-<os>-<arch>`.

## Evidence

| Check | Result |
| --- | --- |
| `go test -race ./cmd/sema-app -run TestUpgrade` (10 tests: verified replace, checksum mismatch, missing platform, wrong self-reported version, `--check`, already current, pinned version, malformed `latest`, origin rules, no origin) | pass |
| `go test -race ./cmd/sema-app` (full package) | pass, 126.9 s |
| `pytest tools/tests/test_install_script.py` (10 tests against a loopback origin with a fake `uname`: install and idempotent PATH, four platform mappings, checksum refusal, unsupported OS, custom dir, pinned version and no PATH change, malformed version, plain http off loopback, bash → `.bashrc`) | pass |
| `pytest tools/tests/test_build_cli_release.py` (11 tests: origin validation, installer rendering, latest pointer) | pass |
| macOS arm64 end to end: built `v0.1.0-rc.1` with a loopback origin, ran `curl … /install \| bash` in an empty `HOME`, then built `v0.1.0` and ran `sema-app upgrade --check` and `upgrade` | installed, then upgraded rc.1 → v0.1.0 with no leftover files |
| Linux arm64 (Alpine/busybox `ash`, in Docker): curl install, wget-only install of a pinned older version, then `upgrade` | pass; one PATH line in `.profile` |

## Limits and open items

- Linux amd64 and a real Intel Mac were not exercised in this run; earlier release builds
  ran on them ([CLI release](local-cli-release.md)).
- shellcheck is not installed here. golangci-lint fails to typecheck the package because the
  installed linter predates the repo's Go version (`math/rand/v2`); the failure is unrelated
  to this change.
- **Integrity, not authenticity:** a checksum served from the same origin catches corruption but
  not a compromised origin. Release signing is required before a public launch (Plan 26 §4).
- No public origin exists yet. Choosing and hosting it is Plan 26 J8 and needs approval.
