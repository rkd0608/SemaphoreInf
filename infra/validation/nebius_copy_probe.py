"""Probe the Nebius placement store and registry the way the R6 controller copies to them.

R6 run s5-20261122-1526-cecc refused every artifact copy to nebius-cpu and lost the cause. This
driver runs two gated Go probes against the real us-north1 bucket and registry, without any
VM or AWS resource:

- pkg/appartifact TestNebiusPlacementCopyProbe: each S3 write the copy relies on (default and
  when-required checksums, SHA-256 content checksums, If-None-Match), then a real CopyBundle
  from a loopback MinIO platform store; everything is deleted and verified gone.
- pkg/imagemirror TestNebiusRegistryMirrorProbe: a random image mirrored into the placement
  registry with the controller service account's IAM tokens, then deleted and verified gone.

It registers the probe in the curated state before creating anything, creates one access key
for the controller service account that expires in an hour, passes it to the Go process in its
environment only, deletes it in all cases and verifies the deletion. Nothing secret is printed
or written. `--dry-run` runs the same probes with MinIO standing in for the Nebius bucket and
skips the registry and every Nebius call.

    python3 infra/validation/nebius_copy_probe.py --owner <writer> --run-local <run_local.sh>
        --nebius dist/r6-session.XEf6El/nebius.json --out <dir> [--dry-run]
"""

import argparse
import json
import os
import subprocess
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))

import staging_nebius as sn  # noqa: E402

STATE = ROOT / "docs/context/CONTINUATION_STATE.json"
SERVICE_ACCOUNT_FILE = Path.home() / ".config/semaphore/nebius/controller-sa.json"
PROBE_PREFIX = "SEMA_PROBE_S3"
KEY_LIFETIME = timedelta(hours=1)
GO_TESTS = "TestNebiusPlacementCopyProbe|TestNebiusRegistryMirrorProbe"


def probe_repository(nebius):
    """A probe repository in the placement registry, beside the runs' `apps` repository."""
    return sn.registry_repository(nebius).rsplit("/", 1)[0] + "/copy-probe"


def register(probe_id, owner, deadline, kind="nebius"):
    """Record the probe in active_resources before anything is created."""
    state = json.loads(STATE.read_text())
    state["active_resources"].append(
        {
            "id": probe_id,
            "kind": kind,
            "owner": owner,
            "deadline": deadline.isoformat(),
            "cleanup": "nebius_copy_probe.py deletes the probe access key (it also expires at the "
            "deadline), every object version under its release-artifacts/<random org>/ prefix and "
            "the mirrored copy-probe image, and verifies each is gone",
        }
    )
    state["safe_to_handoff"] = False
    STATE.write_text(json.dumps(state, indent=2, ensure_ascii=False) + "\n")


def settle(probe_id):
    """Remove the probe's entry once its cleanup is verified."""
    state = json.loads(STATE.read_text())
    state["active_resources"] = [r for r in state["active_resources"] if r.get("id") != probe_id]
    state["safe_to_handoff"] = not state["active_resources"]
    STATE.write_text(json.dumps(state, indent=2, ensure_ascii=False) + "\n")


def go_env(*, nebius, out, key, dry_run):
    """The Go probes' environment: inherited, plus the probe's inputs (the key only here)."""
    store = sn.artifact_store(nebius)
    env = dict(os.environ)
    env.update(
        {
            "SEMA_NEBIUS_PROBE": PROBE_PREFIX,
            f"{PROBE_PREFIX}_REGION": "us-east-1" if dry_run else store["region"],
            f"{PROBE_PREFIX}_BUCKET": "minio" if dry_run else nebius["bucket"],
            f"{PROBE_PREFIX}_REPORT": str(out / "objects.json"),
        }
    )
    if dry_run:
        env.update(
            {
                f"{PROBE_PREFIX}_ENDPOINT": "minio",
                f"{PROBE_PREFIX}_ACCESS_KEY": "minio",
                f"{PROBE_PREFIX}_SECRET_KEY": "minio",
            }
        )
        return env
    env.update(
        {
            f"{PROBE_PREFIX}_ENDPOINT": f"https://storage.{store['region']}.nebius.cloud",
            f"{PROBE_PREFIX}_ACCESS_KEY": key["access_key_id"],
            f"{PROBE_PREFIX}_SECRET_KEY": key["secret_key"],
            "SEMA_NEBIUS_PROBE_REPOSITORY": probe_repository(nebius),
            "SEMA_NEBIUS_SERVICE_ACCOUNT_FILE": str(SERVICE_ACCOUNT_FILE),
            "SEMA_NEBIUS_PROBE_MIRROR_REPORT": str(out / "mirror.json"),
        }
    )
    return env


