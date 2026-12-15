"""R4 concurrency and admission workloads, CM-01..CM-09 of the run matrix (Plan 22).

Each workload drives real sessions through the gateways and judges the platform from three
independent sources: the load client's report (what customers saw), settled usage (what was
billed, with the replica that served each session) and the operator's integrity counts. The
decisions are small pure functions so they are tested without a target.
"""

from __future__ import annotations

import json
import math
import os
import threading
import time
from datetime import UTC, datetime
from pathlib import Path

import target as caps
from mvp_data import api, org_key, parse_sse, record, series_total
from report import session_setup
from target import require

# CM-09 runs churn for this long (the matrix's 30 minutes; a rehearsal may shorten it), then
# compares each service's first and last five minutes.
CHURN_S = int(os.environ.get("SEMA_R4_CHURN_S", str(30 * 60)))
STABILITY_WINDOW = "5m"
# Allowed growth from the first to the last window (frozen here, recorded with the run).
GROWTH = {
    "go_goroutines": (1.5, 50),
    "process_open_fds": (1.5, 20),
    "go_memstats_heap_inuse_bytes": (2.0, 32 * 2**20),
}
SERVICES = ("api", "controller", "gateway-a", "gateway-b")
# A session admitted this soon after a drain may have been in flight; later ones break it.
DRAIN_GRACE_S = 1.0


def when(text):
    """An ISO 8601 timestamp as an aware datetime."""
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


# -- pure checks ------------------------------------------------------------------------------


def peak_overlap(intervals):
    """The most intervals open at once.

    An interval ending exactly when another starts does not overlap it.
    """
    events = sorted(
        [(start, 1) for start, _ in intervals] + [(end, -1) for _, end in intervals],
        key=lambda e: (e[0], e[1]),
    )
    peak = current = 0
    for _, step in events:
        current += step
        peak = max(peak, current)
    return peak


def served(usage):
    """Settled usage sessions as (session, replica, start, end)."""
    return [
        (row["session_id"], row["replica_id"], when(row["started_at"]), when(row["ended_at"]))
        for row in (usage or {}).get("sessions", [])
        if row.get("started_at") and row.get("ended_at")
    ]


def capacity_checks(usage, *, per_replica, capacity):
    """No replica above its slots, the app above its capacity, or a session settled twice."""
    rows = served(usage)
    by_replica = {}
    for _, replica, start, end in rows:
        by_replica.setdefault(replica, []).append((start, end))
    replica_peak = max((peak_overlap(v) for v in by_replica.values()), default=0)
    total_peak = peak_overlap([(s, e) for _, _, s, e in rows])
    ids = [session for session, *_ in rows]
    return {
        "no replica serves more sessions than its slots": (
            replica_peak <= per_replica,
            {"peak": replica_peak, "slots": per_replica},
        ),
        "the app never serves more sessions than its capacity": (
            total_peak <= capacity,
            {"peak": total_peak, "capacity": capacity},
        ),
        "no session is settled twice": (len(ids) == len(set(ids)), len(ids) - len(set(ids))),
    }


def percentile(values, q):
    """Nearest-rank percentile, or None for no values."""
    ordered = sorted(values)
    if not ordered:
        return None
    return ordered[min(len(ordered) - 1, max(0, math.ceil(q * len(ordered)) - 1))]


def queue_observation(report):
    """CM-04: queue wait percentiles and refusal reasons from the client's report."""
    sessions = report.get("sessions") or []
    admitted = [row for row in sessions if row.get("admitted_at") or row.get("outcome") == "ok"]
    waits = [row["queue_wait_ms"] for row in admitted if row.get("queue_wait_ms") is not None]
    limited = sum(row.get("outcome") == "generator_limited" for row in sessions)
    reasons = {}
    for row in sessions:
        if row.get("outcome") != "ok":
            key = f"{row.get('outcome')}: {row.get('reason', '')}"
            reasons[key] = reasons.get(key, 0) + 1
    return {
        "sessions": len(sessions),
        "started": sum(bool(row.get("requested_at")) for row in sessions),
        "admitted": len(admitted),
        "generator_limited": limited,
        "generator_bound": report.get("generator", {}).get("generator_bound", bool(limited)),
        "queue_samples": len(waits),
        "ok": sum(1 for row in sessions if row.get("outcome") == "ok"),
        "queue_wait_p50_ms": percentile(waits, 0.5),
        "queue_wait_p95_ms": percentile(waits, 0.95),
        "refusals": reasons,
    }


