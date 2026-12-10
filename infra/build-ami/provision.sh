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
for required in useradd usermod newuidmap newgidmap systemctl sha256sum ssh-keygen sshd nft python3; do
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
python3 - "$inputs" <<'PY'
import ipaddress, pathlib, sys
p = pathlib.Path(sys.argv[1])
ip = ipaddress.IPv4Address((p / 'transfer-ipv4').read_text().strip())
if not ip.is_private or ip.is_loopback or ip.is_link_local:
    raise SystemExit('transfer-ipv4 must be a private routed IPv4 address')
dns = ipaddress.IPv4Address((p / 'dns-ipv4').read_text().strip())
if not dns.is_private or dns.is_loopback or dns.is_link_local:
    raise SystemExit('dns-ipv4 must be the private VPC resolver IPv4 address')
key = (p / 'supervisor.pub').read_text().strip()
if len(key.split()) != 2 or key.split()[0] != 'ssh-ed25519':
    raise SystemExit('supply one uncommented Ed25519 supervisor public key')
PY
ssh-keygen -l -f "$inputs/supervisor.pub" >/dev/null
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
usermod --password '*' semabuild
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
install -o root -g root -m 0755 "$recipe/bootstrap.sh" /opt/sema-build/bootstrap
install -o root -g root -m 0644 "$recipe/bootstrap.service" /etc/systemd/system/sema-build-bootstrap.service
printf 'restrict,command="/opt/sema-build/run-attempt" %s\n' "$(cat "$inputs/supervisor.pub")" > /etc/sema-build/authorized_keys
chmod 0644 /etc/sema-build/authorized_keys
cat > /etc/sema-build/sshd_config <<'EOF'
Port 22
HostKey /etc/sema-build/ssh/host_key
AuthorizedKeysFile /etc/sema-build/authorized_keys
AllowUsers semabuild
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
AllowAgentForwarding no
AllowTcpForwarding no
X11Forwarding no
PermitTunnel no
PermitTTY no
MaxSessions 1
LogLevel ERROR
EOF
uid=$(id -u semabuild)
transfer=$(cat "$inputs/transfer-ipv4")
resolver=$(cat "$inputs/dns-ipv4")
cat > /etc/sema-build/egress.nft <<EOF
table inet sema_build {
 chain output {
  type filter hook output priority 0; policy accept;
  meta skuid $uid ct state established,related accept
  meta skuid $uid ip daddr $transfer tcp dport 443 accept
  meta skuid $uid ip daddr $resolver udp dport 53 accept
  meta skuid $uid ip daddr $resolver tcp dport 53 accept
  meta skuid $uid ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/4, 240.0.0.0/4 } reject
  meta skuid $uid meta nfproto ipv6 reject
 }
}
EOF
# Rootless builds must not depend on a host-loopback DNS stub.
rm -f /etc/resolv.conf
printf 'nameserver %s\n' "$resolver" > /etc/resolv.conf
# No generic listener may race the forced-command build input channel.
systemctl disable ssh.service ssh.socket sshd.service 2>/dev/null || true
mkdir -p /etc/cloud
touch /etc/cloud/cloud-init.disabled
rm -f /etc/ssh/ssh_host_*key*
systemctl daemon-reload
systemctl enable sema-build-bootstrap.service sema-buildkit.service
