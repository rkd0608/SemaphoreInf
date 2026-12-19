#!/bin/sh
# Root on a disposable staging node. The window supplies non-secret metadata in
# the environment. RDS and the role's SSM SecureString supply runtime secrets.
set +x
set -eu
umask 077
export AWS_PAGER=
export AWS_CLI_AUTO_PROMPT=off

for name in RUN_ID REGION BUCKET AGENT_SHA256 RDS_CA_SHA256 DB_ADDRESS DB_SECRET_ARN NODE_NAME SERVICE_IP; do
  eval "value=\${$name:-}"
  [ -n "$value" ] || { echo "missing $name" >&2; exit 2; }
done
case "$NODE_NAME" in
  api|api-b) role=api ;;
  controller|controller-b) role=controller ;;
  gateway-a|gateway-b) role=gateway ;;
  *) echo 'invalid staging node' >&2; exit 2 ;;
esac

runtime=/run/semaphore-service
install -d -m 0700 "$runtime"
exec 9>"$runtime/bootstrap.lock"
flock -n 9
scratch=$(mktemp -d "$runtime/bootstrap.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM

aws s3 cp --only-show-errors --region "$REGION" "s3://$BUCKET/bootstrap/sema-app" "$scratch/sema-app"
aws s3 cp --only-show-errors --region "$REGION" "s3://$BUCKET/bootstrap/rds-ca.pem" "$scratch/rds-ca.pem"
printf '%s  %s\n' "$AGENT_SHA256" "$scratch/sema-app" "$RDS_CA_SHA256" "$scratch/rds-ca.pem" |
  sha256sum --strict -c - >/dev/null

aws secretsmanager get-secret-value --region "$REGION" --secret-id "$DB_SECRET_ARN" \
  --query SecretString --output text >"$scratch/db.json"
aws ssm get-parameter --region "$REGION" --name "/semaphore/$RUN_ID/$role-runtime" --with-decryption \
  --query Parameter.Value --output text >"$scratch/role.json"
if [ "$role" = gateway ]; then
  aws ssm get-parameter --region "$REGION" --name "/semaphore/$RUN_ID/turn-control-token" --with-decryption \
    --query Parameter.Value --output text >"$scratch/token"
fi
# A fleet run (R6): the Nebius secrets and the pinned, credential-free catalog files.
if python3 -c 'import json, sys; sys.exit(0 if "fleet" in json.load(open(sys.argv[1])) else 1)' \
    "$scratch/role.json"; then
  aws ssm get-parameter --region "$REGION" --name "/semaphore/$RUN_ID/nebius-runtime" --with-decryption \
    --query Parameter.Value --output text >"$scratch/nebius.json"
  for file in providers.json nebius-profile.json; do
    aws s3 cp --only-show-errors --region "$REGION" "s3://$BUCKET/bootstrap/$file" "$scratch/$file"
  done
fi

python3 - "$scratch" "$role" <<'PY'
from ipaddress import IPv4Address
import hashlib
import json
from os import environ
from pathlib import Path
import re
import sys
from urllib.parse import quote, urlsplit

root = Path(sys.argv[1])
role = sys.argv[2]
settings = json.loads((root / "role.json").read_bytes())
db = json.loads((root / "db.json").read_bytes())
worker = set("""
SEMA_WORKER_EC2_REGION SEMA_WORKER_EC2_ACCOUNT SEMA_WORKER_EC2_AMI
SEMA_WORKER_EC2_ZONE SEMA_WORKER_EC2_TYPE SEMA_WORKER_EC2_SUBNET
SEMA_WORKER_EC2_VPC SEMA_WORKER_EC2_INSTANCE_PROFILE SEMA_WORKER_EC2_SECURITY_GROUP
SEMA_EC2_INGRESS_PORT SEMA_EC2_ICE_UDP_PORT
""".split())
worker_launcher = set("""
SEMA_EC2_CONTROL_URL SEMA_EC2_AGENT_PATH SEMA_EC2_AGENT_SHA256 SEMA_EC2_APP_PORT
SEMA_EC2_DETAILED_MONITORING
""".split())
# The console's ClickHouse (ADR-101), on the run's analytics host.
analytics = set("""
SEMA_CLICKHOUSE_USER SEMA_CLICKHOUSE_PASSWORD
""".split())
required = {
    "api": analytics | set("""
        SEMA_APP_ADMIN_TOKEN SEMA_APP_SECRET_KEY SEMA_APP_ORG_SECRET_KEY
        SEMA_OIDC_ISSUER SEMA_OIDC_CLIENT_ID SEMA_OIDC_CLIENT_SECRET
        SEMA_OIDC_PILOT_SUBJECTS SEMA_PUBLIC_ORIGIN
    """.split()),
    "gateway": set(),
    "controller": set(analytics),
}
file_names = {
    "api": {"ca.pem", "ca-key.pem"},
    "gateway": {"ca.pem", "gateway.pem", "gateway-key.pem"},
    "controller": set(),
}

def require(valid, label):
    if not valid:
        raise SystemExit(f"invalid {label}")

values = settings["environment"]
# A fleet (R6): the controller places workers on AWS and Nebius from a provider catalog, and
# the API verifies Nebius workers and signs their grants from the Nebius copy.
fleet = settings.get("fleet")
require(fleet is None or role in ("api", "controller"), "fleet settings outside the API and controller")
ec2_workers = fleet is None
if fleet is not None:
    # The invariant is self-consistency: the profiles the controller is told must be exactly
    # the pinned catalog's names. A literal list here rejected the first GPU fleet twice
    # (R7 runs s5-20261123-0411/1221: nebius-l40s alone, no aws-cpu).
    profiles = json.loads((root / "providers.json").read_bytes())["profiles"]
    catalog_profiles = [p["name"] for p in profiles]
    ec2_workers = any(p["provider"] == "ec2" for p in profiles)
    require(
        set(fleet) <= {"catalog_sha256", "profiles", "nebius_profile_sha256"}
        and fleet.get("profiles") == catalog_profiles,
        "fleet settings",
    )

    def pinned(name, digest, label):
        require(isinstance(digest, str) and re.fullmatch(r"[a-f0-9]{64}", digest)
                and hashlib.sha256((root / name).read_bytes()).hexdigest() == digest, label)

    pinned("providers.json", fleet.get("catalog_sha256"), "provider catalog digest")
    if role == "api":
        pinned("nebius-profile.json", fleet.get("nebius_profile_sha256"), "Nebius worker profile digest")
    nebius = json.loads((root / "nebius.json").read_bytes())
    require(set(nebius) == {"service_account", "launch_key", "store_access_key", "store_secret_key"}
            and re.fullmatch(r"[0-9a-f]{64}", nebius["launch_key"])
            and all(isinstance(nebius[k], str) and nebius[k] for k in nebius), "Nebius runtime secret")
    json.loads(nebius["service_account"])
    (root / "nebius-sa.json").write_text(nebius["service_account"])
if ec2_workers and role in ("api", "controller"):
    required[role].update(worker)
    if role == "controller":
        required[role].update(worker_launcher)
if "SEMA_PUBLIC_ARTIFACT_HOSTS" in values:
    # Hugging Face and the CDN hosts it redirects large files to; files are hash-pinned.
    public_hosts = values["SEMA_PUBLIC_ARTIFACT_HOSTS"].split(",")
    require(role == "api" and "huggingface.co" in public_hosts and all(
        host == "huggingface.co"
        or re.fullmatch(r"[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*\.hf\.co", host)
        for host in public_hosts), "public artifact source")
    required["api"].add("SEMA_PUBLIC_ARTIFACT_HOSTS")
if "SEMA_API_ORIGIN" in values:
    # A separate public API host beside the console (api.semafore.app, console.semafore.app).
    api_origin = urlsplit(values["SEMA_API_ORIGIN"])
    require(role == "api" and api_origin.scheme == "https" and api_origin.hostname
            and values["SEMA_API_ORIGIN"] == f"https://{api_origin.netloc}"
            and values["SEMA_API_ORIGIN"] != values.get("SEMA_PUBLIC_ORIGIN"), "API origin")
    required["api"].add("SEMA_API_ORIGIN")
if "SEMA_OIDC_CONNECTIONS" in values:
    # Auth0 sign-in buttons: console provider name to connection name, at most eight.
    connections = json.loads(values["SEMA_OIDC_CONNECTIONS"])
    require(role == "api" and isinstance(connections, dict) and 0 < len(connections) <= 8
            and all(re.fullmatch(r"[a-z0-9-]{1,32}", k) and isinstance(v, str)
                    and re.fullmatch(r"[A-Za-z0-9_-]{1,128}", v) for k, v in connections.items()),
            "sign-in connections")
    required["api"].add("SEMA_OIDC_CONNECTIONS")
if "SEMA_OIDC_OPEN_SIGNUP" in values:
    # Anyone who signs up may create an organization; absent keeps the pilot subject list.
    require(role == "api" and values["SEMA_OIDC_OPEN_SIGNUP"] == "true", "open sign-up")
    required["api"].add("SEMA_OIDC_OPEN_SIGNUP")
require(set(values) == required[role], "role environment fields")
if environ.get("SERVICE_LOG_GROUP"):
    values.update({
        "SEMA_LOG_FORMAT": "json",
        "SEMA_LOG_ENVIRONMENT": "staging",
        "SEMA_LOG_SERVICE": environ["NODE_NAME"],
        "SEMA_LOG_RELEASE_SHA256": environ["AGENT_SHA256"],
    })
if fleet is not None:
    values.update({
        "SEMA_NEBIUS_LAUNCH_KEY": nebius["launch_key"],
        "SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY": nebius["store_access_key"],
        "SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY": nebius["store_secret_key"],
    })
require(values.get("SEMA_EC2_DETAILED_MONITORING", "1") == "1", "detailed monitoring flag")
files = settings.get("files", {})
require(set(files) == file_names[role], "role credential files")
hostname = environ["DB_ADDRESS"]
require(re.fullmatch(r"[a-z0-9.-]+", hostname), "database hostname")
run_id = environ["RUN_ID"]
require(re.fullmatch(r"[a-z][a-z0-9-]{1,31}", run_id), "run ID")
private_ip = IPv4Address(environ["SERVICE_IP"])
require(private_ip.is_private and not private_ip.is_loopback and not private_ip.is_link_local,
        "service IP")
values["SEMA_APP_DSN"] = (
    f"postgresql://{quote(db['username'], safe='')}:{quote(db['password'], safe='')}"
    f"@{hostname}:5432/sema?sslmode=verify-full&sslrootcert=/opt/semaphore/rds-ca.pem"
)
pool_max = settings.get("database_pool_max_conns")
if pool_max is not None:
    require(type(pool_max) is int and 10 <= pool_max <= 100, "database pool connection limit")
    values["SEMA_APP_DSN"] += f"&pool_max_conns={pool_max}&application_name=sema-{environ['NODE_NAME']}"
credentials = {}
clickhouse = ""
if role in ("api", "controller"):
    url = urlsplit(settings["clickhouse_url"])
    require(url.scheme == "http" and url.port == 8123 and url.path == "" and not url.query
            and not url.fragment and url.username is None and url.hostname
            and url.netloc == f"{url.hostname}:8123"
            and IPv4Address(url.hostname).is_private, "private ClickHouse URL")
    require(values["SEMA_CLICKHOUSE_USER"] == "sema"
            and re.fullmatch(r"[a-f0-9]{64}", values["SEMA_CLICKHOUSE_PASSWORD"]),
            "ClickHouse credentials")
    clickhouse = f" --clickhouse-url {url.geturl()} --clickhouse-database sema"
else:
    require("clickhouse_url" not in settings, "ClickHouse URL outside the API and controller")
# CORE-02e: the API seals new organization secret versions through the run's KMS key.
kms_key = settings.get("secret_kms_key_arn")
require(kms_key is None or role == "api", "secret KMS key outside the API")
if kms_key is not None:
    region = re.escape(environ["REGION"])
    require(isinstance(kms_key, str) and re.fullmatch(
        rf"arn:aws:kms:{region}:[0-9]{{12}}:key/[0-9a-f]{{8}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{12}}",
        kms_key), "secret KMS key ARN")
    values["SEMA_APP_ORG_SECRET_KMS_KEY_ARN"] = kms_key
    values["SEMA_SECRET_KMS_CREDENTIALS"] = "instance-role"
if role == "api":
    command = "api --listen 127.0.0.1:8080 --hosted-organizations"
    link_gateways = settings.get("worker_link_gateways")
    if link_gateways is not None:
        require(isinstance(link_gateways, list) and link_gateways
                and all(isinstance(address, str) and re.fullmatch(
                    r"[a-z0-9][a-z0-9.-]*\.elb\.[a-z]{2}-[a-z]+-[0-9]\.amazonaws\.com:1844[45]", address)
                    for address in link_gateways)
                and len(set(link_gateways)) == len(link_gateways), "worker link gateways")
        values["SEMA_WORKER_LINK_GATEWAYS"] = ",".join(link_gateways)
    values.update({
        "SEMA_ARTIFACT_S3_BUCKET": environ["BUCKET"],
        "SEMA_ARTIFACT_S3_REGION": environ["REGION"],
        "SEMA_ARTIFACT_S3_ENDPOINT": f"https://s3.{environ['REGION']}.amazonaws.com",
        "SEMA_ARTIFACT_S3_CREDENTIALS": "instance-role",
        "SEMA_WORKER_EC2_CREDENTIALS": "instance-role",
        "SEMA_SSM_CREDENTIALS": "instance-role",
        # The API prepares imported and uploaded weights itself (no operator step), one revision
        # at a time. It streams and hashes them, keeping no copy (ADR-141 amendment 2026-12-17),
        # so the 80 GB root volume does not bound the cap; the platform ceiling of 128 GiB does.
        # The state directory stays for cleanup of scratch left by older binaries.
        "SEMA_ARTIFACT_PREPARATION_ROOT": "/var/lib/sema-artifact-preparation",
        "SEMA_ARTIFACT_PREPARATION_MAX_BYTES": str(128 << 30),
    })
    credentials = {"SEMA_WORKER_INGRESS_CA_CERT": "ca.pem", "SEMA_WORKER_INGRESS_CA_KEY": "ca-key.pem"}
elif role == "gateway":
    # One relay URL, or several comma-separated (one per zone, hardening E15).
    relay_urls = settings["turn_control_url"].split(",")
    require(1 <= len(relay_urls) <= 2 and len(set(relay_urls)) == len(relay_urls), "relay URL count")
    for raw_url in relay_urls:
        relay = urlsplit(raw_url)
        require(relay.hostname and relay.scheme == "http" and relay.port == 8099
                and relay.path == "" and not relay.query and not relay.fragment
                and relay.username is None and relay.netloc == f"{relay.hostname}:8099"
                and IPv4Address(relay.hostname).is_private, "private relay URL")
    token = (root / "token").read_text().removesuffix("\n")
    require(re.fullmatch(r"[a-f0-9]{64}", token), "TURN control token")
    values["SEMA_TURN_CONTROL_TOKEN"] = token
    command = (f"durable-gateway --id {environ['NODE_NAME']}-{run_id} --listen {private_ip}:8081"
               f" --session-grants --turn-control-url {','.join(relay_urls)}"
               " --allowed-origins http://127.0.0.1:8783"
               # ADR-094: two 5 s balancer checks, then the target group's 30 s drain.
               " --readiness-wait 10s --drain-timeout 30s")
    # Plan 24 A1: a benchmark stack's gateways report setup stages as Server-Timing.
    server_timing = settings.get("server_timing", False)
    require(type(server_timing) is bool, "server timing setting")
    if server_timing:
        command += " --server-timing"
    admission_mode = settings.get("admission_mode", "go")
    require(admission_mode in ("go", "function"), "admission mode")
    if admission_mode == "function":
        command += " --admission function"
    capacity_wakeups = settings.get("capacity_wakeups", False)
    require(type(capacity_wakeups) is bool, "capacity wakeup setting")
    if capacity_wakeups:
        command += " --capacity-wakeups"
    worker_links = settings.get("worker_links", False)
    require(type(worker_links) is bool, "worker link setting")
    if worker_links:
        command += f" --worker-path link --worker-link-listen {private_ip}:18444"
    credentials = {"SEMA_GATEWAY_INGRESS_CA": "ca.pem", "SEMA_GATEWAY_INGRESS_CERT": "gateway.pem",
                   "SEMA_GATEWAY_INGRESS_KEY": "gateway-key.pem"}
else:
    price = settings["instance_hourly_cost_micros"]
    require(type(price) is int and price > 0, "worker hourly price")
    if ec2_workers:
        values["SEMA_EC2_LAUNCHER_CREDENTIALS"] = "instance-role"
    # A fleet controller reads the platform bundle and mirrors images for placement copies.
    values.update({
        "SEMA_ARTIFACT_S3_BUCKET": environ["BUCKET"],
        "SEMA_ARTIFACT_S3_REGION": environ["REGION"],
        "SEMA_ARTIFACT_S3_ENDPOINT": f"https://s3.{environ['REGION']}.amazonaws.com",
        "SEMA_ARTIFACT_S3_CREDENTIALS": "instance-role",
        "SEMA_WORKER_EC2_CREDENTIALS": "instance-role",
    })
    # The image mirror authenticates to ECR only with a region (cmd/sema-app/registry_auth.go);
    # a GPU-only fleet has no EC2 worker settings, so without this every copy got 401 (M0
    # run s5-20261214-0317-8d36).
    values.setdefault("SEMA_WORKER_EC2_REGION", environ["REGION"])
    if fleet is None:
        command = (f"controller --id controller-{run_id} --cluster {run_id} --leader-id {environ['NODE_NAME']} --provider ec2"
                   f" --max-allocations 2 --instance-hourly-cost-micros {price}")
    else:
        # Prices and caps are in the catalog (ADR-106).
        command = (f"controller --id controller-{run_id} --cluster {run_id} --leader-id {environ['NODE_NAME']}"
                   " --provider-catalog /opt/semaphore/providers.json"
                   f" --provider-profile {','.join(fleet['profiles'])} --max-allocations 2")

if fleet is not None:
    credentials["SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"] = "nebius-sa.json"
    if role == "api":
        values.update({
            "SEMA_ARTIFACT_PLACEMENT_CATALOG": "/opt/semaphore/providers.json",
            "SEMA_WORKER_NEBIUS_PROFILE_FILE": "/opt/semaphore/nebius-profile.json",
        })

with (root / "service.env").open("w") as env:
    for key, value in sorted(values.items()):
        require(isinstance(value, str) and not any(c in value for c in "\n\r\0"), key)
        escaped = value.replace("\\", "\\\\").replace('"', '\\"').replace("$", "\\$").replace("`", "\\`")
        env.write(f'{key}="{escaped}"\n')
for name, material in files.items():
    (root / name).write_text(material)

unit = [
    "[Unit]", "After=network-online.target", "Wants=network-online.target",
    "[Service]", "Type=exec", "DynamicUser=yes", "NoNewPrivileges=yes",
    "EnvironmentFile=/run/semaphore-service/service.env",
    "WorkingDirectory=/opt/semaphore",
]
for name, filename in credentials.items():
    unit.extend((f"LoadCredential={filename}:/run/semaphore-service/{filename}",
                 f"Environment={name}=%d/{filename}"))
unit.extend((f"ExecStart=/opt/semaphore/sema-app {command}{clickhouse}"
              " --metrics-listen 127.0.0.1:9100",
             "Restart=on-failure"))
if role == "api":
    # Public imports stage one complete file. AL2023 mounts /tmp as tmpfs,
    # which can be smaller than a model shard even with ample root disk space.
    unit.extend(("StateDirectory=sema-artifact-preparation sema-artifact-import",
                 "StateDirectoryMode=0700",
                 "Environment=TMPDIR=/var/lib/sema-artifact-import"))
if role == "gateway":
    # Readiness wait 10 s + drain 30 s + closing sessions and leaving the directory.
    unit.append("TimeoutStopSec=75")
(root / "sema-stage.service").write_text("\n".join(unit) + "\n")
PY

install -d -m 0755 /opt/semaphore
install -m 0755 "$scratch/sema-app" /opt/semaphore/sema-app.new
mv -f /opt/semaphore/sema-app.new /opt/semaphore/sema-app
install -m 0644 "$scratch/rds-ca.pem" /opt/semaphore/rds-ca.pem
install -m 0600 "$scratch/service.env" "$runtime/service.env"
for pem in "$scratch"/ca*.pem "$scratch"/gateway*.pem; do
  if [ -f "$pem" ]; then install -m 0600 "$pem" "$runtime/"; fi
done
if [ -f "$scratch/nebius-sa.json" ]; then install -m 0600 "$scratch/nebius-sa.json" "$runtime/"; fi
for file in providers.json nebius-profile.json; do
  if [ -f "$scratch/$file" ]; then install -m 0644 "$scratch/$file" "/opt/semaphore/$file"; fi
done
install -m 0644 "$scratch/sema-stage.service" /etc/systemd/system/sema-stage.service

if [ -n "${SERVICE_LOG_GROUP:-}" ]; then
  [ "$SERVICE_LOG_GROUP" = "/semaphore/staging/$RUN_ID/$role" ] ||
    { echo 'invalid staging service log group' >&2; exit 2; }
  dnf install -y amazon-cloudwatch-agent logrotate
  # The agent's journald input wraps each entry as {"body":{"MESSAGE":"..."}}, which hides the
  # service's own JSON from metric filters ($.msg, $.level, $.gpu_allocations_unready). Ship the
  # service's lines unwrapped instead: follow its journal with -o cat (the message only) into a
  # size-rotated file. The cursor file resumes exactly where it stopped, so a restart neither
  # loses nor repeats lines. The journal keeps its own copy for journalctl on the host.
  install -d -m 0750 /var/log/sema /var/lib/sema-log
  cat >/etc/systemd/system/sema-log-export.service <<'UNIT'
[Unit]
Description=Copy sema-stage.service log lines, unwrapped, for the CloudWatch agent
After=systemd-journald.service

[Service]
ExecStart=/bin/sh -c 'exec journalctl -u sema-stage.service -f -o cat --cursor-file=/var/lib/sema-log/cursor >>/var/log/sema/service.log'
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
  cat >/etc/logrotate.d/sema-service <<'ROTATE'
/var/log/sema/service.log {
  size 100M
  rotate 2
  copytruncate
  missingok
  notifempty
}
ROTATE
  systemctl daemon-reload
  systemctl enable --now sema-log-export.service
  python3 - "$scratch/cloudwatch.json" <<'PY'
import json
import os
from pathlib import Path
import sys

config = {
    "agent": {"region": os.environ["REGION"]},
    "logs": {"logs_collected": {"files": {"collect_list": [{
        "file_path": "/var/log/sema/service.log",
        "log_group_name": os.environ["SERVICE_LOG_GROUP"],
        "log_stream_name": os.environ["NODE_NAME"] + "-{instance_id}",
    }]}}},
}
Path(sys.argv[1]).write_text(json.dumps(config))
PY
  /opt/aws/amazon-cloudwatch-agent/bin/amazon-cloudwatch-agent-ctl \
    -a fetch-config -m ec2 -s -c "file:$scratch/cloudwatch.json"
  # fetch-config restarts the agent; wait for it rather than racing its "activating" state.
  i=0
  until systemctl is-active --quiet amazon-cloudwatch-agent; do
    i=$((i + 1))
    if [ "$i" -ge 60 ]; then
      echo "amazon-cloudwatch-agent did not become active" >&2
      exit 1
    fi
    sleep 1
  done
fi

if [ "$role" = api ]; then
  # Only this API node migrates. The window must start other roles after this.
  install -d -m 0755 /opt/semaphore/infra
  aws s3 cp --only-show-errors --region "$REGION" --recursive \
    "s3://$BUCKET/bootstrap/migrations/" /opt/semaphore/infra/migrations/
  # systemd-run sends the migrate output to the journal, which dies with the instance;
  # dump it on failure so an SSM-run migration failure is diagnosable.
  if ! systemd-run --quiet --wait --collect --property="EnvironmentFile=$runtime/service.env" \
    --property=WorkingDirectory=/opt/semaphore /opt/semaphore/sema-app migrate
  then
    echo "sema-app migrate failed; its journal output:" >&2
    journalctl --no-pager -o cat 2>/dev/null |
      grep -iE "migrat|sema|error|fatal|panic|psql|refus|denied" |
      tail -40 >&2 || echo "(the journal had no matching lines)" >&2
    exit 1
  fi
  if [ "${VERIFY_IDLE_TX_DEFAULT:-0}" = 1 ]; then
    idle_default=$(systemd-run --quiet --pipe --wait --collect \
      --property="EnvironmentFile=$runtime/service.env" \
      /opt/semaphore/sema-app db-idle-default)
    printf 'SEMA_IDLE_TX_DEFAULT=%s\n' "$idle_default"
  fi
  cat >/etc/systemd/system/sema-stage-api-proxy.socket <<UNIT
[Socket]
ListenStream=$SERVICE_IP:8080
UNIT
  cat >/etc/systemd/system/sema-stage-api-proxy.service <<'UNIT'
[Service]
DynamicUser=yes
NoNewPrivileges=yes
ExecStart=/usr/lib/systemd/systemd-socket-proxyd 127.0.0.1:8080
UNIT
fi

if [ "${VERIFY_DATABASE_SETTINGS:-0}" = 1 ]; then
  database_settings=$(systemd-run --quiet --pipe --wait --collect \
    --property="EnvironmentFile=$runtime/service.env" \
    /opt/semaphore/sema-app db-settings)
  printf 'SEMA_DATABASE_SETTINGS=%s\n' "$database_settings"
fi

systemctl daemon-reload
systemctl restart sema-stage.service
if [ "$role" = api ]; then
  # systemd refuses to start a socket whose service is still active. Stopping the service alone
  # races with load balancer health checks, which reactivate it through the socket, so stop
  # both in one job and then start the socket (it starts the service on demand).
  systemctl stop sema-stage-api-proxy.socket sema-stage-api-proxy.service
  systemctl start sema-stage-api-proxy.socket
fi