def worker_of(replica, workers):
    """The worker (allocation) whose replica this is: replica IDs start with the worker's ID."""
    matches = [w for w in workers if replica == w or replica.startswith(f"{w}-")]
    return max(matches, key=len) if matches else None


def drain_checks(usage, *, drained, drained_at, workers):
    """CM-07: nothing starts on a drained worker after the drain (a short in-flight grace)."""
    late, unmapped = [], []
    for session, replica, start, _ in served(usage):
        worker = worker_of(replica, workers)
        if worker is None:
            unmapped.append(replica)
        elif worker == drained and (start - drained_at).total_seconds() > DRAIN_GRACE_S:
            late.append(session)
    return {
        "every settled session maps to a known worker": (not unmapped, sorted(set(unmapped))),
        "a drained worker admits no new session": (not late, late),
    }


def replace_checks(workers, *, old, requested_at):
    """CM-07: the replacement starts before the replaced worker stops."""
    old_row = next((w for w in workers if w["id"] == old), None)
    new = [
        w
        for w in workers
        if w["id"] != old and w.get("launched_at") and when(w["launched_at"]) >= requested_at
    ]
    stopped = old_row and old_row.get("stopped_at")
    first_new = min((when(w["launched_at"]) for w in new), default=None)
    return {
        "a replacement worker launches": (bool(new), [w["id"] for w in new]),
        "the replaced worker stops": (bool(stopped), stopped),
        "the replacement launches before the old worker stops": (
            bool(first_new and stopped and first_new < when(stopped)),
            {"replacement": first_new and first_new.isoformat(), "old_stopped": stopped},
        ),
    }


def readers_agree(first, second):
    """CM-08: two live readers of one stream see the same events, each once."""
    a, b = [f.get("id") for f in first], [f.get("id") for f in second]
    return {
        "each reader sees every event once": (
            len(a) == len(set(a)) and len(b) == len(set(b)),
            {"first": len(a) - len(set(a)), "second": len(b) - len(set(b))},
        ),
        "both readers see the same events": (set(a) == set(b) and bool(a), (len(a), len(b))),
    }


def stability_checks(first, last):
    """CM-09: per service and metric, the last window stays within the allowed growth."""
    checks = {}
    for metric, (factor, slack) in GROWTH.items():
        starts, ends = first.get(metric, {}), last.get(metric, {})
        measured = starts.keys() & ends.keys()
        missing = sorted(starts.keys() ^ ends.keys())
        grew = {}
        for service in sorted(measured):
            start, end = starts[service], ends[service]
            if end > max(start * factor, start + slack):
                grew[service] = {"first": round(start), "last": round(end)}
        checks[f"{metric} stays stable under churn"] = (
            bool(measured) and not missing and not grew,
            {"services": sorted(measured), "missing": missing, "growth": grew},
        )
    return checks


# -- shared steps -------------------------------------------------------------------------------


def settle(run, j, expected):
    """The fault workloads' invariants: usage reconciles, nothing open, held or doubly owned."""
    from workloads import settle_checks

    settle_checks(run, j, fault_at=0, expected=expected)


def report(path):
    """A load client's report."""
    return json.loads(Path(path).read_text())


def capacity(run, per_replica, max_replicas):
    """Slots the target can really give the app (worker caps are clamped)."""
    return per_replica * min(max_replicas, run.stack.max_workers)


def workers(run, client):
    """The app's workers from the console read, newest state."""
    status, data = client.get("/workers", app=run.app)
    if status != 200 or not isinstance(data, dict):
        raise RuntimeError(f"workers read refused: {status} {data}")
    return data.get("workers") or []


# -- workloads ---------------------------------------------------------------------------------


