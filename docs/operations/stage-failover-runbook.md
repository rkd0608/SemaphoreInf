# Stage failover runbook

Drills that prove the hardening work on **stage** before prod relies on it. Each one causes a
real outage on stage, so announce it first. None of them creates paid resources, but an RDS
reboot with failover and instance stops are AWS changes: run them only with the user's
go-ahead. Record each drill's times and outcome in the release evidence.

Before every drill: `python3 infra/deploy/semafore_deploy.py status --env stage`, and start a
realtime session against a stage model (or the canary's CPU app) that stays open throughout.

## 1. Database failover (RDS Multi-AZ)

1. `aws rds reboot-db-instance --db-instance-identifier <stage db> --force-failover --region eu-north-1`
2. Watch the gateway log: renewals fail, then succeed within `SEMA_GATEWAY_DB_OUTAGE_GRACE`
   (180 s).
3. Expect: the open session survives; new admissions are refused during the failover and
   succeed after it; no `database_unreachable` closes; `/readyz` on the API returns 503, then
   200.
4. Check usage: the open session has one continuous usage record (no double charge, no gap
   longer than the failover).

## 2. Gateway loss

1. Stop `sema-stage.service` on one gateway (or stop the instance).
2. Expect: its sessions end as `gateway_lost`; new sessions go to the other gateway; the
   balancer marks the target unhealthy within two checks.

## 3. Controller failover (needs `controller_count = 2`)

1. Stop `sema-stage.service` on the active controller (the one logging `controller joined`).
2. Expect, after about ttl + grace: the standby logs `controller took leadership` and
   `controller joined` with a higher epoch. No worker is allocated twice: compare
   `sema-app app status` allocations before and after.
3. Start the stopped controller again: it stays on standby (`controller on standby`).

## 4. API host loss (needs `api_count = 2`)

1. Stop `sema-stage.service` on `api`.
2. Expect: the console and CLI keep working through `api-b`; the public target group shows one
   healthy target.

## 5. TURN relay loss (needs `turn_count = 2`)

1. Stop `sema-turn.service` on one relay.
2. Expect: new browser sessions still connect (the other relay's ICE servers); the gateway log
   shows the assignment failure on the stopped relay only.

## After the drills

Start every stopped service again, confirm `status` is clean, and re-run the canary.
