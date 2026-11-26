"""R5 resilience and soak workloads, run matrix RS-01..RS-08 and PL-12 (Plan 22).

RS-01..RS-04 and RS-06 reuse the fault workloads in workloads.py (worker kill, gateway,
controller and PostgreSQL restart, TURN relay outage). This module adds what was missing:
RS-05 (ClickHouse down for a minute), RS-08 (a slow stream reader during an event flood) and
PL-12 (two hours of steady churn). RS-07, a lost or ambiguous provider create, needs simulated
workers and runs only locally (`ec2-timing`, `never-enroll`); a real EC2 create cannot be made
ambiguous on purpose.

The decisions are small pure functions so they are tested without a target.
"""

from __future__ import annotations

import os
import threading
import time

import target as caps
from concurrency import (
    capacity,
    metric_boundary,
    metric_windows,
    read_stream,
    record,
    report,
    settle,
    stability_checks,
)
from mvp_data import api, org_key, parse_sse, series_total

# PL-12 runs steady churn this long (the matrix's two hours; a rehearsal may shorten it).
SOAK_S = int(os.environ.get("SEMA_R5_SOAK_S", str(2 * 3600)))
SOAK_FIRST_SAMPLE_S = 6 * 60
SOAK_SAMPLE_PERIOD_S = 5 * 60
# RS-05 keeps ClickHouse down this long.
ANALYTICS_OUTAGE_S = 60
# RS-08: how long the slow reader stops reading while the flood runs.
SLOW_READER_PAUSE_S = 60
# Controller backlogs that must not grow over the soak: the last window may exceed the first
# by at most this many rows.
BACKLOGS = (
    "semaphore_controller_unsettled_sessions",
    "semaphore_controller_orphaned_open_sessions",
    "semaphore_controller_cleanup_pending_allocations",
    "semaphore_controller_usage_mismatched_sessions",
)
BACKLOG_SLACK = 2


# -- pure checks ------------------------------------------------------------------------------


def analytics_outage_checks(phases, clickhouse, postgres):
    """RS-05: sessions are served while ClickHouse is down; its counts catch up afterwards.

    phases are the client outcomes by fault phase (workloads.classify); the outage is the
    "during" phase. A run with no session inside the outage proves nothing and fails.
    """
    during = phases.get("during") or {}
    return {
        "sessions are served while ClickHouse is down": (
            bool(during) and set(during) <= {"ok"},
            during,
        ),
        "ClickHouse counts equal PostgreSQL after recovery": (
            clickhouse == postgres and postgres > 0,
            {"clickhouse": clickhouse, "postgres": postgres},
        ),
    }


def slow_reader_checks(live, slow):
    """RS-08: a reader that stalls may be cut off, but never loses events silently.

    live are a normal reader's event frames; slow are the stalled reader's frames across its
    reconnections, including any `gap` frames the API sent to say rows were skipped.
    """
    live_ids = [f.get("id") for f in live if f.get("event") == "event"]
    slow_ids = [f.get("id") for f in slow if f.get("event") == "event"]
    gaps = [f for f in slow if f.get("event") == "gap"]
    missing = sorted(set(live_ids) - set(slow_ids))
    return {
        "the live reader sees every event once": (
            bool(live_ids) and len(live_ids) == len(set(live_ids)),
            {"events": len(live_ids), "duplicates": len(live_ids) - len(set(live_ids))},
        ),
        "the slow reader sees no event twice": (
            len(slow_ids) == len(set(slow_ids)),
            len(slow_ids) - len(set(slow_ids)),
        ),
        "the slow reader loses nothing silently": (
            not missing or bool(gaps),
            {"missing": len(missing), "gap_markers": len(gaps)},
        ),
    }


def backlog_checks(first, last):
    """PL-12: each controller backlog stays level from the first window to the last."""
    checks = {}
    for metric in BACKLOGS:
        start, end = first.get(metric), last.get(metric)
        checks[f"{metric} does not grow over the soak"] = (
            start is not None and end is not None and end <= start + BACKLOG_SLACK,
            {"first": start, "last": end},
        )
    return checks


# -- target reads ------------------------------------------------------------------------------


