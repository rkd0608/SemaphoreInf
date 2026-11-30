"""Verify only the prepared-capacity rehearsal's recorded workers and local Docker labels."""

import argparse
import json
import math
import os
import shutil
import subprocess
from pathlib import Path


def check_headroom(directory):
    """Budget test scratch space before startup; the actual MinIO write probe is authoritative."""
    if not directory.is_dir():
        raise ValueError("scratch root must already be an existing directory")
    usage = shutil.disk_usage(directory)
    required = max(2 * 2**30, math.ceil(usage.total / 100) + 2**30)
    if usage.free < required:
        raise ValueError(
            f"Prepared CPU scratch has {usage.free / 2**30:.2f} GiB free; "
            f"this runner requires {required / 2**30:.2f} GiB. "
            "Free space or set SEMA_VERIFY_SCRATCH_ROOT to a roomier local volume."
        )
    return {"free_bytes": usage.free, "required_free_bytes": required, "headroom_ok": True}


def resources(directory):
    """Read allocation/PID records written before and after this rehearsal starts workers."""
    path = directory / "worker-resources.jsonl"
    if not path.exists():
        return [], []
    rows = [json.loads(line) for line in path.read_text().splitlines()]
    allocations, pids = set(), set()
    for row in rows:
        if not isinstance(row.get("allocation_id"), str) or not row["allocation_id"]:
            raise ValueError("invalid local allocation cleanup record")
        pid = row.get("pid")
        if type(pid) is not int or pid < 0:
            raise ValueError("invalid local process cleanup record")
        allocations.add(row["allocation_id"])
        if pid:
            pids.add(pid)
    return sorted(allocations), sorted(pids)


def check_cleanup(directory):
    """Fail on a live PID, any remaining labelled object or an unavailable Docker API."""
    allocations, pids = resources(directory)
    for pid in pids:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            continue
        raise ValueError(f"recorded prepared-worker PID {pid} is still live or ambiguous")
    for allocation in allocations:
        selector = "label=semaphore.agent=" + allocation
        for args in (["ps", "-aq"], ["volume", "ls", "-q"], ["network", "ls", "-q"]):
            result = subprocess.run(
                ["docker", *args, "--filter", selector],
                capture_output=True,
                text=True,
                timeout=15,
                check=False,
            )
            if result.returncode or result.stdout.strip():
                raise ValueError("prepared-worker Docker cleanup is unresolved: " + allocation)
    return {
        "allocations_checked": len(allocations),
        "worker_pids_checked": len(pids),
        "clean": True,
    }


def verify_joins(directory):
    """Require captured readiness for a settled old generation after a real next generation."""
    allocations, _ = resources(directory)
    joined = sorted(directory.glob("prepared-capacity-*/joined.json"))
    if not joined or not allocations:
        raise ValueError("prepared-capacity collector did not execute")
    for path in joined:
        report = json.loads(path.read_text())
        before = json.loads((path.parent / "before.json").read_text())["evidence"]
        after = json.loads((path.parent / "after.json").read_text())["evidence"]
        if (
            report["admitted_samples"] != 1
            or report["ready_before_request"] != 1
            or report["unknown"] != 0
            or report["ready_before_request_rate"] != 1
            or report["warm_hit_rate"] is not None
            or len(report["sessions"]) != 1
        ):
            raise ValueError("prepared-capacity join did not qualify its single lineage sample")
        if any(
            before[k] != after[k]
            for k in ("organization", "app", "app_id", "revision_id", "spec_sha256")
        ):
            raise ValueError("captured app identity changed through recycle")
        row = report["sessions"][0]
        if row["allocation_id"] not in allocations:
            raise ValueError("joined allocation was not registered by this rehearsal")
        replica = [r for r in after["replicas"] if r["replica_id"] == row["replica_id"]]
        if len(replica) != 1 or replica[0]["generation"] != row["generation"] + 1:
            raise ValueError(
                "post-recycle replica did not advance past the session's pinned generation"
            )
    return {
        "joined_recycle_samples": len(joined),
        "warm_hit_rate": None,
        "collector_executed": True,
    }


def main():
    """Check owned resources or collected evidence without deleting anything."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("cleanup", "joins", "space"))
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    functions = {"cleanup": check_cleanup, "joins": verify_joins, "space": check_headroom}
    try:
        value = functions[args.command](args.directory)
    except ValueError as error:
        parser.exit(2, str(error) + "\n")
    print(json.dumps(value))


if __name__ == "__main__":
    main()
