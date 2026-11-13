#!/bin/sh
# SemaphoreInf hosted-run control plane boot, run as root on the control instance over SSM.
# Every secret is generated here or read from the run's SecureString and lives only in the
# root-only tmpfs /run/semaphore. Nothing secret is printed, passed in argv or written to disk.
#
# Non-secret inputs (environment): RUN_ID REGION BUCKET AGENT_SHA256 API_DOMAIN OIDC_ISSUER
# OIDC_CLIENT_ID POSTGRES_IMAGE PROXY_IMAGE WORKER_AMI WORKER_SUBNET WORKER_VPC
# WORKER_PROFILE WORKER_SG ACCOUNT INGRESS_PORT APP_PORT
set -eu
umask 077
for name in RUN_ID REGION BUCKET AGENT_SHA256 API_DOMAIN OIDC_ISSUER OIDC_CLIENT_ID POSTGRES_IMAGE PROXY_IMAGE \
  WORKER_AMI WORKER_SUBNET WORKER_VPC WORKER_PROFILE WORKER_SG ACCOUNT INGRESS_PORT APP_PORT; do
  eval "value=\${$name:-}"
  [ -n "$value" ] || { echo "missing $name" >&2; exit 2; }
done
case "$POSTGRES_IMAGE$PROXY_IMAGE" in *@sha256:*@sha256:*) ;; *) echo 'images must be pinned' >&2; exit 2 ;; esac

dnf -y install docker
systemctl enable --now docker
install -d -m 0755 /opt/semaphore
aws s3 cp --only-show-errors "s3://$BUCKET/bootstrap/sema-app" /opt/semaphore/sema-app.download
echo "$AGENT_SHA256  /opt/semaphore/sema-app.download" | sha256sum -c - >/dev/null
install -m 0755 /opt/semaphore/sema-app.download /opt/semaphore/sema-app
rm -f /opt/semaphore/sema-app.download

mountpoint -q /run/semaphore || { install -d -m 0700 /run/semaphore; mount -t tmpfs -o mode=0700,size=16m tmpfs /run/semaphore; }
secret() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
key() { head -c 32 /dev/urandom | base64 | tr -d '\n'; }
oidc_secret=$(aws ssm get-parameter --region "$REGION" --with-decryption --name "/semaphore/$RUN_ID/oidc-client-secret" \
  --query Parameter.Value --output text)
