"""Build one run's report from Prometheus, the load report, samples and database statistics.

Every source comes from the target, so local and staging reports have the same shape.
"""

import json
import math
import os
import statistics
import tempfile
import urllib.parse
import urllib.request
from datetime import datetime
from pathlib import Path


def prometheus(stack, query, at, *, timeout=30):
    """Run one instant PromQL query at a Unix time against the target's Prometheus."""
    params = urllib.parse.urlencode({"query": query, "time": at})
    url = f"{stack.prometheus_url()}/api/v1/query?{params}"
    with urllib.request.urlopen(url, timeout=timeout) as response:
        return json.loads(response.read())["data"]["result"]


def metadata(stack):
    """Return Prometheus metric metadata by metric name."""
    with urllib.request.urlopen(f"{stack.prometheus_url()}/api/v1/metadata", timeout=30) as r:
        return json.loads(r.read())["data"]


def scalar(rows):
    """Sum a query's sample values, ignoring NaN; None when empty."""
    values = [float(row["value"][1]) for row in rows]
    values = [v for v in values if v == v]  # drop NaN
    return round(sum(values), 6) if values else None


# Samples just before the window give each series its starting value.
LOOKBACK_S = 120


def window_samples(stack, selector, start, end):
    """Every raw sample of selector from LOOKBACK_S before start to end, per series."""
    seconds = max(1, int((end - start).total_seconds())) + LOOKBACK_S
    rows = prometheus(stack, f"{selector}[{seconds}s]", end.timestamp())
    return [
        (row.get("metric", {}), [(float(t), float(v)) for t, v in row.get("values", [])])
        for row in rows
    ]


def counter_delta(points, start):
    """The exact increase of one counter series over the window, counting resets.

    The baseline is the last sample at or before start; a series first seen inside the window
    started from zero (the client creates it at its first increment). A drop is a restart, so
    the counter counted its new value from zero. Prometheus's increase() instead extrapolates
    to the window's edges, which turns 3 sessions into 3.04.
    """
    before = [v for t, v in points if t <= start]
    inside = [v for t, v in points if t > start]
    previous, delta = (before[-1] if before else 0.0), 0.0
    for value in inside:
        delta += value - previous if value >= previous else value
        previous = value
    return delta


def exact_increase(stack, selector, start, end, by=None):
    """Sum of exact counter deltas over the window, optionally grouped by one label."""
    totals = {}
    for labels, points in window_samples(stack, selector, start, end):
        key = labels.get(by, "") if by else ""
        totals[key] = totals.get(key, 0.0) + counter_delta(points, start.timestamp())
    return totals


def bucket_quantile(q, buckets):
    """histogram_quantile over exact cumulative bucket counts {upper bound: count}."""
    bounds = sorted(buckets)
    # Cumulative counts never fall; exact deltas of lazily created series can, so smooth them.
    cumulative, highest = {}, 0.0
    for bound in bounds:
        highest = max(highest, buckets[bound])
        cumulative[bound] = highest
    if not bounds or highest <= 0:
        return None
    rank = q * cumulative[bounds[-1]]
    lower_bound, lower_count = 0.0, 0.0
    for bound in bounds:
        count = cumulative[bound]
        if count >= rank:
            if bound == float("inf"):
                return lower_bound  # in the open top bucket: its lower edge, as Prometheus does
            width = count - lower_count
            return lower_bound + (bound - lower_bound) * (
                (rank - lower_count) / width if width else 0
            )
        lower_bound, lower_count = bound, count
    return None


