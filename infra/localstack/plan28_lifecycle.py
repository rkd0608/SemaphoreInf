"""Bind the prepared CPU lifecycle to its session, worker starts and cleanup evidence."""

import hashlib
import json
import math

LIFECYCLE_CHECKS = {
    "P28-SESSION": {
        "readiness and warm-up": "One cold CPU start through a successful gateway-path probe",
        "WebSocket/HTTP stream and declared WebRTC cohort": (
            "One granted WebSocket Echo exchange timed through first useful output"
        ),
    },
    "P28-RECYCLE": {
        "fresh generation, cleanup phases and release evidence": (
            "One fresh CPU generation with timed cleanup phases and an accepted release check"
        ),
        "artifact/secret/profile integrity": (
            "A Docker CPU worker with verified prepared artifacts and read-only pinned secrets"
        ),
    },
    "P28-CAPACITY": {
        "generation readiness distinct from full warm eligibility": (
            "One exact generation ready before admission; full warm eligibility remains unknown"
        ),
    },
    "P28-CLOSE": {
        "per-case verdict including blocked/failed rows": "All draft cases in one retained report",
        "saved raw observations": "Lifecycle and cleanup evidence retained with SHA-256 hashes",
        "usage and estimated cost reconciliation": (
            "One ended Echo session matched to one billed usage row; cost reconciliation stays open"
        ),
    },
}

RECYCLE_STEPS = [
    "artifact_verification",
    "app_stop",
    "device_baseline",
    "container_replacement",
    "application_startup",
    "gateway_path_probe",
]


def _finite_number(value):
    return type(value) in (int, float) and math.isfinite(value)


def validate_start(row, kind, generation):
    """Require completed phases through the gateway probe for the selected generation."""
    ready, admittable = row["ready_seconds"], row["admittable_seconds"]
    steps = [step["seconds"] for step in row["steps"]]
    if (
        row["kind"] != kind
        or row["generation"] != generation
        or row["outcome"] != "admittable"
        or not all(_finite_number(value) and value >= 0 for value in [ready, admittable, *steps])
        or not 0 < ready <= admittable
        or not math.isclose(sum(steps), admittable, abs_tol=0.001)
        or not steps
        or row["steps"][-1]["name"] != "gateway_path_probe"
    ):
        raise ValueError(f"Invalid prepared CPU {kind} phases")


def lifecycle_receipt(run, hashes):
    """Validate the exact Echo sample and timed starts that the prepared test recorded."""
    matches = list(run.glob("prepared-capacity-*/lifecycle.json"))
    if len(matches) != 1:
        raise ValueError("Expected one prepared CPU lifecycle sample")
    path = matches[0]
    files = {}
    for name in ("lifecycle.json", "before.json", "after.json", "join-input.json", "joined.json"):
        observed = path.with_name(name)
        raw = observed.read_bytes()
        hashes[observed.relative_to(run).as_posix()] = hashlib.sha256(raw).hexdigest()
        files[name] = json.loads(raw)
    sample = files["lifecycle.json"]
    try:
        joined = files["joined.json"]
        (session,) = joined["sessions"]
        generation = sample["generation"]
        if (
            any(
                not sample[key] or sample[key] != session[key]
                for key in (
                    "session_id",
                    "replica_id",
                    "allocation_id",
                    "agent_epoch",
                    "generation",
                )
            )
            or session["classification"] != "ready_before_request"
            or joined["warm_hit_rate"] is not None
        ):
            raise ValueError("Prepared CPU lifecycle does not match the readiness join")
        timings = [
            sample[field]
            for field in (
                "request_to_admission_ms",
                "request_to_first_useful_ms",
                "request_to_close_ms",
            )
        ]
        billed = sample["billed_session_minutes"]
        if (
            not all(_finite_number(value) for value in [*timings, billed])
            or not 0 < timings[0] < timings[1] < timings[2]
            or sample["usage_rows"] != 1
            or billed <= 0
        ):
            raise ValueError(
                "Prepared CPU lifecycle lacks settled usage or ordered useful-output timing"
            )
        cold, recycle = sample["starts"]
        validate_start(cold, "cold_start", generation)
        validate_start(recycle, "recycle", generation + 1)
        release = recycle["release_evidence"]["release_baseline_wait"]
        if (
            [step["name"] for step in recycle["steps"]] != RECYCLE_STEPS
            or release["accepted"] is not True
            or type(release["passes"]) is not int
            or release["passes"] < 1
        ):
            raise ValueError(
                "Prepared CPU recycle lacks its timed phases or accepted release evidence"
            )
    except (TypeError, KeyError, AttributeError) as error:
        raise ValueError("Malformed prepared CPU lifecycle evidence") from error
    return {
        "evidence": path.relative_to(run).as_posix(),
        "allocation_id": sample["allocation_id"],
        "request_to_first_useful_ms": timings[1],
        "recycle_admittable_s": recycle["admittable_seconds"],
        "settled_usage_rows": sample["usage_rows"],
        "warm_hit_rate": joined["warm_hit_rate"],
    }
