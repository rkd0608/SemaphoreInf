# Local CLI release and diagnostics

Build the four versioned executables and the `SHA256SUMS` manifest from the checkout. The
packager uses the Go compiler named in `go.mod`, builds against the locked modules, and strips
checkout paths and Git worktree metadata. It publishes the output directory after every target
builds. A version that already has a package stays intact.

```sh
python3 tools/build_cli_release.py v0.0.0-dev.2
```

Install or upgrade using the binary for your OS and architecture. The example selects the
macOS arm64 binary. Use `darwin-amd64`, `linux-arm64`, or `linux-amd64` as applicable.

```sh
version=v0.0.0-dev.2
platform=darwin-arm64
cd "dist/$version"
shasum -a 256 -c SHA256SUMS
```

On Linux, use `sha256sum -c SHA256SUMS`. After verification, install on your `PATH`.

```sh
install_dir="$HOME/.local/bin"
install -d "$install_dir"
install -m 0755 "sema-app-$version-$platform" "$install_dir/sema-app.new"
mv "$install_dir/sema-app.new" "$install_dir/sema-app"
"$install_dir/sema-app" version
```

`sema-app help` lists the commands. `sema-app help auth login` and `sema-app validate --help`
show the corresponding options. Generate command and action completions with
`sema-app completion bash`, `sema-app completion zsh`, or `sema-app completion fish`. Source
the generated script in the matching shell. In Zsh, initialize `compinit` first.

`sema-app doctor` reports the running executable and architecture, Docker daemon platform, and
loopback port availability. Use repeated `--port` flags when your deployment uses ports other
than the default `8080` and `8097`. Add `--gpu` to query visible NVIDIA devices. Use `--origin`
or an HTTPS `SEMA_API_URL` to check the hosted API separately from the saved human session. The
reachability probe sends no credential. With a scoped `SEMA_API_KEY`, organization requests
remain the authority for service-key permissions. `--json` writes structured checks and the
command returns a nonzero exit status when any check fails.
[Docker version command](https://docs.docker.com/reference/cli/docker/version/)

The [browser sign-in and automation walkthrough](local-hosted-identity.md#cli-browser-sign-in-2026-11-12)
covers hosted identity and organization selection.

## Verification, 2026-11-12

The PostgreSQL 17.11-backed Go race suite and `go vet ./...` passed at base `52f8f0b36189`
with working-tree changes. The focused `doctor` test passed three race-enabled runs. It
checked an occupied port, confirmed probe listener cleanup, used real TLS for reachability
and saved-session checks, and exercised NVIDIA visibility with a command fixture. The native
macOS CLI also checked the live local Docker daemon and an available loopback port.

The first packaging run picked the Go 1.23.3 launcher and failed before producing a package.
The packager now explicitly selects the `go.mod` toolchain, Go 1.25.0 for this proof. Two
independent `v0.0.0-dev.2` builds produced byte-identical SHA-256 manifests for all four
binaries. Manifest SHA-256 is
`b86b84e74dc0db1fc110b1534669ae05a9ecf0e31f111ad7b903af3e29713840`.

Fresh installs of `v0.0.0-dev.1` upgraded to `v0.0.0-dev.2` on macOS arm64 and amd64 (Rosetta)
and in offline Linux arm64 and amd64 Docker containers. Each target ran its installed binary
and reported the expected version and platform. The macOS binary also validated the existing
echo spec. Bash and Zsh completion scripts passed syntax and command/action selection checks.
Fish completion output was generated, and live Fish execution remains unverified. PostgreSQL
and the owned test containers were confirmed stopped. The local package is in
`dist/v0.0.0-dev.2`. Public publication and managed-provider/public ingress proof remain open.