def cm01_burst(run):
    """CM-01: twice as many sessions as slots arrive at once; none above capacity."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=2)
    cap = capacity(run, 1, 2)
    run.begin()
    path = run.load(
        "load",
        sessions=2 * cap,
        concurrency=2 * cap,
        session_seconds=15,
        dial_timeout_s=240,
        arrival_interval_ms=1000,
        profile={"seed": 1, "arrival": "burst", "burst_size": 2 * cap},
    )
    run.end()
    run.outcome["queue"] = queue_observation(report(path))
    record(run, j, capacity_checks(run.outcome["usage"], per_replica=1, capacity=cap))
    settle(run, j, 2 * cap)


def cm02_race(run):
    """CM-02: two gateways compete for one slot; one owner at a time, no duplicate session."""
    from report import prometheus
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    start = time.time()
    run.load("load", sessions=12, concurrency=2, session_seconds=4, dial_timeout_s=180)
    run.end()
    record(run, j, capacity_checks(run.outcome["usage"], per_replica=1, capacity=1))
    settle(run, j, 12)
    if run.stack.prometheus_url() is not None:
        window = f"{max(60, int(time.time() - start) + 30)}s"
        rows = prometheus(
            run.stack,
            f"sum by (component) (increase(semaphore_gateway_admissions_total[{window}]))",
            time.time(),
        )
        admitted = {r["metric"].get("component"): float(r["value"][1]) for r in rows}
        run.outcome["admissions_by_gateway"] = admitted
        gateways = [g for g in ("gateway-a", "gateway-b") if admitted.get(g, 0) > 0]
        j.expect("both gateways admitted sessions for the one slot", len(gateways) == 2, admitted)


def cm03_fairness(run):
    """CM-03: waiters on one slot are admitted in the order they asked."""
    from workloads import Journey, served_in_arrival_order

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    path = run.load(
        "load",
        sessions=6,
        concurrency=6,
        session_seconds=5,
        dial_timeout_s=240,
        arrival_interval_ms=1500,
    )
    run.end()
    sessions = report(path)["sessions"]
    ordered = sorted(sessions, key=lambda row: row.get("requested_at", ""))
    j.expect(
        "every waiter is served, oldest first",
        all(row["outcome"] == "ok" for row in sessions) and served_in_arrival_order(sessions),
        {
            "outcomes": [row["outcome"] for row in ordered],
            "queue_ms": [round(row.get("queue_wait_ms") or 0) for row in ordered],
        },
    )
    record(run, j, capacity_checks(run.outcome["usage"], per_replica=1, capacity=1))
    settle(run, j, 6)


def cm04_ramp(run):
    """CM-04: arrivals ramp past capacity; queue wait and refusals are recorded (OBS)."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=2)
    cap = capacity(run, 1, 2)
    offered = 24
    run.begin()
    path = run.load(
        "load",
        sessions=offered,
        concurrency=offered,  # a queued request still holds a generator slot
        session_seconds=8,
        dial_timeout_s=240,
        arrival_interval_ms=1200,
        profile={"seed": 4, "arrival": "poisson"},
    )
    run.outcome["queue"] = {"offered": offered, **queue_observation(report(path))}
    run.checkpoint()
    j.expect(
        "queue wait percentiles are recorded",
        run.outcome["queue"]["queue_wait_p95_ms"] is not None,
        run.outcome["queue"],
    )
    j.expect(
        "the generator starts every planned arrival", run.outcome["queue"]["started"] == offered
    )
    run.end()
    record(run, j, capacity_checks(run.outcome["usage"], per_replica=1, capacity=cap))
    settle(run, j, offered)


def cm05_orgs(run):
    """CM-05: two organizations share the fleet.

    Each stays within its cap, and B is served while A floods its own app.
    """
    from workloads import Background, Journey, Run, companion_app

    j = Journey(run)
    other = {"steps": {}}
    run.outcome["org_b"] = other
    b = Run(
        run.suite,
        run.name,
        other,
        org=run.suite.extra_organization("cm05b"),
        app=companion_app(run, "cm05b"),
    )
    try:
        run.deploy(warm=1, max_replicas=1)
        b.deploy(warm=1, max_replicas=1)
        run.begin()
        flood = Background(
            lambda: run.load(
                "a-flood", sessions=8, concurrency=8, session_seconds=10, dial_timeout_s=300
            )
        )
        flood.start()
        time.sleep(2)
        path_b = b.load(
            "b-steady", sessions=6, concurrency=1, session_seconds=4, dial_timeout_s=120
        )
        flood.finish()
        run.end()
        b.outcome["window"] = run.outcome["window"]
        b.end()
        queue_b = queue_observation(report(path_b))
        run.outcome["queue_b"] = queue_b
        j.expect("organization B is served in full while A floods", queue_b["ok"] == 6, queue_b)
        record(
            run,
            j,
            {
                f"A: {k}": v
                for k, v in capacity_checks(run.outcome["usage"], per_replica=1, capacity=1).items()
            },
        )
        record(
            run,
            j,
            {
                f"B: {k}": v
                for k, v in capacity_checks(other["usage"], per_replica=1, capacity=1).items()
            },
        )
    finally:
        b.release()