pg=$(secret)
/opt/semaphore/sema-app ingress-ca init --dir /run/semaphore/ingress-ca --days 1 >/dev/null
/opt/semaphore/sema-app ingress-ca gateway-cert --ca-dir /run/semaphore/ingress-ca --out-dir /run/semaphore/gateway --days 1 >/dev/null
cat > /run/semaphore/env <<ENV
SEMA_APP_DSN=postgres://sema:$pg@127.0.0.1:5432/sema?sslmode=disable
SEMA_APP_ADMIN_TOKEN=$(secret)
SEMA_APP_SECRET_KEY=$(key)
SEMA_APP_ORG_SECRET_KEY=$(key)
SEMA_OIDC_ISSUER=$OIDC_ISSUER
SEMA_OIDC_CLIENT_ID=$OIDC_CLIENT_ID
SEMA_OIDC_CLIENT_SECRET=$oidc_secret
SEMA_PUBLIC_ORIGIN=https://$API_DOMAIN
SEMA_ARTIFACT_S3_BUCKET=$BUCKET
SEMA_ARTIFACT_S3_REGION=$REGION
SEMA_ARTIFACT_S3_ENDPOINT=https://s3.$REGION.amazonaws.com
SEMA_ARTIFACT_S3_CREDENTIALS=instance-role
SEMA_WORKER_EC2_REGION=$REGION
SEMA_WORKER_EC2_ACCOUNT=$ACCOUNT
SEMA_WORKER_EC2_AMI=$WORKER_AMI
SEMA_WORKER_EC2_TYPE=t3.small
SEMA_WORKER_EC2_SUBNET=$WORKER_SUBNET
SEMA_WORKER_EC2_VPC=$WORKER_VPC
SEMA_WORKER_EC2_INSTANCE_PROFILE=$WORKER_PROFILE
SEMA_WORKER_EC2_SECURITY_GROUP=$WORKER_SG
SEMA_WORKER_EC2_CREDENTIALS=instance-role
SEMA_WORKER_INGRESS_CA_CERT=/run/semaphore/ingress-ca/ca.pem
SEMA_WORKER_INGRESS_CA_KEY=/run/semaphore/ingress-ca/ca-key.pem
SEMA_GATEWAY_INGRESS_CA=/run/semaphore/gateway/ca.pem
SEMA_GATEWAY_INGRESS_CERT=/run/semaphore/gateway/gateway.pem
SEMA_GATEWAY_INGRESS_KEY=/run/semaphore/gateway/gateway-key.pem
SEMA_EC2_CONTROL_URL=https://$API_DOMAIN
SEMA_EC2_AGENT_PATH=/opt/semaphore/sema-app
SEMA_EC2_AGENT_SHA256=$AGENT_SHA256
SEMA_EC2_APP_PORT=$APP_PORT
SEMA_EC2_INGRESS_PORT=$INGRESS_PORT
SEMA_EC2_LAUNCHER_CREDENTIALS=instance-role
SEMA_SSM_CREDENTIALS=instance-role
SEMA_API_URL=http://127.0.0.1:8080
ENV
unset oidc_secret

docker run -d --name sema-postgres --restart unless-stopped --network host --log-driver none \
  --env-file /dev/stdin "$POSTGRES_IMAGE" -c listen_addresses=127.0.0.1 >/dev/null <<PGENV
POSTGRES_USER=sema
POSTGRES_PASSWORD=$pg
POSTGRES_DB=sema
PGENV
unset pg
for _ in $(seq 1 60); do docker exec sema-postgres pg_isready -h 127.0.0.1 -U sema >/dev/null 2>&1 && break; sleep 1; done

unit() {
  cat > "/etc/systemd/system/sema-$1.service" <<UNIT
[Unit]
After=docker.service
[Service]
EnvironmentFile=/run/semaphore/env
WorkingDirectory=/opt/semaphore
ExecStart=/opt/semaphore/sema-app $2
Restart=on-failure
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/opt/semaphore
[Install]
WantedBy=multi-user.target
UNIT
}
mkdir -p /opt/semaphore/infra && aws s3 cp --only-show-errors --recursive "s3://$BUCKET/bootstrap/migrations" /opt/semaphore/infra/migrations
(set -a; . /run/semaphore/env; cd /opt/semaphore && /opt/semaphore/sema-app migrate)
unit api "api --listen 127.0.0.1:8080 --hosted-organizations"
unit gateway "durable-gateway --id gateway-$RUN_ID --listen 127.0.0.1:8081 --session-grants"
unit controller "controller --id controller-$RUN_ID --cluster $RUN_ID --provider ec2 --max-allocations 1"
systemctl daemon-reload
systemctl enable --now sema-api sema-gateway sema-controller

# The local TLS proxy the load balancers target; sessions go to the gateway, all else to the API.
cat > /run/semaphore/Caddyfile <<CADDY
{
	auto_https disable_redirects
	admin off
}
https://:8443 {
	tls internal
	@sessions path_regexp ^/v1/apps/[^/]+/sessions$
	reverse_proxy @sessions 127.0.0.1:8081
	reverse_proxy 127.0.0.1:8080
}
CADDY
docker run -d --name sema-proxy --restart unless-stopped --network host --read-only --tmpfs /data --tmpfs /config \
  -v /run/semaphore/Caddyfile:/etc/caddy/Caddyfile:ro "$PROXY_IMAGE" >/dev/null
echo control-plane-started
