"""Regenerate a run packet's basis, pins and digest from one source of truth.

Program C's core (platform-robustness-audit-20261124.md): a run packet fails when its
hand-maintained points drift apart — ledger basis, file pins, plan digest, claim state.
This generator is the single command that makes them consistent again, and it is
idempotent: re-running with unchanged inputs produces the same digest, so no state can
silently drift between two preparations.

    python3 infra/validation/run_bundle.py --packet dist/r7-session-20261124-fix
"""

import argparse
import hashlib
import json
import sys
from datetime import UTC, datetime
from pathlib import Path

from ec2_run import ROOT, plan_digest

LEDGER = Path("docs/verification/gpu-budget.json")


def reprepare(packet: Path, ledger_path: Path = None, root: Path = ROOT) -> dict:
    """Re-base one packet on the live ledger, refresh every pin, recompute the digest.

    A consumed claim bumps the run id (and the digest), so the next attempt gets a fresh
    single-use claim. Unchanged inputs produce an identical digest. Plan file pins are
    resolved against the repository root.
    """
    ledger_path = ledger_path or root / LEDGER
    plan_path = packet / "image-plan.json"
    plan = json.loads(plan_path.read_text())
    ledger = json.loads(ledger_path.read_text())
    live = round(sum(e["reserved_usd"] for e in ledger["entries"]), 6)
    claimed = ledger.get("r7_authorizations", {}).get(plan["plan_sha256"], {}).get("claimed_by")
    if claimed:
        consumed = sum(
            1 for v in ledger.get("r7_authorizations", {}).values() if v.get("claimed_by")
        )
        plan["run_id"] = plan["run_id"].rstrip("0123456789") + str(consumed + 1)
        plan["authorization_basis"] = plan.get("authorization_basis", "") + (
            f" Re-prepared {datetime.now(UTC).isoformat()}: the previous attempt's claim was "
            "consumed and is recorded in the ledger; re-based on the live reservation sum."
        )
    plan["budget"]["prior_reserved_usd"] = live
    files = {}
    for rel in plan.get("files", {}):
        p = Path(rel)
        if not p.is_absolute():
            p = root / rel
        if not p.exists():
            raise SystemExit(f"missing pinned file: {rel}")
        files[rel] = hashlib.sha256(p.read_bytes()).hexdigest()
    plan["files"] = files
    plan["plan_sha256"] = plan_digest(plan)
    plan_path.write_text(json.dumps(plan, indent=2) + "\n")
    return {"live_basis": live, "claimed_before": bool(claimed), "plan_sha256": plan["plan_sha256"],
            "run_id": plan["run_id"]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--packet", type=Path, required=True)
    parser.add_argument("--ledger", type=Path)
    args = parser.parse_args()
    print(json.dumps(reprepare(args.packet, args.ledger), indent=1))


if __name__ == "__main__":
    main()
