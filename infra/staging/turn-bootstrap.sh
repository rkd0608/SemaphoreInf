#!/bin/sh
# Run on the relay as root over SSM after the window uploads the binary and token.
# Inputs are non-secret. The relay role reads only its window's token and binary.
set +x
set -eu
umask 077
export AWS_PAGER=
export AWS_CLI_AUTO_PROMPT=off

for name in RUN_ID REGION BUCKET AGENT_SHA256 TURN_HOSTNAME TURN_PRIVATE_IP TURN_PORT_RANGE TURN_CERTIFICATE_ARN; do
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
require(re.fullmatch(rf"arn:aws:acm:{region}:[0-9]{{12}}:certificate/[a-f0-9-]{{36}}",
                     environ["TURN_CERTIFICATE_ARN"]), "TURN_CERTIFICATE_ARN")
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

openssl rand -hex -out "$scratch/passphrase.hex" 32
tr -d '\n' <"$scratch/passphrase.hex" >"$scratch/passphrase"
aws acm export-certificate --region "$REGION" --certificate-arn "$TURN_CERTIFICATE_ARN" \
  --passphrase "fileb://$scratch/passphrase" --output json >"$scratch/export.json"

python3 - "$scratch" <<'PY'
import json
from pathlib import Path
import sys

root = Path(sys.argv[1])
response = json.loads((root / "export.json").read_bytes())
for field, filename in (
    ("Certificate", "leaf.pem"),
    ("CertificateChain", "chain.pem"),
    ("PrivateKey", "encrypted.pem"),
):
    (root / filename).write_text(response[field].strip() + "\n")
PY

openssl verify -verify_hostname "$TURN_HOSTNAME" -untrusted "$scratch/chain.pem" "$scratch/leaf.pem" >/dev/null
openssl pkey -in "$scratch/encrypted.pem" -passin "file:$scratch/passphrase" -out "$scratch/key.pem"
openssl x509 -in "$scratch/leaf.pem" -pubkey -noout >"$scratch/cert-public.pem"
openssl pkey -in "$scratch/key.pem" -pubout >"$scratch/key-public.pem"
cmp -s "$scratch/cert-public.pem" "$scratch/key-public.pem"
cat "$scratch/leaf.pem" "$scratch/chain.pem" >"$scratch/cert.pem"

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