def run_go(run_local, env, out):
    """Run both probes under run_local.sh (loopback PostgreSQL and MinIO); keep the log."""
    result = subprocess.run(
        [
            str(run_local),
            "-count=1",
            "-v",
            "-run",
            GO_TESTS,
            "./pkg/appartifact",
            "./pkg/imagemirror",
        ],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
        timeout=1800,
    )
    log = result.stdout + result.stderr
    (out / "go.log").write_text(log)
    return log


def read_report(path):
    """A probe's JSON report, or None when the probe did not write one."""
    try:
        return json.loads(path.read_text())
    except (OSError, ValueError):
        return None


def main():
    """Run the probe (or its dry run) and print a secret-free summary."""
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--owner", required=True, help="the claimed writer session ID")
    parser.add_argument("--run-local", required=True, type=Path, help="run_local.sh wrapper")
    parser.add_argument("--nebius", required=True, type=Path, help="the run's nebius.json")
    parser.add_argument("--out", required=True, type=Path, help="report directory")
    parser.add_argument("--dry-run", action="store_true", help="MinIO only; no Nebius call")
    args = parser.parse_args()

    nebius = json.loads(args.nebius.read_text())
    args.out.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now(UTC)
    probe_id = f"nebius-copy-probe-{stamp:%Y%m%d-%H%M%S}"
    summary = {"probe": probe_id, "dry_run": args.dry_run, "started_at": stamp.isoformat()}

    if args.dry_run:
        register(probe_id, args.owner, stamp + KEY_LIFETIME, kind="local")
        env = go_env(nebius=nebius, out=args.out, key=None, dry_run=True)
        log = run_go(args.run_local, env, args.out)
        summary["objects"] = read_report(args.out / "objects.json")
        summary["local_cleanup_confirmed"] = "CLEANUP_CONFIRMED" in log
        if summary["local_cleanup_confirmed"]:
            settle(probe_id)
        print(json.dumps(summary, indent=2))
        return 0 if summary["objects"] and summary["objects"]["cleaned"] else 1

    if not SERVICE_ACCOUNT_FILE.is_file():
        raise SystemExit(f"missing {SERVICE_ACCOUNT_FILE}")
    register(probe_id, args.owner, stamp + KEY_LIFETIME)
    key, errors = None, []
    try:
        key = sn.create_run_access_key(
            sn.nebius_cli, nebius=nebius, run_id=probe_id, expires_at=stamp + KEY_LIFETIME
        )
        summary["access_key"] = key["id"]
        env = go_env(nebius=nebius, out=args.out, key=key, dry_run=False)
        log = run_go(args.run_local, env, args.out)
        env = None
        summary["local_cleanup_confirmed"] = "CLEANUP_CONFIRMED" in log
    except Exception as exc:  # report and still clean up
        errors.append(f"{type(exc).__name__}: {str(exc)[-400:]}")
    finally:
        if key:
            try:
                sn.delete_run_access_key(sn.nebius_cli, key["id"])
            except Exception as exc:
                errors.append(f"delete access key: {type(exc).__name__}: {str(exc)[-300:]}")
            key_gone = not sn.access_key_exists(sn.nebius_cli, key["id"])
        else:
            key_gone = True
        key = None  # drop the secret from memory as soon as it is no longer needed

    summary["objects"] = read_report(args.out / "objects.json")
    summary["mirror"] = read_report(args.out / "mirror.json")
    summary["access_key_deleted"] = key_gone
    summary["errors"] = errors
    cleaned = (
        key_gone
        and (summary["objects"] or {}).get("cleaned", False)
        and (summary["mirror"] or {}).get("cleaned", False)
    )
    summary["cleanup_verified"] = bool(cleaned)
    (args.out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    if cleaned:
        settle(probe_id)
    else:
        print(f"PROBE LEFT REGISTERED: {probe_id}", file=sys.stderr)
    print(json.dumps(summary, indent=2))
    return 0 if cleaned and not errors else 1


if __name__ == "__main__":
    sys.exit(main())