def platform_metrics(stack, start, end):
    """Summarize every semaphore_* series over the window, by its declared type.

    Counts are exact deltas between raw samples, not extrapolated rates, so a histogram's
    count is a whole number of observations.
    """
    if stack.prometheus_url() is None:
        return None
    seconds = max(1, int((end - start).total_seconds()))
    at, window = end.timestamp(), f"{seconds}s"
    summary = {}
    for name, entries in sorted(metadata(stack).items()):
        if not name.startswith("semaphore_"):
            continue
        kind = entries[0]["type"]
        if kind == "histogram":
            count = round(sum(exact_increase(stack, f"{name}_count", start, end).values()), 6)
            row = {"type": kind, "count": count}
            if count:
                buckets = {
                    float(le): total
                    for le, total in exact_increase(
                        stack, f"{name}_bucket", start, end, by="le"
                    ).items()
                    if le
                }
                for q in (0.5, 0.95, 0.99):
                    value = bucket_quantile(q, buckets)
                    row[f"p{int(q * 100)}"] = None if value is None else round(value, 6)
            summary[name] = row
        elif kind == "counter":
            total = exact_increase(stack, name, start, end).get("")
            summary[name] = {"type": kind, "increase": None if total is None else round(total, 6)}
        else:
            summary[name] = {
                "type": kind,
                "avg": scalar(prometheus(stack, f"avg_over_time(sum({name})[{window}:2s])", at)),
                "max": scalar(prometheus(stack, f"max_over_time(sum({name})[{window}:2s])", at)),
            }
    return summary


def service_processes(stack, start, end):
    """CPU and peak memory per platform service, from each service's own process metrics.

    Every service exports process_cpu_seconds_total and process_resident_memory_bytes, so this
    reads the same on every target, whatever the host.
    """
    if stack.prometheus_url() is None:
        return None
    seconds = max(1, int((end - start).total_seconds()))
    at, window = end.timestamp(), f"{seconds}s"
    cpu = prometheus(
        stack,
        f'sum by (component) (rate(process_cpu_seconds_total{{job="platform"}}[{window}]))',
        at,
    )
    peak = prometheus(
        stack,
        "max by (component) (max_over_time("
        f'process_resident_memory_bytes{{job="platform"}}[{window}]))',
        at,
    )
    rows = {}
    for row in cpu:
        name = row["metric"].get("component", "?")
        rows.setdefault(name, {})["avg_cpu_percent"] = round(float(row["value"][1]) * 100, 2)
    for row in peak:
        name = row["metric"].get("component", "?")
        rows.setdefault(name, {})["peak_rss_mib"] = round(float(row["value"][1]) / 2**20, 1)
    return dict(sorted(rows.items()))


def container_samples(samples):
    """Summarize sampled CPU and memory per container; worker app containers grouped."""
    out = {}
    for name in sorted({s["name"] for s in samples}):
        rows = [s for s in samples if s["name"] == name]
        out[name] = {
            "avg_cpu_percent": round(statistics.fmean(r["cpu_percent"] for r in rows), 2),
            "peak_cpu_percent": max(r["cpu_percent"] for r in rows),
            "peak_mib": max(r["mem_mib"] for r in rows),
            "samples": len(rows),
        }
    return out


def container_metrics(stack, start, end):
    """CPU seconds and peak memory per container, grouped by role."""
    seconds = max(1, int((end - start).total_seconds()))
    at, window = end.timestamp(), f"{seconds}s"
    cpu = prometheus(
        stack,
        f'sum by (name) (increase(container_cpu_usage_seconds_total{{name!=""}}[{window}]))',
        at,
    )
    mem = prometheus(
        stack,
        f'max by (name) (max_over_time(container_memory_working_set_bytes{{name!=""}}[{window}]))',
        at,
    )
    rows = {}
    for row in cpu:
        rows.setdefault(row["metric"]["name"], {})["cpu_seconds"] = round(float(row["value"][1]), 3)
    for row in mem:
        rows.setdefault(row["metric"]["name"], {})["peak_mib"] = round(
            float(row["value"][1]) / 2**20, 1
        )
    return dict(sorted(rows.items()))


def process_metrics(samples):
    """Summarize sampled CPU and memory per platform process."""
    out = {}
    for name in sorted({s["process"] for s in samples}):
        rows = [s for s in samples if s["process"] == name]
        out[name] = {
            "avg_cpu_percent": round(statistics.fmean(r["cpu_percent"] for r in rows), 2),
            "peak_cpu_percent": max(r["cpu_percent"] for r in rows),
            "peak_rss_mib": round(max(r["rss_kib"] for r in rows) / 1024, 1),
        }
    return out


