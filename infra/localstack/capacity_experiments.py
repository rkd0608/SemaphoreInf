"""Offline Plan 28 warm-floor controls and cost-versus-wait comparison.

`plan --input controls.json --out DIR` writes candidate app/workload files, never launches.
`report --plan DIR/plan.json --observations observations.json --out report.json` keeps
incomplete arms visible. Observations are credential-free collector output, not authority
to allocate capacity. Go's `load --plan` remains the strict workload validation gate.
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import math
import re
from itertools import pairwise
from pathlib import Path

from benchmark import _instant
from capacity_observations import join_readiness, validate_clock_policy
from economics import summarize as summarize_economics


def encoded(value):
    """Serialize credential-free controls deterministically for file hashing."""
    return (
        json.dumps(value, sort_keys=True, ensure_ascii=False, indent=2, allow_nan=False) + "\n"
    ).encode()


def digest(value):
    """Hash the exact bytes written by the offline planner."""
    return hashlib.sha256(encoded(value)).hexdigest()


def arrival_digest(arrivals):
    """Hash the integer-only schedule using the Go runner's canonical encoding."""
    # Matches loadtest.Arrival field order and Go's compact JSON encoding exactly.
    ordered = [{"offset_ms": a["offset_ms"], "duration_ms": a["duration_ms"]} for a in arrivals]
    return hashlib.sha256(json.dumps(ordered, separators=(",", ":")).encode()).hexdigest()


def integer(value, name, low, high):
    """Reject booleans and fractional or unbounded experiment counts."""
    if type(value) is not int or not low <= value <= high:
        raise ValueError(f"{name} must be an integer from {low} to {high}")
    return value