def cm06_create(run):
    """CM-06: a burst from zero workers creates no duplicate or surplus worker."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=0, max_replicas=2)
    cap = capacity(run, 1, 2)
    run.begin()
    run.load(
        "load",
        sessions=2 * cap,
        concurrency=2 * cap,
        session_seconds=6,
        dial_timeout_s=300,
        arrival_interval_ms=1000,
        profile={"seed": 6, "arrival": "burst", "burst_size": 2 * cap},
    )
    run.end()
    reader = api(run, org_key(run, f"{run.app}-workers", "apps:read"))
    launched = workers(run, reader)
    run.outcome["workers"] = [
        {k: w.get(k) for k in ("id", "phase", "launched_at")} for w in launched
    ]
    ids = [w["id"] for w in launched]
    j.expect("no more workers than the app's cap", len(set(ids)) <= cap, {"workers": len(ids)})
    j.expect("no worker is created twice", len(ids) == len(set(ids)), ids)
    settle(run, j, 2 * cap)


def wait_stopped(run, client, worker, seconds):
    """Wait until a worker reports stopped; return whether it did."""
    deadline = time.monotonic() + seconds + run.stack.boot_allowance_s
    while time.monotonic() < deadline:
        row = next((w for w in workers(run, client) if w["id"] == worker), {})
        if row.get("stopped_at"):
            return True
        time.sleep(5)
    return False


def cm07_lifecycle(run):
    """CM-07: under load, replace the worker, then drain its successor.

    The replacement must start before the old worker stops; the drained worker admits no new
    session. Replace runs first so at most two workers exist at once (the staging quota).
    """
    from workloads import Background, Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=2)
    client = api(run, org_key(run, f"{run.app}-ops", "apps:read,deploy:write"))
    live = [w["id"] for w in workers(run, client) if not w.get("stopped_at")]
    if len(live) != 1:
        raise RuntimeError(f"CM-07 starts from one live worker, found {live}")
    old = live[0]
    run.begin()
    load = Background(
        lambda: run.load("load", sessions=40, concurrency=1, session_seconds=4, dial_timeout_s=600)
    )
    load.start()
    time.sleep(10)
    replace_at = datetime.now(UTC)
    run.stack.api("app", "replace", "--org", run.org, "--name", run.app, "--worker", old)
    j.expect("the replaced worker stops", wait_stopped(run, client, old, 600), old)
    successor = [w["id"] for w in workers(run, client) if not w.get("stopped_at")]
    drained = successor[0] if successor else None
    drained_at = datetime.now(UTC)
    if drained:
        run.stack.api("app", "drain", "--org", run.org, "--name", run.app, "--worker", drained)
        j.expect("the drained worker stops", wait_stopped(run, client, drained, 300), drained)
    load.finish()
    run.end()
    final = workers(run, client)
    run.outcome["steps"]["lifecycle"] = {
        "replaced": old,
        "replace_requested_at": replace_at.isoformat(),
        "drained": drained,
        "drained_at": drained_at.isoformat(),
        "workers": [
            {k: w.get(k) for k in ("id", "launched_at", "stopped_at", "release_reason")}
            for w in final
        ],
    }
    record(run, j, replace_checks(final, old=old, requested_at=replace_at))
    j.expect("a successor is live to drain", drained is not None, successor)
    if drained:
        record(
            run,
            j,
            drain_checks(
                run.outcome["usage"],
                drained=drained,
                drained_at=drained_at,
                workers=[w["id"] for w in final],
            ),
        )
    settle(run, j, 40)


def read_stream(client, app, seconds, out):
    """Collect event frames from the live stream for a while (a background reader)."""
    end = time.monotonic() + seconds
    try:
        with client.stream("/events/stream", {"app": app, "since": "3600"}, timeout=30) as response:
            buffer = []
            while time.monotonic() < end:
                raw = response.readline()
                if not raw:
                    break
                buffer.append(raw.decode())
                if raw.strip():
                    continue
                out.extend(f for f in parse_sse(buffer) if f.get("event") == "event")
                buffer = []
    except OSError as error:
        out.append({"error": str(error)})


def cm08_writers(run, *, clock=time.monotonic, sleep=time.sleep):
    """CM-08: two live readers agree event for event; ClickHouse counts each session once."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    client = api(run, org_key(run, f"{run.app}-streams", "apps:read,usage:read"))
    first, second = [], []
    readers = [
        threading.Thread(target=read_stream, args=(client, run.app, 150, out), daemon=True)
        for out in (first, second)
    ]
    for reader in readers:
        reader.start()
    run.begin()
    run.load("load", sessions=10, concurrency=2, session_seconds=4, dial_timeout_s=120)
    run.end()
    for reader in readers:
        reader.join(timeout=200)
    errors = [f["error"] for f in first + second if "error" in f]
    j.expect("both stream readers stay connected", not errors, errors)
    record(run, j, readers_agree([f for f in first if "id" in f], [f for f in second if "id" in f]))
    settled = int(run.outcome["usage"].get("session_count") or 0)
    counted, started = None, clock()
    while clock() - started <= 180:
        status, series = client.get("/series", app=run.app, window="1h")
        counted = series_total(series) if status == 200 else None
        if counted == settled:
            break
        sleep(10)
    j.expect(
        "ClickHouse counts each settled session once",
        counted == settled and settled > 0,
        {"clickhouse": counted, "postgres": settled},
    )
    run.outcome["shippers"] = (
        "one controller on this target; two-shipper exactness is covered by the Go tests (ADR-101)"
    )