def percentiles(values):
    """Return n, p50, p95, p99 and max of the values that are present."""
    values = sorted(v for v in values if v is not None)
    if not values:
        return None
    pick = lambda q: values[min(len(values) - 1, int(q * len(values)))]  # noqa: E731
    return {
        "n": len(values),
        "p50": pick(0.5),
        "p95": pick(0.95),
        "p99": pick(0.99),
        "max": values[-1],
    }


def count_values(values):
    """Count the values that are present."""
    counts = {}
    for value in values:
        if value:
            counts[value] = counts.get(value, 0) + 1
    return counts


def client_metrics(report_path):
    """Summarize the load generator's per-session report."""
    return summarize_client(json.loads(Path(report_path).read_bytes()))


SETUP_STAGES = (
    "admission",
    "admission_db",
    "admission_attempt_max",
    "admission_prefix",
    "admission_pick",
    "admission_writes",
    "fence",
    "connect",
    "tls",
    "ingress_check",
    "upstream",
    "total",
)


def session_setup(sessions):
    """Keep hop distributions and their denominators; absent stages are never zero.

    Connect/TLS can be absent on reused connections and ingress_check on direct routes.
    Admission/total coverage lets a qualification detect incomplete instrumentation.
    Upstream includes ingress_check; total includes the other stages, so do not sum them.
    """
    served = [s for s in sessions if s.get("outcome") == "ok"]
    values = {stage: [] for stage in SETUP_STAGES}
    for session in served:
        for stage, value in (session.get("server_setup_ms") or {}).items():
            if stage in values and type(value) in (int, float) and math.isfinite(value):
                if 0 <= value <= 3_600_000:
                    values[stage].append(value)
    return {
        "server_setup_ms": {
            stage: percentiles(samples) for stage, samples in values.items() if samples
        }
        or None,
        "server_setup_coverage": {
            "served": len(served),
            "stages": {
                stage: {"measured": len(samples), "missing": len(served) - len(samples)}
                for stage, samples in values.items()
            },
        },
    }


def summarize_client(report):
    """Summarize the same client observations from already-read receipt bytes."""
    sessions = report.get("sessions", [])
    outcomes = {}
    for s in sessions:
        outcomes[s.get("outcome", "unknown")] = outcomes.get(s.get("outcome", "unknown"), 0) + 1
    # Latencies describe served sessions only; refused sessions are counted in outcomes.
    served = [s for s in sessions if s.get("outcome") == "ok"]
    timing = [s.get("timing") or {} for s in served]
    refusals = {}
    for s in sessions:
        if s.get("outcome") != "ok":
            key = s.get("reason", "unknown")
            refusals[key] = refusals.get(key, 0) + 1
    return {
        "sessions": len(sessions),
        "outcomes": outcomes,
        "refusal_reasons": refusals,
        **session_setup(sessions),
        "queue_wait_ms": percentiles(s.get("queue_wait_ms") for s in served),
        "first_useful_ms": percentiles(s.get("first_useful_ms") for s in served),
        # WebRTC: decoded color switches and the ICE path the browser selected.
        "decoded_color_changes": percentiles(s.get("decoded_color_changes") for s in served),
        "ice_relay_protocols": count_values(s.get("ice_relay_protocol") for s in served),
        "ice_local_candidate_types": count_values(
            s.get("ice_local_candidate_type") for s in served
        ),
        "max_gap_ms": percentiles(s.get("max_gap_ms") for s in served),
        "matched_echo_ms": percentiles(t.get("matched_echo_ms") for t in timing),
        "timing_fields": sorted({k for t in timing for k in t}),
        "usage_clean": (report.get("usage") or {}).get("clean"),
    }


def postgres_samples(samples):
    """Summarize sampled database connections, active queries and lock waits."""
    if not samples:
        return None
    return {
        key: {
            "avg": round(statistics.fmean(s[key] for s in samples), 2),
            "max": max(s[key] for s in samples),
        }
        for key in ("connections", "active", "lock_waits")
    }


