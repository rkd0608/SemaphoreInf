# ADR-115 Staging ClickHouse on its own analytics host

Status: accepted 2026-11-21 (user direction: "add ClickHouse for staging"; placement chosen by
the user from three options).

## Context

ADR-101 puts the console's time series and event chain in ClickHouse and left the staging and
production placement open ("managed or one machine, chosen at STAGE-01"). AWS staging ran
without it, so the API answered `series` with 503 and the controller only pruned the outbox. The
R3 run (Plan 22 MVP data) needs `series` and the ClickHouse-versus-PostgreSQL count (DC-02).

Options weighed: a dedicated host; ClickHouse on the controller host (no extra vCPU, but a
memory spike would share the controller's 2 GiB and confound the fault workloads); ClickHouse
Cloud (a new external account, credentials and spend approval).

## Decision

- One `analytics` service host per staging window, the same service instance type (t2.small
  today), in the services subnet with no public address.
- ClickHouse 24.8, the local stack's version, from the pinned linux/amd64 manifest
  `sha256:0aed39f1983c18b4d20c9f2a19dff772e97bab13bc00b8639570950f2c4bfef3`, saved into the
  frozen pack (`clickhouse.tar`) and verified by digest on the host; nothing is pulled at run time.
- `infra/staging/analytics-bootstrap.sh` (pinned with the other deployed sources) runs it in
  Docker with a low-memory configuration (60 % of RAM, small caches, no system log tables).
- Credentials: the runner generates the password; the API and controller runtime parameters hold
  it with the private URL; the analytics parameter holds only its SHA-256 (`password_sha256_hex`).
  The `default` user answers only inside the host.
- Network and IAM: port 8123 is reachable only from the API and controller security groups; the
  analytics host has HTTPS egress (packages, S3, Systems Manager), cannot read the database
  secret and can read only its own parameter.
- Start order: analytics first (its bootstrap waits for `/ping`), then the API and controller,
  which create the database and tables (`EnsureSchema`).
- Capacity: service hosts are API, controller, analytics and the gateways, so the R2/R3 suite
  topology needs 8 of the account's 8 Standard vCPUs and W0 needs 7.

## Consequences

- `series`, ClickHouse-backed console charts and the DC-02 reconciliation work on staging.
- No headroom is left in the 8 vCPU quota for the suite topology; a third worker or a larger
  service type needs a quota increase.
- A ClickHouse outage fault (the matrix's) can now be injected on staging by stopping the
  container; it is not built yet.
- Production placement (managed or self-run) is still open and is not decided here.