def metric_windows(stack, at, *, timeout=30):
    """Average of each stability metric per service over the window ending at `at`."""
    from report import prometheus

    out = {}
    for metric in GROWTH:
        rows = prometheus(
            stack,
            f'avg by (component) (avg_over_time({metric}{{job="platform"}}[{STABILITY_WINDOW}]))',
            at,
            timeout=timeout,
        )
        out[metric] = {
            r["metric"].get("component"): float(r["value"][1])
            for r in rows
            if r["metric"].get("component") in SERVICES
        }
    return out


def metric_boundary(at, **collectors):
    """Record unavailable sources independently at a measured boundary."""
    sample = {"at": datetime.fromtimestamp(at, UTC).isoformat()}
    for key, collect in collectors.items():
        try:
            sample[key] = collect(at)
        except Exception as error:
            sample.setdefault("errors", {})[key] = type(error).__name__
    return sample


def cm09_churn(run):
    """CM-09: 30 minutes of short sessions; goroutines, open files and heap stay level."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    arrivals = 750
    sessions = CHURN_S * 1000 // arrivals

    def collect(at):
        return metric_windows(run.stack, at, timeout=5)

    run.begin()
    started = time.time()
    try:
        run.load(
            "load",
            sessions=sessions,
            concurrency=4,
            session_seconds=1,
            dial_timeout_s=120,
            arrival_interval_ms=arrivals,
        )
    finally:
        ended = time.time()
        run.outcome["steps"]["churn_s"] = round(ended - started)
        if run.stack.prometheus_url() is not None:
            first_at = started + 6 * 60
            first = metric_boundary(first_at, processes=collect) if first_at <= ended else {}
            last = metric_boundary(ended, processes=collect)
            run.outcome["stability"] = {
                "first": first.get("processes", {}),
                "last": last.get("processes", {}),
                "samples": {"first": first, "last": last},
                "growth": GROWTH,
            }
        run.checkpoint()
    stability = run.outcome.get("stability")
    if stability is None:
        j.expect("the target exposes service metrics", False, "no Prometheus")
    else:
        record(run, j, stability_checks(stability["first"], stability["last"]))
    run.end(measured_at=ended)
    settle(run, j, sessions)


# -- Plan 25 L2 (Plan 31 M0): admission under saturation, a 10x burst and in-load faults -------
#
# One app, one measured window, four phases in order: a saturation ramp, a 10x burst, an RDS
# failover under steady load, and a gateway kill under steady load. P1 is judged over the whole
# window; P8's admission stage over the ramp step at capacity (it needs the gateway's
# Server-Timing, on in a benchmark freeze); P6 over the burst; P4 from the lease counters over
# the ramp and burst (a failover legitimately interrupts renewals); P7 and the gateway kill
# from their own phase reports. P2 (single-use grants) and P3 (fair line) have their own
# workloads and tests; here a session settled twice still fails P1's checks.
L2_PER_REPLICA = 8
L2_REPLICAS = 2
L2_RAMP = (0.25, 0.5, 1.0, 2.0)  # offered concurrency as a fraction of capacity
L2_RAMP_WAVES = 3
L2_SESSION_S = 6
L2_BURST_FACTOR = 10
L2_STEADY = {"sessions": 60, "session_seconds": 6, "dial_timeout_s": 180}
L2_FAULT_AFTER_S = 10
L2_ADMISSION_P50_MS = 5.0
L2_ADMISSION_P99_MS = 15.0
# Conservative directory-attempt bound; capacity sleeps are excluded and F1 tests locks.
L2_ADMISSION_CEILING_MS = 2000.0
L2_LEASE_COUNTERS = (
    "semaphore_agent_lease_lost_total",
    "semaphore_agent_lease_renew_failures_total",
    "semaphore_controller_lease_lost_total",
)
# P6: database load in the burst may not exceed this multiple of the at-capacity ramp step.
L2_DB_LOAD_GROWTH = 2.0


def admission_stage(report):
    """The gateway's admission stage per admitted session (ms), from Server-Timing."""
    return [
        row["server_setup_ms"]["admission"]
        for row in (report.get("sessions") or [])
        if row.get("outcome") == "ok"
        and type((row.get("server_setup_ms") or {}).get("admission")) in (int, float)
        and math.isfinite(row["server_setup_ms"]["admission"])
        and 0 <= row["server_setup_ms"]["admission"] <= 3_600_000
    ]


