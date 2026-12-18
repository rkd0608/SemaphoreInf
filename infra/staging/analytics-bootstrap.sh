#!/bin/sh
# Root on the disposable staging analytics node: the console's ClickHouse (ADR-101).
# The window supplies non-secret metadata in the environment; the role's SSM SecureString
# holds only the SHA-256 of the password the API and controller use. The image is the
# frozen pack's digest-pinned archive, so nothing is pulled from a registry at run time.
set +x
set -eu
umask 077
export AWS_PAGER=
export AWS_CLI_AUTO_PROMPT=off

for name in RUN_ID REGION BUCKET CLICKHOUSE_SHA256 SERVICE_IP; do
  eval "value=\${$name:-}"
  [ -n "$value" ] || { echo "missing $name" >&2; exit 2; }
done
case "$SERVICE_IP" in
  10.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*|192.168.*) ;;
  *) echo 'invalid analytics IP' >&2; exit 2 ;;
esac

runtime=/run/semaphore-analytics
install -d -m 0700 "$runtime"
exec 9>"$runtime/bootstrap.lock"
flock -n 9
scratch=$(mktemp -d "$runtime/bootstrap.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM

aws s3 cp --only-show-errors --region "$REGION" "s3://$BUCKET/bootstrap/clickhouse.tar" "$scratch/clickhouse.tar"
printf '%s  %s\n' "$CLICKHOUSE_SHA256" "$scratch/clickhouse.tar" | sha256sum --strict -c - >/dev/null
hash=$(aws ssm get-parameter --region "$REGION" --name "/semaphore/$RUN_ID/analytics-runtime" \
  --with-decryption --query Parameter.Value --output text |
  python3 -c 'import json, re, sys
value = json.load(sys.stdin)
assert set(value) == {"password_sha256"} and re.fullmatch(r"[a-f0-9]{64}", value["password_sha256"])
print(value["password_sha256"])')

dnf install -y -q docker >/dev/null
systemctl enable --now docker >/dev/null
image=$(docker load -q -i "$scratch/clickhouse.tar" | sed -n 's/^Loaded image: //p')
[ "$image" = sema-staging/clickhouse:24.8 ] || { echo 'unexpected ClickHouse image' >&2; exit 1; }

conf=/etc/semaphore-clickhouse
install -d -m 0755 "$conf" /var/lib/semaphore-clickhouse
# Writable only by the ClickHouse server (uid 101 in its image); root uploads it.
install -d -m 0750 -o 101 -g 101 /var/lib/semaphore-clickhouse-backups
cat >"$conf/low-memory.xml" <<'XML'
<!-- Staging ClickHouse (ADR-101) on a 2 GiB t2.small: small caches, quiet logs, no system log
     tables. The console's events and per-minute rollups are a few thousand rows per run. -->
<clickhouse>
    <logger>
        <level>warning</level>
        <console>true</console>
    </logger>
    <max_server_memory_usage_to_ram_ratio>0.6</max_server_memory_usage_to_ram_ratio>
    <mark_cache_size>268435456</mark_cache_size>
    <index_mark_cache_size>67108864</index_mark_cache_size>
    <uncompressed_cache_size>16777216</uncompressed_cache_size>
    <max_concurrent_queries>32</max_concurrent_queries>
    <query_log remove="1"/>
    <query_thread_log remove="1"/>
    <query_views_log remove="1"/>
    <part_log remove="1"/>
    <trace_log remove="1"/>
    <metric_log remove="1"/>
    <asynchronous_metric_log remove="1"/>
    <opentelemetry_span_log remove="1"/>
    <processors_profile_log remove="1"/>
    <asynchronous_insert_log remove="1"/>
    <backup_log remove="1"/>
    <!-- Hardening E16: the daily backup writes here; the host ships it to S3. -->
    <backups>
        <allowed_disk>default</allowed_disk>
        <allowed_path>/backups/</allowed_path>
    </backups>
    <blob_storage_log remove="1"/>
</clickhouse>
XML
cat >"$conf/users.xml" <<'XML'
<!-- Staging ClickHouse users (ADR-101). The API and controller sign in as sema with the
     password whose SHA-256 the bootstrap substitutes; default answers only inside the host. -->
<clickhouse>
    <users>
        <sema>
            <password_sha256_hex>@PASSWORD_SHA256@</password_sha256_hex>
            <networks>
                <ip>::/0</ip>
            </networks>
            <profile>default</profile>
            <quota>default</quota>
        </sema>
        <default>
            <networks replace="replace">
                <ip>::1</ip>
                <ip>127.0.0.1</ip>
            </networks>
        </default>
    </users>
    <profiles>
        <default>
            <max_memory_usage>536870912</max_memory_usage>
            <max_threads>2</max_threads>
        </default>
    </profiles>
</clickhouse>
XML
sed -i "s/@PASSWORD_SHA256@/$hash/" "$conf/users.xml"
chmod 0644 "$conf/low-memory.xml" "$conf/users.xml"

docker rm -f clickhouse >/dev/null 2>&1 || true
docker run -d --name clickhouse --restart unless-stopped \
  --ulimit nofile=262144:262144 \
  -e CLICKHOUSE_SKIP_USER_SETUP=1 \
  -p "$SERVICE_IP:8123:8123" \
  -v "$conf/low-memory.xml:/etc/clickhouse-server/config.d/zz-low-memory.xml:ro" \
  -v "$conf/users.xml:/etc/clickhouse-server/users.d/zz-sema.xml:ro" \
  -v /var/lib/semaphore-clickhouse:/var/lib/clickhouse \
  -v /var/lib/semaphore-clickhouse-backups:/backups \
  "$image" >/dev/null

# Hardening E16: a daily backup of the analytics database to
# s3://$BUCKET/clickhouse-backups/<date>/ (expired by the bucket lifecycle). ClickHouse writes it
# to a local volume and the host, which holds the instance role, uploads it. A restore is in
# docs/operations/disaster-recovery.md.
cat >/usr/local/sbin/semaphore-clickhouse-backup <<SH
#!/bin/sh
set -eu
day=\$(date -u +%Y-%m-%dT%H%M%SZ)
rm -rf /var/lib/semaphore-clickhouse-backups/*
docker exec clickhouse clickhouse-client --query "BACKUP DATABASE analytics TO File('/backups/\$day/')" >/dev/null
aws s3 sync --only-show-errors --no-follow-symlinks --region "$REGION" "/var/lib/semaphore-clickhouse-backups/\$day/" "s3://$BUCKET/clickhouse-backups/\$day/"
rm -rf "/var/lib/semaphore-clickhouse-backups/\$day"
SH
chmod 0755 /usr/local/sbin/semaphore-clickhouse-backup
cat >/etc/systemd/system/semaphore-clickhouse-backup.service <<'UNIT'
[Unit]
Description=Back up the analytics ClickHouse database to S3
After=docker.service
[Service]
Type=oneshot
ExecStart=/usr/local/sbin/semaphore-clickhouse-backup
UNIT
cat >/etc/systemd/system/semaphore-clickhouse-backup.timer <<'UNIT'
[Unit]
Description=Daily analytics ClickHouse backup
[Timer]
OnCalendar=*-*-* 03:17:00 UTC
RandomizedDelaySec=15m
Persistent=true
[Install]
WantedBy=timers.target
UNIT
systemctl daemon-reload
systemctl enable --now semaphore-clickhouse-backup.timer >/dev/null

for _ in $(seq 1 60); do
  if curl -fsS --max-time 2 "http://$SERVICE_IP:8123/ping" >/dev/null 2>&1; then
    exit 0
  fi
  sleep 2
done
docker logs --tail 40 clickhouse >&2 || true
echo 'ClickHouse did not become ready' >&2
exit 1
