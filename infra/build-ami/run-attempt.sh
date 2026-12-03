#!/bin/sh
# The trusted private bootstrap invokes this once as semabuild, with the grant
# JSON on stdin. The machine's outer owner handles shutdown and destruction.
set -eu
umask 077

[ "$(id -un)" = semabuild ] || { echo 'run-attempt requires the build account' >&2; exit 1; }
sha256sum --check /etc/sema-build/binaries.sha256 >/dev/null
[ -S /run/sema-build/buildkit.sock ] || { echo 'build daemon is unavailable' >&2; exit 1; }
# An existing marker refuses an uncertain repeat on this disposable machine.
mkdir /var/lib/sema-build/attempt-started
read -r client_sha < /etc/sema-build/buildctl.sha256
exec /opt/sema-build/bin/sema-app build-worker   --transfer-stdin --scratch /var/lib/sema-build   --buildctl /opt/sema-build/bin/buildctl   --buildctl-sha256 "sha256:$client_sha"   --socket /run/sema-build/buildkit.sock