def backlog_window(stack, at, *, timeout=30):
    """The controller's backlog gauges, as the maximum over the window ending at `at`."""
    from report import prometheus

    out = {}
    for metric in BACKLOGS:
        rows = prometheus(stack, f"max(max_over_time({metric}[5m]))", at, timeout=timeout)
        if rows:
            out[metric] = float(rows[0]["value"][1])
    return out


def clickhouse_catches_up(client, app, settled, *, seconds=180, clock=time.monotonic):
    """ClickHouse's session count for the app, read until it equals PostgreSQL's or time ends."""
    counted, started = None, clock()
    while clock() - started <= seconds:
        status, series = client.get("/series", app=app, window="1h")
        counted = series_total(series) if status == 200 else None
        if counted == settled:
            break
        time.sleep(10)
    return counted


def read_slowly(client, app, pause_s, seconds, out):
    """A stream reader that stops reading for pause_s, then resumes from its last event.

    The API cuts a reader whose writes block (ADR-084 write deadline); this one reconnects with
    the last event ID it saw, as a browser's EventSource does, and records each reconnection.
    """
    end = time.monotonic() + seconds
    cursor, paused = None, False
    while time.monotonic() < end:
        resume_cursor = cursor
        query = {"app": app}
        query.update({"cursor": resume_cursor} if resume_cursor else {"since": "3600"})
        try:
            with client.stream("/events/stream", query, timeout=30) as response:
                buffer = []
                while time.monotonic() < end:
                    raw = response.readline()
                    if not raw:
                        if time.monotonic() < end:
                            out.append({"reconnect": "stream ended", "cursor": cursor})
                        break
                    buffer.append(raw.decode())
                    if raw.strip():
                        continue
                    for f in parse_sse(buffer):
                        out.append(f)
                        cursor = f.get("id") or cursor
                        if resume_cursor and f.get("id"):
                            out.append({"resumed_from": resume_cursor, "event_id": f["id"]})
                            resume_cursor = None
                    if cursor and not paused:
                        out.append({"paused_after": cursor})
                        time.sleep(pause_s)
                        paused = True
                    buffer = []
        except OSError as error:
            if time.monotonic() < end:
                out.append({"reconnect": type(error).__name__, "cursor": cursor})


# -- workloads ---------------------------------------------------------------------------------


def rs05_analytics_outage(run):
    """RS-05: ClickHouse is down for a minute under load; nothing is lost or blocked."""
    from workloads import Background, Journey, classify, require, settle_checks

    require(run.stack, caps.OUTAGE_ANALYTICS)
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    client = api(run, org_key(run, f"{run.app}-series", "apps:read,usage:read"))
    run.begin()
    load = Background(
        lambda: run.load(
            "load",
            sessions=60,
            concurrency=4,
            session_seconds=3,
            dial_timeout_s=240,
            arrival_interval_ms=2000,
        )
    )
    load.start()
    time.sleep(15)
    fault_at = time.time()
    run.stack.stop_dependency("analytics")
    try:
        time.sleep(ANALYTICS_OUTAGE_S)
    finally:
        run.stack.start_dependency("analytics")
    recovered_at = time.time()
    run.outcome["steps"]["fault"] = {"analytics_down_s": round(recovered_at - fault_at, 1)}
    load.finish()
    run.end()
    settle_checks(run, j, fault_at, expected=60, recovered_at=recovered_at)
    settled = int(run.outcome["usage"].get("session_count") or 0)
    counted = clickhouse_catches_up(client, run.app, settled)
    phases = classify(report(run.outcome["load_reports"][0])["sessions"], fault_at, recovered_at)
    record(run, j, analytics_outage_checks(phases, counted, settled))


