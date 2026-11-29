"""Plan 28 cost records and successful-minute accounting for a frozen workload window.

Run with --input <records.json> --output <economics.json>. Inputs carry observed costs,
allocation shares, GPU lifecycle intervals and workload-client success intervals.
"""

from __future__ import annotations

import argparse
import json
from decimal import Decimal
from itertools import pairwise
from pathlib import Path

from benchmark import _instant
from report import write_observation


def _interval(row):
    start, end = _instant(row["started_at"]), _instant(row["ended_at"])
    if start >= end:
        raise ValueError("an accounting interval must have a positive duration")
    return start, end


def _merged(intervals):
    merged = []
    for start, end in sorted(intervals):
        if merged and start <= merged[-1][1]:
            merged[-1] = (merged[-1][0], max(end, merged[-1][1]))
        else:
            merged.append((start, end))
    return merged


def _seconds(intervals):
    return sum((end - start).total_seconds() for start, end in _merged(intervals))


def _inside(interval, containers):
    start, end = interval
    return any(left <= start and end <= right for left, right in containers)


def summarize(records):
    """Reconcile recorded cost shares and client-qualified minutes without hiding gaps."""
    window = _interval(records["window"])
    currency = records["currency"]
    if not isinstance(currency, str) or not currency:
        raise ValueError("one currency is required")
    workloads = {}
    for name in records["workloads"]:
        if not name or name in workloads:
            raise ValueError("workload identities must be nonempty and unique")
        workloads[name] = {
            "offered_sessions": 0,
            "connected_sessions": 0,
            "useful_sessions": 0,
            "successful_seconds": 0.0,
            "connected_seconds": 0.0,
            "serving_cost_micros": 0,
            "test_cost_micros": 0,
            "gpu_seconds": 0.0,
            "gpu_states_s": {},
        }
    sessions, connections = set(), {}
    for session in records["sessions"]:
        identity = session["session_id"]
        if not identity or identity in sessions:
            raise ValueError("duplicate or empty session identity")
        sessions.add(identity)
        name, resource = session["workload"], session.get("resource_id", "")
        connected = _merged([_interval(row) for row in session["connected_intervals"]])
        useful = _merged([_interval(row) for row in session["successful_intervals"]])
        if any(not _inside(row, [window]) for row in connected):
            raise ValueError("a connection falls outside the accounting window")
        if any(not _inside(row, connected) for row in useful):
            raise ValueError("successful intervals must be inside connected intervals")
        workloads[name]["successful_seconds"] += _seconds(useful)
        workloads[name]["connected_seconds"] += _seconds(connected)
        workloads[name]["offered_sessions"] += 1
        workloads[name]["connected_sessions"] += bool(connected)
        workloads[name]["useful_sessions"] += bool(useful)
        if connected:
            if not resource:
                raise ValueError("a connected session requires a resource identity")
            connections.setdefault(resource, []).extend(
                (start, end, name) for start, end in connected
            )

    resources = set()
    for resource in records["resources"]:
        identity, name = resource["resource_id"], resource["workload"]
        if not identity or identity in resources:
            raise ValueError("duplicate or empty resource identity")
        resources.add(identity)
        span = _interval(resource)
        count = resource["gpu_count"]
        if type(count) is not int or count < 0 or not _inside(span, [window]):
            raise ValueError("invalid GPU resource interval or count")
        states = sorted((_interval(row), row["state"]) for row in resource["states"])
        previous = span[0]
        for (start, end), state in states:
            if state not in {"startup", "ready_idle", "recycle", "release"}:
                raise ValueError("unknown GPU lifecycle state")
            if start < previous or not _inside((start, end), [span]):
                raise ValueError("overlapping or out-of-bounds lifecycle intervals")
            previous = end
        connected = []
        for start, end, workload in connections.get(identity, []):
            if workload != name or not _inside((start, end), [span]):
                raise ValueError("a session does not belong to its resource interval")
            connected.append((start, end))
        connected = _merged(connected)
        boundaries = {span[0], span[1]}
        for start, end in connected:
            boundaries.update((start, end))
        for (start, end), _ in states:
            boundaries.update((start, end))
        boundaries = sorted(boundaries)
        totals = workloads[name]
        for start, end in pairwise(boundaries):
            state = next(
                (state for interval, state in states if _inside((start, end), [interval])),
                "unknown",
            )
            if _inside((start, end), connected):
                if state not in {"ready_idle", "unknown"}:
                    raise ValueError("serving overlaps startup, recycle or release")
                state = "serving"
            seconds = (end - start).total_seconds() * count
            totals["gpu_states_s"][state] = totals["gpu_states_s"].get(state, 0.0) + seconds
            totals["gpu_seconds"] += seconds
    if set(connections) - resources:
        raise ValueError("session resource is missing from the resource inventory")

    components = []
    seen, sources = set(), set()
    allocated, unallocated = 0, 0
    for component in records["costs"]:
        identity, amount = component["id"], component["amount_micros"]
        if not identity or identity in seen or type(amount) is not int or amount < 0:
            raise ValueError("duplicate cost component or invalid amount")
        seen.add(identity)
        source, scope = component["source"], component["scope"]
        if (
            source not in {"estimate", "invoice"}
            or scope not in {"serving", "test"}
            or not component["evidence_ref"]
        ):
            raise ValueError("cost source, scope and evidence are required")
        if component["currency"] != currency:
            raise ValueError("mixed currencies require conversion before accounting")
        if not _inside(_interval(component), [window]):
            raise ValueError("cost charges must belong to the accounting window")
        sources.add(source)
        shares = {name: Decimal(str(share)) for name, share in component["shares"].items()}
        if (
            any(not v.is_finite() or v < 0 or v > 1 for v in shares.values())
            or sum(shares.values()) > 1
        ):
            raise ValueError("cost shares must be finite and total at most one")
        assigned = {}
        for name, share in shares.items():
            value = int(amount * share)
            workloads[name][scope + "_cost_micros"] += value
            assigned[name] = value
        remainder = amount - sum(assigned.values())
        allocated += sum(assigned.values())
        unallocated += remainder
        components.append(
            {**component, "assigned_micros": assigned, "unallocated_micros": remainder}
        )

    total_cost = sum(c["amount_micros"] for c in components)
    for totals in workloads.values():
        successful = totals["successful_seconds"] / 60
        gpu_hours = totals["gpu_seconds"] / 3600
        totals["successful_minutes"] = successful
        totals["total_cost_micros"] = totals["serving_cost_micros"] + totals["test_cost_micros"]
        totals["cost_per_successful_minute_micros"] = (
            totals["total_cost_micros"] / successful if successful else None
        )
        totals["service_cost_per_successful_minute_micros"] = (
            totals["serving_cost_micros"] / successful if successful else None
        )
        totals["useful_minutes_per_gpu_hour"] = successful / gpu_hours if gpu_hours else None
        idle_minutes = totals["gpu_states_s"].get("ready_idle", 0) / 60
        totals["warm_gpu_minutes_per_successful_minute"] = (
            idle_minutes / successful if successful else None
        )
        totals["recycle_gpu_seconds_per_connected_session"] = (
            totals["gpu_states_s"].get("recycle", 0) / totals["connected_sessions"]
            if totals["connected_sessions"]
            else None
        )
    expected = set(records["expected_cost_components"])
    if not expected:
        raise ValueError("the expected cost inventory must be declared")
    missing = sorted(expected - seen)
    successful_minutes = sum(w["successful_minutes"] for w in workloads.values())
    return {
        "schema_version": 1,
        "window": records["window"],
        "currency": currency,
        "cost_basis": sorted(sources),
        "missing_cost_components": missing,
        "unexpected_cost_components": sorted(seen - expected),
        "allocation_rule": records["allocation_rule"],
        "total_cost_micros": total_cost,
        "successful_minutes": successful_minutes,
        "campaign_cost_per_successful_minute_micros": (
            total_cost / successful_minutes if successful_minutes else None
        ),
        "allocated_cost_micros": allocated,
        "unallocated_cost_micros": unallocated,
        "cost_components": components,
        "workloads": workloads,
        "complete_cost_inventory": not missing and seen == expected,
    }


def main():
    """Write the reconciled report from explicit, credential-free accounting records."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    summary = summarize(json.loads(args.input.read_text()))
    write_observation(args.output, summary)


if __name__ == "__main__":
    main()