def l2_step(report, offered):
    """One ramp step: outcomes, queue wait and the admission stage's distribution."""
    stage = admission_stage(report)
    return {
        "offered_concurrency": offered,
        **queue_observation(report),
        "admission_ms": {
            "n": len(stage),
            "p50": percentile(stage, 0.5),
            "p99": percentile(stage, 0.99),
            "max": max(stage, default=None),
        },
        **session_setup(report.get("sessions") or []),
    }


def l2_admission_latency_ok(step):
    """P8 needs a measurement for every served session, not a fast sampled subset."""
    stage = step.get("admission_ms") or {}
    coverage = step.get("server_setup_coverage") or {}
    return bool(
        stage.get("n")
        and stage["n"] == coverage.get("served")
        and stage["p50"] < L2_ADMISSION_P50_MS
        and stage["p99"] < L2_ADMISSION_P99_MS
    )


def l2_attempts_bounded(step):
    """A conservative upper bound on each directory attempt, excluding capacity sleeps.

    This is not a direct SQL lock measurement; the independent F1 lock-stall test remains.
    Old reports lacking attempt coverage cannot pass by substituting total queue time.
    """
    stage = (step.get("server_setup_ms") or {}).get("admission_attempt_max") or {}
    coverage = (step.get("server_setup_coverage") or {}).get("served", 0)
    return bool(
        coverage
        and stage.get("n") == coverage
        and stage.get("max") is not None
        and stage["max"] <= L2_ADMISSION_CEILING_MS
    )


def burst_refusals(report):
    """P6: every session not served was refused with a type and, for 503, a Retry-After."""
    sessions = report.get("sessions") or []
    untyped, without_retry = [], 0
    for row in sessions:
        if row.get("outcome") == "ok":
            continue
        refusals = row.get("capacity_refusals") or []
        if row.get("outcome") != "refused" and not refusals:
            untyped.append(f"{row.get('outcome')}: {row.get('reason', '')}"[:120])
        without_retry += sum(
            1 for r in refusals if r.get("status") == 503 and not r.get("retry_after_ms")
        )
    return {
        "sessions": len(sessions),
        "ok": sum(row.get("outcome") == "ok" for row in sessions),
        "capacity_refusals": sum(len(row.get("capacity_refusals") or []) for row in sessions),
        "untyped_failures": untyped,
        "refusals_503_without_retry_after": without_retry,
    }