def write_observation(path, outcome):
    """Atomically retain the workload's evidence even while live report reads are down."""
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            json.dump(outcome, stream, indent=2, default=str)
            stream.write("\n")
            stream.flush()
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)


def write_report(stack, outcome, out_dir, name):
    """Write report.json and report.md into out_dir; return their paths."""
    start = datetime.fromisoformat(outcome["window"]["start"])
    end = datetime.fromisoformat(
        outcome["window"].get("end") or datetime.now(start.tzinfo).isoformat()
    )
    report = {
        "target": stack.name,
        "run_id": stack.run_id,
        "workload": name,
        "window": {
            "start": start.isoformat(),
            "end": end.isoformat(),
            "seconds": round((end - start).total_seconds(), 1),
        },
        "steps": outcome.get("steps", {}),
        "client": client_metrics(outcome["load_reports"][0])
        if outcome.get("load_reports")
        else None,
        "clients": {
            label: client_metrics(path)
            for label, path in zip(
                outcome.get("load_labels", []), outcome.get("load_reports", []), strict=False
            )
        },
        "extra": {
            k: outcome[k] for k in ("sessions_by_revision", "peak_workers_a") if k in outcome
        },
        "containers": container_samples(outcome.get("container_samples", [])),
        "processes": process_metrics(outcome.get("process_samples", [])),
        "postgres_activity": postgres_samples(outcome.get("postgres_samples", [])),
        "worker": outcome.get("worker"),
    }
    report["steps"] = clean_steps(report["steps"])
    for key, collect in {
        "platform": lambda: platform_metrics(stack, start, end),
        "postgres_top": stack.database_top,
        "services": lambda: service_processes(stack, start, end),
        "cloud": lambda: stack.cloud_metrics(start, end),
        "environment": stack.describe,
    }.items():
        try:
            report[key] = collect()
        except Exception as error:
            report[key] = None
            report.setdefault("source_errors", {})[key] = type(error).__name__
    path = out_dir / "report.json"
    write_observation(path, report)
    (out_dir / "report.md").write_text(markdown(report))
    return {"json": str(path), "markdown": str(out_dir / "report.md")}


def clean_steps(steps):
    """Steps without their status; a step may be a dict of timings or a bare number."""
    return {
        name: {k: v for k, v in step.items() if k != "status"} if isinstance(step, dict) else step
        for name, step in steps.items()
    }


def step_lines(steps):
    """One Markdown line per step: its timings, or its value when it is a bare number."""
    lines = []
    for name, step in steps.items():
        if isinstance(step, dict):
            lines.append(
                f"- {name}: " + ", ".join(f"{k} {v}" for k, v in step.items() if k.endswith("_s"))
            )
        else:
            lines.append(f"- {name}: {step}")
    return lines


