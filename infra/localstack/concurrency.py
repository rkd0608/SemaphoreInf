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

from mvp_data import api, org_key, parse_sse, record, series_total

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
    from workloads import Background, Journey, Run

    j = Journey(run)
    other = {"steps": {}}
    run.outcome["org_b"] = other
    b = Run(run.suite, run.name, other, org=run.suite.extra_organization("cm05b"), app="cm05b")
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
}
R4 = list(CONCURRENCY_WORKLOADS)
