#!/bin/sh
# Run as root in a disposable Linux amd64 image builder. All downloaded inputs
# and distribution packages must have been pinned by its external image recipe.
# Usage: provision.sh /absolute/pinned-input-directory
# That directory holds the six binaries below and binaries.sha256.
set -eu
umask 022
[ "$(id -u)" -eq 0 ] || { echo 'provision requires root' >&2; exit 1; }
[ "$(uname -sm)" = 'Linux x86_64' ] || { echo 'provision requires Linux amd64' >&2; exit 1; }
[ "$#" -eq 1 ] || { echo 'supply the pinned input directory' >&2; exit 1; }
case "$1" in /*) ;; *) echo 'input directory must be absolute' >&2; exit 1 ;; esac
inputs=$1
recipe=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

# The pinned base must supply systemd, shadow subordinate-ID helpers, and a
# kernel that allows rootless user namespaces. Their identities join the AMI pin.
for required in useradd usermod newuidmap newgidmap systemctl sha256sum; do
  command -v "$required" >/dev/null || { echo "base image lacks $required" >&2; exit 1; }
done
# Parse the allowlist instead of letting a checksum file name arbitrary paths.
for binary in sema-app buildctl buildkitd rootlesskit slirp4netns runc; do
  [ -f "$inputs/$binary" ] && [ ! -L "$inputs/$binary" ] ||
    { echo "missing regular input $binary" >&2; exit 1; }
  expected=$(awk -v file="$binary" '$2 == file && length($1) == 64 && $1 !~ /[^0-9a-f]/ {print $1}' "$inputs/binaries.sha256")
  [ "${#expected}" -eq 64 ] || { echo "missing unique digest for $binary" >&2; exit 1; }
  printf '%s  %s\n' "$expected" "$inputs/$binary" | sha256sum --check - >/dev/null
done
if id semabuild >/dev/null 2>&1; then
  echo 'build account already exists; provision only a fresh image' >&2
  exit 1
fi
for ranges in /etc/subuid /etc/subgid; do
  if [ -f "$ranges" ] && ! awk -F: '$2 <= 165535 && $2 + $3 > 100000 {overlap=1} END {exit overlap}' "$ranges"; then
    echo 'base image already uses the selected subordinate ID range' >&2
    exit 1
  fi
done
useradd --system --user-group --create-home --home-dir /var/lib/sema-build --shell /bin/sh semabuild
# The fresh pinned base must reserve this range for its only build account.
usermod --add-subuids 100000-165535 --add-subgids 100000-165535 semabuild
install -d -m 0755 /opt/sema-build/bin /etc/sema-build
: > /etc/sema-build/binaries.sha256
for binary in sema-app buildctl buildkitd rootlesskit slirp4netns runc; do
  install -o root -g root -m 0755 "$inputs/$binary" "/opt/sema-build/bin/$binary"
  sha256sum "/opt/sema-build/bin/$binary" >> /etc/sema-build/binaries.sha256
done
sha256sum /opt/sema-build/bin/buildctl | awk '{print $1}' > /etc/sema-build/buildctl.sha256
chmod 0644 /etc/sema-build/binaries.sha256 /etc/sema-build/buildctl.sha256
install -o root -g root -m 0755 "$recipe/run-attempt.sh" /opt/sema-build/run-attempt
install -o root -g root -m 0644 "$recipe/buildkit.service" /etc/systemd/system/sema-buildkit.service
chown semabuild:semabuild /var/lib/sema-build
chmod 0700 /var/lib/sema-build
systemctl daemon-reload
systemctl enable sema-buildkit.service
