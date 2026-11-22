# ADR-116 — Bounded database pools: a failover costs about as long as the failover

Accepted, 2026-11-22 (user decision after the R5 staging run).

## Context

R5 on staging (`s5-20261122-0100-e1bc`, [testing-18](../plan/testing-18.md)) forced an RDS
Multi-AZ failover under load. RDS finished it in 40 s (events: started 01:45:26, completed
01:46:05 UTC). The API never recovered before teardown, about 9 minutes later: every request
waited until its client gave up (`context canceled`, then `context deadline exceeded`), 28 of 40
sessions could not get a grant, and the five later workloads timed out on their first call.

Both pools (`appdir.Open`, `directory.NewPgLedger`) used `pgxpool.New` with defaults: no
connect timeout, no ping timeout, Go's default keepalive, no TCP user timeout, and
`max(4, NumCPU)` connections, which is four on a one-vCPU host. A connection to a primary that
went away gets no reply and no reset; a query on it waits for TCP to give up (about 15 minutes
on Linux) and holds its slot. With every slot held, each new request waits for one.

Reproduced on Linux (`pkg/pgpool` blackhole test, iptables dropping PostgreSQL's replies): with
the defaults a query still waits after 30 s and 60 s.

## Decision

One constructor, `pgpool.New`, builds every platform pool:

1. **Connect timeout** 5 s (a stricter `connect_timeout` in the DSN wins).
2. **Dialer** with keepalive (idle 10 s, every 5 s, 3 probes) and, on Linux, `TCP_USER_TIMEOUT`
   15 s, so sent data the database never acknowledges fails the connection.
3. **Ping before reuse**: a connection idle over a second is pinged within 3 s; one failed ping
   resets the whole pool, since a lost primary means every idle connection is dead.
4. **Health check** at least every 15 s; **connection lifetime** at most 30 min, so the pool
   follows the endpoint's DNS.
5. **At least 10 connections** unless the DSN sets `pool_max_conns`.

The harness records a load whose client usage read failed (the report has `read_failed`) and
judges it, instead of stopping the workload before its checks.

## Consequences

- On the Linux reproduction queries in flight fail after 15.4 s and queued ones by 25.5 s; the
  pool serves again as soon as the database answers. A failover costs roughly its own duration
  plus about 15 s, not minutes.
- Requests during the failover still fail; making them wait and retry is a separate decision.
- Up to 10 connections per service process (four services on staging: 40 of RDS's limit).
- Background loops without their own deadline are now bounded by TCP, not by luck; adding
  explicit deadlines to them remains good practice.