def make_plan(controls):
    """Freeze paired offered work; min_warm is a total floor, never a reserved spare."""
    spec, workload = copy.deepcopy(controls["base_spec"]), copy.deepcopy(controls["base_workload"])
    base = integer(controls["base_replicas"], "base_replicas", 1, 63)
    cap = integer(spec["scaling"]["max_replicas"], "max_replicas", base + 1, 64)
    if spec["scaling"]["min_warm"] != base:
        raise ValueError("the base spec must already declare base_replicas as its warm floor")
    gpu_count = integer(spec["gpu"]["count"], "gpu.count", 0, 8)
    gpu_cap = integer(controls["max_simultaneous_gpus"], "max_simultaneous_gpus", 0, 512)
    if cap * gpu_count > gpu_cap:
        raise ValueError("the common replica cap exceeds the declared simultaneous GPU cap")
    if not re.search(r"@sha256:[0-9a-f]{64}$", spec["image"]):
        raise ValueError("the experiment needs a digest-pinned image")
    if workload["app"] != spec["name"]:
        raise ValueError("workload and app spec must identify the same app")
    if any(
        workload.get(k)
        for k in ("profile", "arrivals", "direct_websocket_url", "direct_stream_url")
    ):
        raise ValueError("use an unprofiled base workload without a separate direct comparison")
    concurrency = integer(workload["concurrency"], "concurrency", 1, 1000)
    burst = integer(controls["burst_size"], "burst_size", 2, concurrency)
    minimum = integer(controls["minimum_wait_samples"], "minimum_wait_samples", 1, 10000)
    tail = integer(controls["observation_tail_ms"], "observation_tail_ms", 0, 86400000)
    clock_policy = controls.get("clock_policy")
    if clock_policy is not None:
        validate_clock_policy(clock_policy)
    components = controls["expected_cost_components"]
    if (
        not isinstance(components, list)
        or not components
        or any(not isinstance(c, str) or not c for c in components)
        or len(set(components)) != len(components)
    ):
        raise ValueError("freeze a nonempty, unique expected cost inventory")
    cohorts = controls["cohorts"]
    if not cohorts or len(cohorts) > 20:
        raise ValueError("declare between one and twenty cohorts explicitly")
    arms, names = [], set()
    for cohort in cohorts:
        name = cohort["name"]
        if (
            not isinstance(name, str)
            or not re.fullmatch(r"[a-z][a-z0-9-]{0,31}", name)
            or name in names
        ):
            raise ValueError("cohort names must be distinct safe identifiers")
        names.add(name)
        duration = integer(cohort["duration_ms"], "duration_ms", 1, 86400000)
        count = integer(cohort["sessions"], "sessions", burst, 10000)
        if count < minimum:
            raise ValueError("each cohort needs at least the declared minimum wait samples")
        interval = integer(cohort["interval_ms"], "interval_ms", 1, 86400000)
        if duration > spec["session"]["max_duration_s"] * 1000:
            raise ValueError("offered length exceeds the pinned app's session limit")
        for pattern in ("steady", "burst"):
            arrivals = [
                {
                    "offset_ms": (i if pattern == "steady" else i // burst * burst) * interval,
                    "duration_ms": duration,
                }
                for i in range(count)
            ]
            end = max(a["offset_ms"] + a["duration_ms"] for a in arrivals)
            if end > 86400000:
                raise ValueError("explicit arrival schedules must end within 24 hours")
            for extra in (0, 1):
                app, load = copy.deepcopy(spec), copy.deepcopy(workload)
                app["scaling"]["min_warm"] = base + extra
                load.pop("profile", None)
                load["session_seconds"], load["arrival_interval_ms"] = 0, 0
                load["sessions"], load["min_warm"] = count, base + extra
                load["arrivals"] = copy.deepcopy(arrivals)
                arms.append(
                    {
                        "id": f"{name}-{pattern}-warm{extra}",
                        "pair": f"{name}-{pattern}",
                        "extra_warm_floor": extra,
                        "spec": app,
                        "workload": load,
                        "spec_file_sha256": digest(app),
                        "workload_sha256": digest(load),
                        "arrival_sha256": arrival_digest(arrivals),
                        "offered_minutes": count * duration / 60000,
                        "offered_window_ms": end,
                        "observation_tail_ms": tail,
                    }
                )
    order = controls.get("execution_order", "paired")
    if order not in ("paired", "floor_grouped"):
        raise ValueError("unsupported capacity execution_order")
    if order == "floor_grouped":
        arms.sort(key=lambda arm: arm["extra_warm_floor"])
    return {
        "schema_version": 1,
        "kind": "candidate-controls",
        "execution_order": order,
        "launch_ready": False,
        "controls_sha256": digest(controls),
        "max_simultaneous_gpus": gpu_cap,
        "minimum_wait_samples": minimum,
        "clock_policy": copy.deepcopy(clock_policy),
        "expected_cost_components": list(components),
        "arms": arms,
        "total_offered_minutes": sum(a["offered_minutes"] for a in arms),
        "total_offered_and_tail_minutes": sum(
            (a["offered_window_ms"] + tail) / 60000 for a in arms
        ),
        "execution": (
            "sequential arms, confirmed empty prior app fleet, then attest the starting floor"
        ),
        "remaining_freeze": [
            "strict CLI workload/app validation",
            "collector and local lifecycle rehearsal",
            "exact diff review and fresh worker bake",
            "setup/admission/recycle/retained-resource runtime and current cost estimate",
            "fresh paid authorization",
        ],
    }


def write_plan(plan, directory):
    """Write a new candidate directory without overwriting a previous freeze."""
    directory.mkdir(parents=True, exist_ok=False)
    for arm in plan["arms"]:
        (directory / (arm["id"] + ".app.json")).write_bytes(encoded(arm["spec"]))
        (directory / (arm["id"] + ".workload.json")).write_bytes(encoded(arm["workload"]))
    (directory / "plan.json").write_bytes(encoded(plan))


def distribution(values):
    """Expose sample counts and nearest-rank quantiles; absent samples stay null."""
    values = sorted(values)
    return {
        "samples": len(values),
        **{
            label: values[math.ceil(len(values) * p) - 1] if values else None
            for label, p in (("p50", 0.5), ("p95", 0.95), ("p99", 0.99))
        },
    }


def _seconds(left, right):
    return (_instant(right) - _instant(left)).total_seconds()


def _arm_report(arm, observation, plan):
    problems, waits, refused, outcomes = [], [], 0, {}
    result = {
        "id": arm["id"],
        "pair": arm["pair"],
        "extra_warm_floor": arm["extra_warm_floor"],
        "offered_sessions": len(arm["workload"]["arrivals"]),
        "offered_minutes": arm["offered_minutes"],
    }
    if (
        digest(arm["workload"]) != arm["workload_sha256"]
        or digest(arm["spec"]) != arm["spec_file_sha256"]
    ):
        raise ValueError("plan files do not match their frozen hashes")
    if arrival_digest(arm["workload"]["arrivals"]) != arm["arrival_sha256"]:
        raise ValueError("plan arrival digest mismatch")
    if observation is None:
        return {
            **result,
            "comparable": False,
            "waiting_comparable": False,
            "waiting_problems": ["missing observation"],
            "problems": ["missing observation"],
            "admitted_wait_ms": distribution([]),
            "refusal_rate": None,
            "warm_hit_rate": None,
            "economics": None,
            "cost_wait_point": None,
        }
    load = observation["load_report"]
    if (
        load.get("workload_sha256") != arm["workload_sha256"]
        or load.get("arrival_sha256") != arm["arrival_sha256"]
    ):
        problems.append("load report does not match the frozen workload/schedule")
    if observation.get("applied_spec") != arm["spec"]:
        problems.append("applied spec differs from frozen controls")
    # Native spec digest and app revision are distinct from the raw spec-file hash.
    identity = observation.get("identity", {})
    if not all(
        identity.get(k)
        for k in (
            "app_id",
            "revision_id",
            "spec_digest",
            "artifact_digest",
            "placement",
            "worker_epochs",
            "replica_generations",
        )
    ):
        problems.append("incomplete app/revision/artifact/worker identity evidence")
    readiness = None
    if observation.get("capacity_samples") is not None:
        validation = observation.get("controls_validation", {})
        if (
            any(
                validation.get(k) != arm[k]
                for k in ("workload_sha256", "arrival_sha256", "spec_file_sha256")
            )
            or validation.get("native_spec_sha256") != identity.get("spec_digest")
            or not validation.get("native_spec_sha256")
        ):
            problems.append("native spec digest is not bound to offline-validated control files")
        if (
            plan.get("clock_policy") is None
            or observation.get("clock_policy") != plan["clock_policy"]
        ):
            problems.append("clock policy is absent or differs from frozen controls")
        if plan.get("clock_policy") is not None:
            readiness = join_readiness(
                load,
                observation["capacity_samples"],
                {
                    "organization": arm["workload"].get("org", ""),
                    "app": arm["spec"]["name"],
                    "app_id": identity.get("app_id", ""),
                    "revision_id": identity.get("revision_id", ""),
                    "spec_sha256": identity.get("spec_digest", ""),
                },
                plan["clock_policy"],
            )
            if readiness["unknown"] or readiness.get("problems"):
                problems.append("generation readiness or clock evidence is incomplete")
    initial = observation.get("initial_capacity", {})
    if observation.get("capacity_samples") is not None:
        initial = (
            (readiness.get("observed_initial_capacity") or {}) if readiness is not None else {}
        )
    if (
        initial.get("ready_idle_replicas") != arm["spec"]["scaling"]["min_warm"]
        or initial.get("busy_replicas") != 0
        or initial.get("recycling_replicas") != 0
        or initial.get("foreign_replicas") != 0
        or not initial.get("evidence_ref")
    ):
        problems.append("initial ready-idle floor or prior-fleet isolation is unproved")
    generator = load.get("generator", {})
    sessions = load.get("sessions", [])
    if generator.get("generator_bound") is not False or generator.get("skipped_arrivals") != 0:
        problems.append("load generator is missing or saturated")
    if (
        generator.get("arrival_samples") != len(sessions)
        or generator.get("arrival_lateness_p99_ms", math.inf) > 10
    ):
        problems.append("arrival timing evidence is missing or late")
    if load.get("usage", {}).get("clean") is not True:
        problems.append("usage reconciliation is missing or unclean")
    if _seconds(load["started_at"], load["ended_at"]) < 0:
        problems.append("invalid load observation interval")
    arrivals = arm["workload"]["arrivals"]
    by_index = {}
    known = {"ok", "refused", "connect_error", "no_media", "media_stall", "disconnected"}
    for row in sessions:
        index = row["index"]
        if (
            type(index) is not int
            or not 0 <= index < len(arrivals)
            or index in by_index
            or row.get("attempt") != 1
        ):
            problems.append("missing/duplicate/unexpected attempt identity")
            continue
        by_index[index] = row
        outcome = row.get("outcome")
        outcomes[outcome] = outcomes.get(outcome, 0) + 1
        refused += outcome == "refused"
        if outcome not in known:
            problems.append("cancelled, generator-limited or unknown outcome")
        arrival = arrivals[index]
        late = row.get("arrival_lateness_ms")
        if type(late) not in (int, float) or not math.isfinite(late) or late < 0:
            problems.append("missing or invalid per-attempt arrival timing")
        if row.get("planned_seconds") != arrival["duration_ms"] / 1000:
            problems.append("observed offered duration differs from plan")
        if row.get("requested_at") and (row.get("admitted_at") or row.get("upgraded_at")):
            wait = (
                _seconds(row["requested_at"], row.get("admitted_at") or row["upgraded_at"]) * 1000
            )
            if not math.isfinite(wait) or wait < 0:
                problems.append("negative admission interval")
            else:
                waits.append(wait)
        elif outcome == "ok":
            problems.append("successful attempt lacks admission timestamps")
    if set(by_index) != set(range(len(arrivals))):
        problems.append("not every offered arrival has exactly one result")
    if by_index.get(0, {}).get("scheduled_at"):
        origin = _instant(by_index[0]["scheduled_at"])
        offset0 = arrivals[0]["offset_ms"]
        for index, row in by_index.items():
            if (
                not row.get("scheduled_at")
                or abs(
                    (_instant(row["scheduled_at"]) - origin).total_seconds() * 1000
                    - (arrivals[index]["offset_ms"] - offset0)
                )
                > 0.01
            ):
                problems.append("observed scheduled offsets differ from frozen arrivals")
    else:
        problems.append("missing schedule origin")
    if len(waits) < plan["minimum_wait_samples"]:
        problems.append("fewer admitted wait samples than the declared minimum")
    window = observation.get("observation_window")
    if not window or (
        _seconds(window["started_at"], load["started_at"]) < 0
        or _seconds(load["ended_at"], window["ended_at"]) < arm["observation_tail_ms"] / 1000
    ):
        problems.append("observation window omits load time or declared observation tail")
    waiting_problems = sorted(set(problems))
    accounting = observation.get("economics_records")
    economics = summarize_economics(accounting) if accounting is not None else None
    if economics is None:
        problems.append("missing cost and GPU lifecycle inventory")
    else:
        if set(accounting["expected_cost_components"]) != set(plan["expected_cost_components"]):
            problems.append("cost inventory differs from frozen controls")
        if not economics["complete_cost_inventory"] or economics["unallocated_cost_micros"]:
            problems.append("incomplete or unallocated costs")
        if accounting["window"] != observation.get("observation_window"):
            problems.append("cost window does not match the observed lifecycle window")
        if (
            _seconds(accounting["window"]["started_at"], load["started_at"]) < 0
            or _seconds(load["ended_at"], accounting["window"]["ended_at"])
            < arm["observation_tail_ms"] / 1000
        ):
            problems.append("accounting omits load time or declared observation tail")
        expected_sessions = {row.get("session_id") for row in sessions if row.get("session_id")}
        if {s["session_id"] for s in accounting["sessions"]} != expected_sessions:
            problems.append("economics session inventory differs from load results")
        if accounting["workloads"] != [arm["id"]]:
            problems.append("accounting workload identity differs from arm")
        for session in accounting["sessions"]:
            if session["successful_intervals"] and not session.get("qualification_evidence_ref"):
                problems.append("useful intervals lack workload-client qualification evidence")
        for value in economics["workloads"].values():
            if not value["successful_minutes"]:
                problems.append("no workload-qualified useful minutes for a cost comparison")
            if value["gpu_states_s"].get("unknown", 0):
                problems.append("unknown GPU lifecycle time")
        boundaries = sorted(
            {r[k] for r in accounting["resources"] for k in ("started_at", "ended_at")},
            key=_instant,
        )
        for at in boundaries:
            live = [
                r
                for r in accounting["resources"]
                if _instant(r["started_at"]) <= _instant(at) < _instant(r["ended_at"])
            ]
            if (
                sum(r["gpu_count"] for r in live) > plan["max_simultaneous_gpus"]
                or len(live) > arm["spec"]["scaling"]["max_replicas"]
            ):
                problems.append("observed capacity exceeds the frozen cap")
    # Generation readiness does not prove continuous slot/lease eligibility.
    useful = None if economics is None else economics["workloads"].get(arm["id"])
    curve = (
        None
        if useful is None
        else {
            "currency": economics["currency"],
            "cost_basis": economics["cost_basis"],
            "admitted_wait_p95_ms": distribution(waits)["p95"],
            "successful_minutes": useful["successful_minutes"],
            "service_cost_per_successful_minute_micros": useful[
                "service_cost_per_successful_minute_micros"
            ],
            "total_cost_per_successful_minute_micros": useful["cost_per_successful_minute_micros"],
            "gpu_seconds": useful["gpu_seconds"],
            "warm_idle_gpu_seconds": useful["gpu_states_s"].get("ready_idle", 0),
        }
    )
    return {
        **result,
        "comparable": not problems,
        "waiting_comparable": not waiting_problems,
        "waiting_problems": waiting_problems,
        "problems": sorted(set(problems)),
        "outcomes": outcomes,
        "admitted_wait_ms": distribution(waits),
        "refusal_rate": refused / len(arrivals),
        "warm_hit_rate": None,
        "warm_hit_evidence": "continuous slot/lease eligibility history remains unproved",
        "generation_readiness": readiness,
        "economics": economics,
        "cost_wait_point": curve,
    }


def compare(plan, observations):
    """Expose paired evidence, with conditional admitted-wait percentiles and all outcomes."""
    if plan.get("schema_version") != 1 or plan.get("kind") != "candidate-controls":
        raise ValueError("unsupported capacity plan")
    seen, indexed = set(), {}
    for observation in observations:
        name = observation["arm_id"]
        if name in seen or name not in {a["id"] for a in plan["arms"]}:
            raise ValueError("duplicate or unexpected observed arm")
        seen.add(name)
        indexed[name] = observation
    campaign_problems = []
    windows = sorted(
        (o["observation_window"] for o in observations if o.get("observation_window")),
        key=lambda w: _instant(w["started_at"]),
    )
    for previous, current in pairwise(windows):
        if _instant(current["started_at"]) < _instant(previous["ended_at"]):
            campaign_problems.append(
                "arm accounting windows overlap despite sequential execution controls"
            )
    arms = [_arm_report(a, indexed.get(a["id"]), plan) for a in plan["arms"]]
    pairs = []
    for name in dict.fromkeys(a["pair"] for a in plan["arms"]):
        planned = [a for a in plan["arms"] if a["pair"] == name]
        if len(planned) != 2 or {a["extra_warm_floor"] for a in planned} != {0, 1}:
            raise ValueError("each comparison needs exactly two warm-floor arms")
        left, right = sorted(planned, key=lambda a: a["extra_warm_floor"])
        # Workload min_warm is reporting metadata. Every other byte of offered controls stays fixed.
        loads = [dict(a["workload"], min_warm=0) for a in (left, right)]
        specs = [copy.deepcopy(a["spec"]) for a in (left, right)]
        for spec in specs:
            spec["scaling"]["min_warm"] = 0
        if (
            loads[0] != loads[1]
            or specs[0] != specs[1]
            or left["arrival_sha256"] != right["arrival_sha256"]
        ):
            raise ValueError("paired arms differ beyond the warm floor")
        points = [a for a in arms if a["pair"] == name]
        pair_problems = list(campaign_problems)
        waiting_problems = list(campaign_problems)
        if all(a["waiting_comparable"] for a in points):
            identities = [indexed[a["id"]]["identity"] for a in planned]
            if any(
                identities[0][key] != identities[1][key]
                for key in ("app_id", "artifact_digest", "placement")
            ):
                waiting_problems.append(
                    "paired app incarnation, artifact or placement identity differs"
                )
        else:
            waiting_problems.append("one or more arms lack comparable waiting evidence")
        comparable = all(a["comparable"] for a in points) and not pair_problems
        if comparable:
            identities = [indexed[a["id"]]["identity"] for a in planned]
            if any(
                identities[0][key] != identities[1][key]
                for key in ("app_id", "artifact_digest", "placement")
            ):
                pair_problems.append(
                    "paired app incarnation, artifact or placement identity differs"
                )
            currencies = {a["economics"]["currency"] for a in points}
            bases = {tuple(a["economics"]["cost_basis"]) for a in points}
            if len(currencies) != 1 or len(bases) != 1:
                pair_problems.append("paired currencies or estimate/invoice bases differ")
            comparable = not pair_problems
        pairs.append(
            {
                "pair": name,
                "comparable": comparable,
                "waiting_comparable": not waiting_problems,
                "waiting_problems": waiting_problems,
                "problems": pair_problems,
                "arm_ids": [a["id"] for a in points],
            }
        )
    return {
        "schema_version": 1,
        "plan_sha256": digest(plan),
        "arms": arms,
        "pairs": pairs,
        "qualification": (
            "observed comparison only; admitted waits exclude refusals, "
            "which are reported separately; no default changes"
        ),
        "warm_hit_rate_available": False,
    }


def main():
    """Generate controls or summarize explicit observations without launching workloads."""
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    planning = commands.add_parser("plan")
    planning.add_argument("--input", type=Path, required=True)
    planning.add_argument("--out", type=Path, required=True)
    reporting = commands.add_parser("report")
    reporting.add_argument("--plan", type=Path, required=True)
    reporting.add_argument("--observations", type=Path, required=True)
    reporting.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if args.command == "plan":
        write_plan(make_plan(json.loads(args.input.read_text())), args.out)
    else:
        args.out.write_bytes(
            encoded(
                compare(
                    json.loads(args.plan.read_text()), json.loads(args.observations.read_text())
                )
            )
        )


if __name__ == "__main__":
    main()
