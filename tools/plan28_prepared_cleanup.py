"""Verify only the prepared-capacity rehearsal's recorded workers and local Docker labels."""

import argparse
import hashlib
import json
import math
import os
import re
import shutil
import subprocess
from pathlib import Path


def check_headroom(directory, *, private_minio=False):
    """Budget test scratch space before startup; the actual MinIO write probe is authoritative."""
    if not directory.is_dir():
        raise ValueError("scratch root must already be an existing directory")
    usage = shutil.disk_usage(directory)
    # Private mode reserves 1 GiB for the backend image plus 2 GiB for other
    # scratch. MinIO still applies its own storage guard inside that filesystem.
    required = 3 * 2**30 if private_minio else max(2 * 2**30, math.ceil(usage.total / 100) + 2**30)
    if usage.free < required:
        raise ValueError(
            f"Prepared CPU scratch has {usage.free / 2**30:.2f} GiB free; "
            f"this runner requires {required / 2**30:.2f} GiB. "
            "Free space or set SEMA_VERIFY_SCRATCH_ROOT to a roomier local volume."
        )
    return {"free_bytes": usage.free, "required_free_bytes": required, "headroom_ok": True}


def private_storage(directory, *, close=False):
    """Create only this job's backend, or detach and attest its retained bytes."""
    image, mount = directory / "minio-backend.dmg", directory / "minio-volume"
    if close:
        if os.path.ismount(mount):
            subprocess.run(
                ["hdiutil", "detach", str(mount)], check=True, capture_output=True, timeout=90
            )
        if os.path.ismount(mount):
            raise ValueError("Private MinIO backend is still mounted")
        digest = None
        if image.exists():
            with image.open("rb") as handle:
                digest = hashlib.file_digest(handle, "sha256").hexdigest()
        return {"detached": True, "image": str(image), "sha256": digest}
    if image.exists() or mount.exists():
        raise ValueError("Private MinIO backend must be new")
    mount.mkdir(mode=0o700)
    subprocess.run(
        [
            "hdiutil",
            "create",
            "-size",
            "1g",
            "-fs",
            "APFS",
            "-type",
            "UDIF",
            "-volname",
            "sema-local-minio",
            "-o",
            str(image),
        ],
        check=True,
        capture_output=True,
        timeout=90,
    )
    subprocess.run(
        ["hdiutil", "attach", "-nobrowse", "-mountpoint", str(mount), str(image)],
        check=True,
        capture_output=True,
        timeout=90,
    )
    if not os.path.ismount(mount):
        raise ValueError("Private MinIO backend mount is unverified")
    backend = mount / "data"
    backend.mkdir(mode=0o700)
    return {"backend": str(backend), "image": str(image), "mounted": True}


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


def database_resources(directory):
    """Keep every owned database directory and nonzero postmaster PID accountable."""
    path = directory / "database-resources.jsonl"
    directories, pids = set(), set()
    if not path.exists():
        return [], []
    for line in path.read_text().splitlines():
        row = json.loads(line)
        data = Path(row["data_dir"]).resolve()
        pid = row["pid"]
        if (
            not data.is_relative_to(directory.resolve())
            or data.name not in ("primary", "standby")
            or not data.parent.name.startswith("database-failover-")
            or type(pid) is not int
            or pid < 0
        ):
            raise ValueError("invalid private database cleanup record")
        if (data / "postmaster.pid").exists():
            raise ValueError("private database cleanup is unresolved: " + str(data))
        directories.add(str(data))
        if pid:
            pids.add(pid)
    return sorted(directories), sorted(pids)


def check_cleanup(directory):
    """Fail on a live PID, any remaining labelled object or an unavailable Docker API."""
    allocations, pids = resources(directory)
    database_dirs, database_pids = database_resources(directory)
    observed = {}
    for kind in ("gateway", "controller", "load"):
        records = directory / f"{kind}-resources.jsonl"
        observed[kind] = []
        if records.exists():
            values = [json.loads(line)["pid"] for line in records.read_text().splitlines()]
            if any(type(pid) is not int or pid < 1 for pid in values):
                raise ValueError(f"invalid local {kind} cleanup record")
            observed[kind] = sorted(set(values))
    for pid in [
        *pids,
        *database_pids,
        *observed["gateway"],
        *observed["controller"],
        *observed["load"],
    ]:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            continue
        raise ValueError(f"recorded rehearsal PID {pid} is still live or ambiguous")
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
        "gateway_pids_checked": len(observed["gateway"]),
        "controller_pids_checked": len(observed["controller"]),
        "load_pids_checked": len(observed["load"]),
        "database_dirs_checked": len(database_dirs),
        "database_pids_checked": len(database_pids),
        "clean": True,
    }


def clean_registry(job, host):
    """Remove only the disposable job's registry and its unique repository references."""
    if not re.fullmatch(r"plan28-public-import-terminal-[0-9]{8}T[0-9]{6}Z-[0-9]+", job):
        raise ValueError("Invalid rehearsal registry owner")
    if host and not re.fullmatch(r"127\.0\.0\.1:[1-9][0-9]{0,4}", host):
        raise ValueError("Invalid rehearsal registry address")

    def docker(*args):
        result = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=30)
        if result.returncode:
            raise ValueError(f"Could not verify registry cleanup with docker {args[0]}")
        return result.stdout.splitlines()

    selector = "label=semaphore.plan28-job=" + job
    containers = docker("ps", "-aq", "--filter", selector)
    for owned in containers:
        docker("container", "stop", owned)
    if docker("ps", "-aq", "--filter", selector):
        raise ValueError("Rehearsal registry remains after stopping it")
    if host:

        def own_images():
            rows = docker(
                "image", "ls", "--digests", "--format", "{{.Repository}} {{.Tag}} {{.Digest}}"
            )
            return {tuple(row.split()) for row in rows if row.startswith(f"{host}/sema/")}

        for repo, tag, _ in own_images():
            if tag != "<none>":
                ref = f"{repo}:{tag}"
                docker("image", "rm", ref)
        for repo, _, digest in own_images():
            if not re.fullmatch(r"sha256:[a-f0-9]{64}", digest):
                raise ValueError("Unexpected rehearsal registry image reference")
            docker("image", "rm", f"{repo}@{digest}")
        if own_images():
            raise ValueError("Rehearsal registry image references remain")
    return {"clean": True, "registry": host}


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
    """Check collected evidence and settle the rehearsal's disposable registry."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "command",
        choices=("cleanup", "joins", "space", "registry", "storage-create", "storage-close"),
    )
    parser.add_argument("target")
    parser.add_argument("registry_host", nargs="?", default="")
    parser.add_argument("--private-minio", action="store_true")
    args = parser.parse_args()
    functions = {"cleanup": check_cleanup, "joins": verify_joins, "space": check_headroom}
    try:
        if args.command.startswith("storage-"):
            value = private_storage(Path(args.target), close=args.command == "storage-close")
        elif args.command == "space":
            value = check_headroom(Path(args.target), private_minio=args.private_minio)
        else:
            value = (
                clean_registry(args.target, args.registry_host)
                if args.command == "registry"
                else functions[args.command](Path(args.target))
            )
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        parser.exit(2, str(error) + "\n")
    print(json.dumps(value))


if __name__ == "__main__":
    main()