def rs08_slow_reader(run):
    """RS-08: one stream reader stalls during an event flood; the API stays bounded."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    cap = capacity(run, 2, 2)
    client = api(run, org_key(run, f"{run.app}-readers", "apps:read,usage:read"))
    window = SLOW_READER_PAUSE_S + 180
    live, slow = [], []
    readers = [
        threading.Thread(target=read_stream, args=(client, run.app, window, live), daemon=True),
        threading.Thread(
            target=read_slowly,
            args=(client, run.app, SLOW_READER_PAUSE_S, window, slow),
            daemon=True,
        ),
    ]
    for reader in readers:
        reader.start()
    run.begin()
    run.load(
        "load",
        sessions=120,
        concurrency=2 * cap,
        session_seconds=1,
        dial_timeout_s=240,
        arrival_interval_ms=250,
    )
    run.end()
    for reader in readers:
        reader.join(timeout=window + 60)
    errors = [f["error"] for f in live if "error" in f]
    j.expect("the live reader stays connected", not errors, errors)
    run.outcome["slow_reader"] = {
        "reconnects": [f for f in slow if "reconnect" in f],
        "resumed": [f for f in slow if "resumed_from" in f],
        "paused_after": next((f["paused_after"] for f in slow if "paused_after" in f), None),
        "events": sum(1 for f in slow if f.get("event") == "event"),
    }
    record(run, j, slow_reader_checks(live, slow))
    j.expect("the API keeps running", run.stack.running("api"))
    settle(run, j, 120)


def pl12_soak(run):
    """PL-12: two hours of steady churn; memory, handles and backlogs stay level."""
    from report import write_observation
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    arrivals = 1000
    sessions = SOAK_S * 1000 // arrivals
    run.begin()
    started = time.time()
    metrics = run.stack.prometheus_url() is not None
    done = threading.Event()
    samples = []
    sample_file = run.dir / "soak-samples.json"

    def sample(at):
        return metric_boundary(
            at,
            processes=lambda stamp: metric_windows(run.stack, stamp, timeout=4),
            backlog=lambda stamp: backlog_window(run.stack, stamp, timeout=4),
        )

    def save_samples():
        write_observation(sample_file, {"samples": samples})

    def periodically():
        for at in range(SOAK_FIRST_SAMPLE_S, SOAK_S, SOAK_SAMPLE_PERIOD_S):
            if done.wait(max(0, started + at - time.time())):
                break
            samples.append(sample(started + at))
            try:
                save_samples()
            except OSError:
                # A later write will retain every sample collected so far.
                continue

    sampler = threading.Thread(target=periodically, daemon=True) if metrics else None
    if sampler:
        sampler.start()
    try:
        run.load(
            "load",
            sessions=sessions,
            concurrency=4,
            session_seconds=2,
            dial_timeout_s=120,
            arrival_interval_ms=arrivals,
        )
    finally:
        ended = time.time()
        done.set()
        run.outcome["steps"]["soak_s"] = round(ended - started)
        if sampler:
            sampler.join()
            first_at = started + SOAK_FIRST_SAMPLE_S
            first = samples[0] if samples else sample(first_at) if first_at <= ended else {}
            last = sample(ended)
            if first and not samples:
                samples.append(first)
            samples.append(last)
            run.outcome["soak"] = {
                "first": first.get("processes", {}),
                "last": last.get("processes", {}),
                "backlog_first": first.get("backlog", {}),
                "backlog_last": last.get("backlog", {}),
                "sample_count": len(samples),
            }
            try:
                save_samples()
                run.outcome["soak"]["samples"] = str(sample_file)
            except OSError as error:
                run.outcome["soak"]["samples_error"] = type(error).__name__
        run.checkpoint()
    if not metrics:
        j.expect("the target exposes service metrics", False, "no Prometheus")
    else:
        stability = run.outcome["soak"]
        record(run, j, stability_checks(stability["first"], stability["last"]))
        record(run, j, backlog_checks(stability["backlog_first"], stability["backlog_last"]))
    run.end(measured_at=ended)
    settle(run, j, sessions)


def _with_needs(fn, *capabilities):
    fn.needs = frozenset(capabilities)
    return fn


RESILIENCE_WORKLOADS = {
    "rs-05-analytics-outage": _with_needs(rs05_analytics_outage, caps.OUTAGE_ANALYTICS),
    "rs-08-slow-reader": rs08_slow_reader,
    "pl-12-soak": pl12_soak,
}
# The R5 row: existing fault workloads first, the known-failing worker kill (R2 finding) last,
# so one gate failure does not cost the rest of the row its evidence.
R5 = [
    "gateway-restart",
    "controller-restart",
    "postgres-restart",
    "rs-05-analytics-outage",
    "turn-outage",
    "rs-08-slow-reader",
    "pl-12-soak",
    "worker-kill",
]