def counter_growth(before, after):
    """How much each lease counter grew between two Prometheus readings (absent counts as 0)."""
    return {name: round(after.get(name, 0) - before.get(name, 0), 3) for name in L2_LEASE_COUNTERS}


def rds_cpu(metrics):
    """Peak one-minute RDS CPU over a CloudWatch window, or None when it had no points.

    CloudWatch pads each window by a minute either side, so the peak, not the average, is
    what a short burst can move.
    """
    value = (metrics or {}).get("rds CPUUtilization (Average)")
    return value.get("max") if isinstance(value, dict) else None


def lease_counters(run):
    """Summed lease counters now, or {} when the target has no Prometheus."""
    from report import prometheus

    if run.stack.prometheus_url() is None:
        return {}
    out = {}
    for name in L2_LEASE_COUNTERS:
        rows = prometheus(run.stack, f"sum({name})", time.time())
        out[name] = float(rows[0]["value"][1]) if rows else 0.0
    return out


def _window_metrics(run, start, end):
    """CloudWatch for a phase, when the target reads it; never fails the phase."""
    reader = getattr(run.stack, "cloud_metrics", None)
    if reader is None:
        return None
    try:
        return reader(datetime.fromtimestamp(start, UTC), datetime.fromtimestamp(end, UTC))
    except Exception as error:  # a metrics read is evidence, never a reason to stop
        return {"error": f"{type(error).__name__}: {error}"[-200:]}


