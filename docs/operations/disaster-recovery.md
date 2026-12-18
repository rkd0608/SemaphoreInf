# Disaster recovery

Prod and stage each run in one AWS region, **eu-north-1** (ADR-100, corrected 2026-12-17),
across two availability zones (`eu-north-1a`, `eu-north-1b`). There is no cross-region failover;
that is a separate, later decision.

## What survives what

| Failure | Effect | Recovery |
|---|---|---|
| One gateway host | its sessions end (`gateway_lost`), clients reconnect through the other gateway | automatic; the balancer drains it |
| RDS Multi-AZ failover (typically 60-120 s) | live sessions keep running; new admissions are refused until the database answers | automatic. Members ride the outage for `SEMA_GATEWAY_DB_OUTAGE_GRACE` (default 180 s), renew when it returns, and usage for the gap is settled with the usual idempotency keys |
| Database outage longer than the grace | sessions close as `database_unreachable`, billed to the last renewal | fix the database; members rejoin as new epochs |
| API host | with `api_count = 2`, the balancer moves to `api-b` (health check `/readyz` pings the database) | automatic; with one host, restart or replace it |
| Controller host | with `controller_count = 2`, the standby takes the lease after the leader's lease lapses by ttl + grace (`--leader-id`) and joins with a newer epoch that fences the old one | automatic |
| TURN relay | with `turn_count = 2`, sessions are assigned on both relays and clients get both ICE servers | automatic |
| A zone | everything above that has a second host in the other zone keeps running; the analytics host is single (zone 0) | the console's charts lag until ClickHouse returns; nothing else stops |
| ClickHouse data loss | console charts empty | restore below; Postgres stays the source of truth |
| Region | full outage | none yet: restore into another region from RDS snapshots by hand |

Hosted builds keep source uploads and outputs on the API host's local disk, so with two API
hosts they must not be enabled (`SEMA_BUILD_CONFIG` is unset in stage and prod today). Enabling
them needs the build state moved to S3 first.

## Restoring PostgreSQL

RDS keeps automated backups for `database_backup_days` with point-in-time recovery and deletion
protection on persistent environments. To recover from data damage:

1. Restore to a new instance at a time before the damage (console or
   `aws rds restore-db-instance-to-point-in-time`). The original keeps running.
2. Stop the API, controller and gateways (`semafore_deploy.py status` lists hosts).
3. Point `DB_ADDRESS` at the restored instance (Terraform `control_settings`, then re-run the
   role bootstraps with `semafore_deploy.py release --env <env> --canary off`).
4. Members rejoin as new epochs; sessions open at the restore point are swept and settled.

## Restoring ClickHouse

The analytics host backs up the `analytics` database daily to
`s3://<artifact bucket>/clickhouse-backups/<UTC time>/`, kept 30 days
(`infra/staging/analytics-bootstrap.sh`, timer `semaphore-clickhouse-backup.timer`).

1. On the analytics host, download the newest backup:
   `aws s3 sync s3://<bucket>/clickhouse-backups/<time>/ /var/lib/semaphore-clickhouse-backups/<time>/`
2. `docker exec clickhouse clickhouse-client --query "RESTORE DATABASE analytics FROM File('/backups/<time>/')"`
   (drop the damaged database first, or restore `AS analytics_restored` and swap).
3. Events newer than the backup are re-shipped from the Postgres outbox if they are under 7 days
   old (ADR-101 keeps shipped events 7 days). Older gaps stay empty; bills are unaffected
   because they come from Postgres.

With no usable backup, recreate the empty database (the shipper creates its tables) and accept
history older than 7 days as lost.

## Practising

Stage failover drills are in `docs/operations/stage-failover-runbook.md`.