def markdown(r):
    """Render the report as Markdown tables."""
    lines = [
        f"# {r.get('target', 'local').capitalize()} run {r['run_id']}: {r.get('workload', '')}",
        "",
        f"Window: {r['window']['start']} to {r['window']['end']} ({r['window']['seconds']} s)",
        "",
    ]
    if r.get("environment"):
        lines += [
            "Environment: " + ", ".join(f"{k} {v}" for k, v in r["environment"].items()),
            "",
        ]
    lines += step_lines(r["steps"])
    if r.get("source_errors"):
        lines += ["", "## Unavailable report sources", ""]
        lines += [f"- {source}: {error}" for source, error in r["source_errors"].items()]
    for name, step in r.get("extra", {}).items():
        lines.append(f"- {name}: {step}")
    phases = r.get("clients") or ({"load": r["client"]} if r["client"] else {})
    for label, c in phases.items():
        lines += [
            "",
            f"## Client: {label}",
            "",
            f"Sessions {c['sessions']}, outcomes {c['outcomes']}",
            "",
            "| Measure | n | p50 | p95 | p99 | max |",
            "| --- | --- | --- | --- | --- | --- |",
        ]
        if c.get("refusal_reasons"):
            lines.insert(-2, f"Refusals: {c['refusal_reasons']}")
            lines.insert(-2, "")
        for key in ("ice_relay_protocols", "ice_local_candidate_types"):
            if c.get(key):
                lines.insert(-2, f"{key}: {c[key]}")
                lines.insert(-2, "")
        for key in (
            "queue_wait_ms",
            "first_useful_ms",
            "matched_echo_ms",
            "decoded_color_changes",
            "max_gap_ms",
        ):
            p = c.get(key)
            if p:
                lines.append(
                    f"| {key} | {p['n']} | {p['p50']} | {p['p95']} | {p['p99']} | {p['max']} |"
                )
        for stage, p in (c.get("server_setup_ms") or {}).items():
            lines.append(
                f"| setup.{stage}_ms | {p['n']} | {p['p50']} | {p['p95']} "
                f"| {p['p99']} | {p['max']} |"
            )
        coverage = c.get("server_setup_coverage")
        if coverage:
            counts = ", ".join(
                f"{stage} {count['measured']}/{coverage['served']}"
                for stage, count in coverage["stages"].items()
            )
            lines += [
                "",
                f"Setup timing coverage (measured/served): {counts}.",
                "Connect/TLS may be absent on reused connections; ingress_check on direct routes. "
                "Upstream includes ingress_check; total includes other stages. Do not sum stages.",
            ]
    lines += ["", "## Platform metrics", "", "| Metric | Type | Values |", "| --- | --- | --- |"]
    for name, row in (r["platform"] or {}).items():
        values = ", ".join(f"{k} {v}" for k, v in row.items() if k != "type" and v is not None)
        if values and not values.endswith(" 0.0"):
            lines.append(f"| `{name}` | {row['type']} | {values} |")
    lines += [
        "",
        "## Processes",
        "",
        "| Process | avg CPU % | peak CPU % | peak RSS MiB |",
        "| --- | --- | --- | --- |",
    ]
    for name, row in r["processes"].items():
        lines.append(
            f"| {name} | {row['avg_cpu_percent']} | {row['peak_cpu_percent']} "
            f"| {row['peak_rss_mib']} |"
        )
    if r.get("services"):
        lines += [
            "",
            "## Services (own process metrics)",
            "",
            "| Service | avg CPU % | peak RSS MiB |",
            "| --- | --- | --- |",
        ]
        for name, row in r["services"].items():
            lines.append(f"| {name} | {row.get('avg_cpu_percent')} | {row.get('peak_rss_mib')} |")
    if r.get("cloud"):
        lines += ["", "## Cloud metrics", "", "| Metric | avg | max |", "| --- | --- | --- |"]
        for name, row in r["cloud"].items():
            if isinstance(row, dict):
                lines.append(f"| {name} | {row.get('avg')} | {row.get('max')} |")
            else:
                lines.append(f"| {name} | {row} | |")
    lines += [
        "",
        "## Containers",
        "",
        "| Container | avg CPU % | peak CPU % | peak MiB |",
        "| --- | --- | --- | --- |",
    ]
    for name, row in r["containers"].items():
        lines.append(
            f"| {name} | {row['avg_cpu_percent']} | {row['peak_cpu_percent']} | {row['peak_mib']} |"
        )
    if r.get("postgres_activity"):
        lines += [
            "",
            "## PostgreSQL activity",
            "",
            "| Measure | avg | max |",
            "| --- | --- | --- |",
        ]
        for key, row in r["postgres_activity"].items():
            lines.append(f"| {key} | {row['avg']} | {row['max']} |")
    lines += ["", "## Slowest PostgreSQL statements (total time)", ""]
    if isinstance(r["postgres_top"], list):
        lines += [
            "| total ms | calls | mean ms | max ms | query |",
            "| --- | --- | --- | --- | --- |",
        ]
        for row in r["postgres_top"]:
            query = row.get("query", "").replace("|", "\\|")
            lines.append(
                f"| {row.get('total_ms')} | {row.get('calls')} | {row.get('mean_ms')} "
                f"| {row.get('max_ms')} | `{query}` |"
            )
    else:
        lines.append(f"Unavailable: {r['postgres_top']}")
    return "\n".join(lines) + "\n"
