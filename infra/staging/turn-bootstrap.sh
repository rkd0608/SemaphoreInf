#!/bin/sh
# Run on the relay as root over SSM after the window uploads the binary and token.
# Inputs are non-secret. The relay role reads only its window's token and binary.
set +x
set -eu
umask 077
export AWS_PAGER=
export AWS_CLI_AUTO_PROMPT=off

for name in RUN_ID REGION BUCKET AGENT_SHA256 TURN_HOSTNAME TURN_PRIVATE_IP TURN_PORT_RANGE TURN_ZONE_ID; do
  eval "value=\${$name:-}"
  [ -n "$value" ] || { echo "missing $name" >&2; exit 2; }
done

python3 - <<'PY'
from ipaddress import IPv4Address
from os import environ
import re


def require(valid, field):
    if not valid:
        raise SystemExit(f"invalid {field}")


require(re.fullmatch(r"[a-z][a-z0-9-]{1,31}", environ["RUN_ID"]), "RUN_ID")
require(re.fullmatch(r"[a-f0-9]{64}", environ["AGENT_SHA256"]), "AGENT_SHA256")
require(re.fullmatch(r"[a-z0-9.-]{3,63}", environ["BUCKET"]), "BUCKET")
host = environ["TURN_HOSTNAME"]
require(len(host) <= 253 and all(
    re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label)
    for label in host.split(".")
), "TURN_HOSTNAME")
ip = IPv4Address(environ["TURN_PRIVATE_IP"])
require(ip.is_private and not ip.is_loopback and not ip.is_link_local, "TURN_PRIVATE_IP")
ports = re.fullmatch(r"([0-9]{4,5})-([0-9]{4,5})", environ["TURN_PORT_RANGE"])
require(ports, "TURN_PORT_RANGE")
first, last = map(int, ports.groups())
require(1024 <= first <= last <= 65535 and not first <= 8099 <= last, "TURN_PORT_RANGE")
region = environ["REGION"]
require(re.fullmatch(r"[a-z]{2}-[a-z]+-[0-9]+", region), "REGION")
require(re.fullmatch(r"Z[A-Z0-9]{1,32}", environ["TURN_ZONE_ID"]), "TURN_ZONE_ID")
PY

runtime=/run/semaphore-turn
install -d -m 0700 "$runtime"
exec 9>"$runtime/bootstrap.lock"
flock -n 9
scratch=$(mktemp -d "$runtime/bootstrap.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM

aws s3 cp --only-show-errors --region "$REGION" "s3://$BUCKET/bootstrap/sema-app" "$scratch/sema-app"
printf '%s  %s\n' "$AGENT_SHA256" "$scratch/sema-app" | sha256sum -c - >/dev/null

# The relay's certificate comes from Let's Encrypt (DNS-01 in the run's zone); the role may only
# write this hostname's challenge record. Verify the chain against the system roots, the name,
# and that the key matches before the relay uses them.
chmod +x "$scratch/sema-app"
# Reuse the relay's certificate while it has more than 30 days left, so reruns (every release
# and reboot) do not hit Let's Encrypt's duplicate-certificate limit of 5 per hostname per week.
turn_cache=/var/lib/semaphore/turn-cert
install -d -m 0700 "$turn_cache"
turn_cert_ok=false
if [ -s "$turn_cache/cert.pem" ] && [ -s "$turn_cache/key.pem" ] &&
  openssl x509 -in "$turn_cache/cert.pem" -noout -checkend 2592000 >/dev/null 2>&1 &&
  openssl x509 -in "$turn_cache/cert.pem" -noout -checkhost "$TURN_HOSTNAME" 2>/dev/null |
  grep -q 'does match'; then
  install -m 0600 "$turn_cache/cert.pem" "$scratch/cert.pem"
  install -m 0600 "$turn_cache/key.pem" "$scratch/key.pem"
  turn_cert_ok=true
  echo "reusing the relay certificate (valid for more than 30 days)"
fi
# ACME finalize can transiently 404 on the fresh certificate resource; retry with new orders.
for turn_attempt in 1 2 3; do
  $turn_cert_ok && break
  if "$scratch/sema-app" acme-certificate --hostname "$TURN_HOSTNAME" --route53-zone-id "$TURN_ZONE_ID" \
    --cert-out "$scratch/cert.pem" --key-out "$scratch/key.pem"; then
    turn_cert_ok=true
    break
  fi
  echo "acme-certificate attempt $turn_attempt failed; retrying in 30s" >&2
  sleep 30
done
$turn_cert_ok || { echo "acme-certificate failed after 3 attempts" >&2; exit 1; }
openssl verify -verify_hostname "$TURN_HOSTNAME" -untrusted "$scratch/cert.pem" "$scratch/cert.pem" >/dev/null
openssl x509 -in "$scratch/cert.pem" -pubkey -noout >"$scratch/cert-public.pem"
openssl pkey -in "$scratch/key.pem" -pubout >"$scratch/key-public.pem"
cmp -s "$scratch/cert-public.pem" "$scratch/key-public.pem"
install -m 0600 "$scratch/cert.pem" "$turn_cache/cert.pem"
install -m 0600 "$scratch/key.pem" "$turn_cache/key.pem"

aws ssm get-parameter --region "$REGION" --with-decryption \
  --name "/semaphore/$RUN_ID/turn-control-token" --query Parameter.Value --output text >"$scratch/token"
python3 - "$scratch" <<'PY'
from pathlib import Path
import re
import sys

root = Path(sys.argv[1])
token = (root / "token").read_text().removesuffix("\n")
if not re.fullmatch(r"[a-f0-9]{64}", token):
    raise SystemExit("invalid TURN control token")
(root / "service.env").write_text(f"SEMA_TURN_CONTROL_TOKEN={token}\n")
PY

cat >"$scratch/sema-turn.service" <<UNIT
[Unit]
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
DynamicUser=yes
NoNewPrivileges=yes
EnvironmentFile=$runtime/service.env
LoadCredential=cert.pem:$runtime/cert.pem
LoadCredential=key.pem:$runtime/key.pem
ExecStart=/opt/semaphore/sema-turn turn-relay --public-host $TURN_HOSTNAME --listen-ip $TURN_PRIVATE_IP --relay-ip $TURN_PRIVATE_IP --ports $TURN_PORT_RANGE --control $TURN_PRIVATE_IP:8099 --tls-cert %d/cert.pem --tls-key %d/key.pem
Restart=on-failure
UNIT

install -d -m 0755 /opt/semaphore
install -m 0755 "$scratch/sema-app" /opt/semaphore/sema-turn.new
mv -f /opt/semaphore/sema-turn.new /opt/semaphore/sema-turn
install -m 0600 "$scratch/cert.pem" "$scratch/key.pem" "$scratch/service.env" "$runtime/"
install -m 0644 "$scratch/sema-turn.service" /etc/systemd/system/sema-turn.service
systemctl daemon-reload
systemctl restart sema-turn.service