def _faulted_phase(run, label, cap, inject):
    """Steady load at half capacity with a fault after L2_FAULT_AFTER_S; return the phase."""
    from workloads import Background, classify

    paths = []
    load = Background(
        lambda: paths.append(
            run.load(label, concurrency=max(1, cap // 2), report_unclean=True, **L2_STEADY)
        )
    )
    load.start()
    time.sleep(L2_FAULT_AFTER_S)
    fault_at = time.time()
    fault = inject()
    load.finish()
    sessions = report(paths[0]).get("sessions") or []
    return {
        "fault": fault,
        "sessions": classify(sessions, fault_at),
        "offered": len(sessions),
        "after_fault_ok": all(key == "ok" for key in classify(sessions, fault_at).get("after", {})),
    }


def p25_l2(run):
    """Plan 25 L2 on one stack: P1, P4-P8 under saturation, a 10x burst and in-load faults."""
    from workloads import Journey

    require(run.stack, caps.RESTART_DATABASE, caps.RESTART_GATEWAY)
    j = Journey(run)
    run.deploy(warm=L2_REPLICAS, max_replicas=L2_REPLICAS, sessions_per_replica=L2_PER_REPLICA)
    cap = capacity(run, L2_PER_REPLICA, L2_REPLICAS)
    describe = getattr(run.stack, "describe", None)
    l2 = run.outcome["l2"] = {
        "capacity": cap,
        "database": (describe() if describe else {}).get("database"),
    }
    run.begin()
    leases_before = lease_counters(run)

    ramp, at_capacity = [], None
    for fraction in L2_RAMP:
        offered = max(1, round(cap * fraction))
        started = time.time()
        path = run.load(
            f"ramp-{offered}",
            sessions=offered * L2_RAMP_WAVES,
            concurrency=offered,
            session_seconds=L2_SESSION_S,
            dial_timeout_s=240,
            report_unclean=True,
        )
        step = l2_step(report(path), offered)
        step["window"] = [started, time.time()]
        ramp.append(step)
        if fraction == 1.0:
            at_capacity = step
        run.checkpoint()
    l2["ramp"] = ramp

    burst_started = time.time()
    burst = run.load(
        "burst",
        sessions=L2_BURST_FACTOR * cap,
        concurrency=L2_BURST_FACTOR * cap,
        session_seconds=L2_SESSION_S,
        dial_timeout_s=30,
        report_unclean=True,
        # Burst arrivals need a positive interval (pkg/loadtest/profile.go); M0 refused it.
        arrival_interval_ms=1000,
        profile={"seed": 25, "arrival": "burst", "burst_size": L2_BURST_FACTOR * cap},
    )
    l2["burst"] = burst_refusals(report(burst))
    l2["burst"]["window"] = [burst_started, time.time()]
    l2["lease_counter_growth"] = counter_growth(leases_before, lease_counters(run))
    run.checkpoint()

    l2["rds_failover"] = _faulted_phase(
        run, "failover", cap, lambda: {"available_after_s": run.stack.restart_database()}
    )
    run.checkpoint()

    def kill_gateway():
        run.stack.kill(caps.GATEWAY)
        time.sleep(8)
        run.stack.restart(caps.GATEWAY)
        return {"gateway_down_s": 8}

    l2["gateway_kill"] = _faulted_phase(run, "gateway-kill", cap, kill_gateway)
    run.end()

    record(run, j, capacity_checks(run.outcome["usage"], per_replica=L2_PER_REPLICA, capacity=cap))
    stage = (at_capacity or {}).get("admission_ms") or {}
    j.expect(
        f"P8: admission p50 < {L2_ADMISSION_P50_MS} ms and p99 < {L2_ADMISSION_P99_MS} ms"
        " at capacity",
        l2_admission_latency_ok(at_capacity or {}),
        {"admission_ms": stage, "coverage": (at_capacity or {}).get("server_setup_coverage")},
    )
    worst = max(
        (
            (step.get("server_setup_ms") or {}).get("admission_attempt_max", {}).get("max") or 0
            for step in ramp
        ),
        default=0,
    )
    j.expect(
        "P5: each directory admission attempt stays within the conservative 2 s bound",
        bool(ramp) and all(l2_attempts_bounded(step) for step in ramp),
        {
            "worst_attempt_ms": worst,
            "coverage": [s["server_setup_coverage"] for s in ramp],
            "scope": (
                "attempt includes pool/transaction/commit recovery; excludes capacity sleeps; "
                "F1 separately checks lock_timeout"
            ),
        },
    )
    j.expect(
        "P6: every burst session is served or refused with a type and Retry-After",
        not l2["burst"]["untyped_failures"] and not l2["burst"]["refusals_503_without_retry_after"],
        l2["burst"],
    )
    base = rds_cpu(_window_metrics(run, *at_capacity["window"])) if at_capacity else None
    peak = rds_cpu(_window_metrics(run, *l2["burst"]["window"]))
    l2["rds_cpu_peak"] = {"at_capacity": base, "burst": peak}
    j.expect(
        f"P6: database load in the burst stays within {L2_DB_LOAD_GROWTH}x of the capacity step",
        base is not None and peak is not None and peak <= L2_DB_LOAD_GROWTH * max(base, 1.0),
        l2["rds_cpu_peak"],
    )
    j.expect(
        "P4: no lease is lost or fails to renew under admission load",
        bool(leases_before) and not any(l2["lease_counter_growth"].values()),
        l2["lease_counter_growth"] if leases_before else "no Prometheus on this target",
    )
    j.expect(
        "P7: sessions requested after the RDS failover are served",
        l2["rds_failover"]["after_fault_ok"],
        l2["rds_failover"]["sessions"],
    )
    j.expect(
        "sessions requested after the gateway kill are served",
        l2["gateway_kill"]["after_fault_ok"],
        l2["gateway_kill"]["sessions"],
    )


p25_l2.needs = frozenset({caps.RESTART_DATABASE, caps.RESTART_GATEWAY})

CONCURRENCY_WORKLOADS = {
    "cm-01-burst": cm01_burst,
    "cm-02-race": cm02_race,
    "cm-03-fairness": cm03_fairness,
    "cm-04-ramp": cm04_ramp,
    "cm-05-orgs": cm05_orgs,
    "cm-06-create": cm06_create,
    "cm-07-lifecycle": cm07_lifecycle,
    "cm-08-writers": cm08_writers,
    "cm-09-churn": cm09_churn,
    "p25-l2": p25_l2,
}
# R4 stays the Plan 28 row; Plan 25 L2 runs in the M0 row (staging_suite.ROWS["m0"]).
R4 = [name for name in CONCURRENCY_WORKLOADS if name != "p25-l2"]
