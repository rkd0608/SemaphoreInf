# Build guest image inputs

This directory prepares the Linux amd64 guest selected by ADR-124. The recipe has passed shell
syntax validation on macOS. It has yet to run in an image builder or produce a qualified AMI.

Supply a fresh Linux amd64 base with systemd, user namespaces, subordinate-ID helpers and a
40 GiB EBS root disk. The base image, kernel, installed distribution package versions and the
following six binary digests belong in the reviewed image manifest.

- `sema-app`, compiled from the reviewed source
- `buildctl` and `buildkitd`, from the selected BuildKit v0.30.0 release
- `rootlesskit`, from one pinned release using the `slirp4netns` driver
- `slirp4netns`
- `runc`

Copy those files and a `binaries.sha256` file into one private absolute directory on the image
builder. Each digest entry uses the binary basename. Run `provision.sh /absolute/input/directory`
as root. It verifies every binary before installation, creates the sole `semabuild` account
and installs the service and one-attempt command. Provisioning refuses an existing account or
an occupied subordinate-ID range.

The service uses a Unix socket, native snapshotter and the pinned OCI runtime. RootlessKit
creates the network namespace and disables access to host loopback. Resource limits bound the
daemon to four CPU cores, 7 GiB RAM, 4,096 tasks and 30 minutes. The guest's 20-minute build limit
and export/log limits still apply. A private bootstrap invokes `/opt/sema-build/run-attempt` as
`semabuild` and supplies the attempt grant JSON on stdin. An on-disk marker prevents repeating
an uncertain invocation on that VM. The VM is disposable. Its supervisor retains cleanup ownership.

Before an AMI can be selected, the image build and boot test must verify the checksums,
rootless daemon, subordinate mapping and a successful `RUN` step under the process sandbox.
External network policy must deny metadata, private destinations and platform routes except
the explicit transfer channel. Namespace creation alone does not establish that policy.
Pin the resulting AMI and kernel, prove private grant delivery, and run one source-to-published-image
attempt plus failure/cancel cleanup under the existing paid-run review and approval procedure.

The source/output service, immutable registry tags, persisted logs and hosted retention still
need the selected hosted wiring. Live acceptance remains the seven deliverables in Plan 29.

The daemon flags follow the pinned
[BuildKit rootless guide](https://github.com/moby/buildkit/blob/v0.30.0/docs/rootless.md) and
[RootlessKit network guide](https://github.com/rootless-containers/rootlesskit/blob/v2.3.5/docs/network.md).
