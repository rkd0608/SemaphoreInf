"""Append scoped evidence to an existing pilot result without replacing its observations."""

import fcntl
import hashlib
import json
import os
import re

from report import write_observation


def read_pilot(path, run_id, plan_sha256):
    """Check the original result identity and the integrity of any existing extension."""
    raw = path.read_bytes()
    document = json.loads(raw)
    if document.get("run_id") != run_id or document.get("plan_sha256") != plan_sha256:
        raise ValueError("the pilot result belongs to a different run or plan")
    extension = document.pop("pilot_evidence", None)
    original_digest = hashlib.sha256(json.dumps(document, sort_keys=True).encode()).hexdigest()
    if extension is None:
        extension = {
            "original_file_sha256": hashlib.sha256(raw).hexdigest(),
            "original_observations_sha256": original_digest,
            "entries": {},
        }
    if extension["original_observations_sha256"] != original_digest:
        raise ValueError("the original pilot observations changed")
    document["pilot_evidence"] = extension
    return document


def append_evidence(path, run_id, plan_sha256, attempt_id, entry):
    """Keep the baseline and prior attempt IDs, even if two imports arrive together."""
    if not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,47}", attempt_id):
        raise ValueError("invalid pilot attempt ID")
    directory = path.parent / "pilot-attempts"
    directory.mkdir(mode=0o700, exist_ok=True)
    with (directory / ".result.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        document = read_pilot(path, run_id, plan_sha256)
        entries = document["pilot_evidence"]["entries"]
        if attempt_id in entries:
            raise ValueError(f"pilot attempt already recorded: {attempt_id}")
        entries[attempt_id] = entry
        write_observation(path, document)


def append_campaign(path, attempt_id, report, receipts):
    """Index validated campaign windows under the original pilot's observations."""
    parent = path.resolve().parent
    runs = []
    for plan_path, result_path, work, plan_raw, result_raw in receipts:
        if path.resolve() == result_path.resolve():
            raise ValueError("Pilot index cannot also be the imported receipt")
        plan, result = json.loads(plan_raw), json.loads(result_raw)
        inputs = plan["inputs"]
        nebius = inputs.get("nebius") or {}
        runs.append(
            {
                "run_id": result["run_id"],
                "plan_sha256": result["plan_sha256"],
                "status": result.get("status"),
                "workloads_requested": result["workloads_requested"],
                "window": plan.get("plan28_dispatch", {}).get("window"),
                "work": os.path.relpath(work.resolve(), parent),
                "plan": {
                    "path": os.path.relpath(plan_path.resolve(), parent),
                    "sha256": hashlib.sha256(plan_raw).hexdigest(),
                },
                "result": {
                    "path": os.path.relpath(result_path.resolve(), parent),
                    "sha256": hashlib.sha256(result_raw).hexdigest(),
                },
                "placement": {
                    "control_region": inputs.get("region"),
                    "worker_region": nebius.get("region"),
                    "gpu": nebius.get("gpu"),
                    "worker_preset": nebius.get("preset"),
                    "private_worker": nebius.get("private"),
                    "capacity": inputs.get("capacity"),
                    "database": inputs.get("terraform", {}).get("postgres_instance_class"),
                },
            }
        )
    pilot = json.loads(path.read_bytes())
    append_evidence(
        path,
        pilot["run_id"],
        pilot["plan_sha256"],
        attempt_id,
        {"scope": "native pilot measurements", "runs": runs, "campaign": report},
    )
