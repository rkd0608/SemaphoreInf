"""Plan-bound, single-use staging approval claims and reservations."""

import fcntl
import json
import math
import os
from datetime import UTC, datetime
from uuid import uuid4

from ec2_run import ROOT, plan_digest

LEDGER = ROOT / "docs/verification/gpu-budget.json"


def budget(envelope_usd):
    """Snapshot the cumulative reservation basis before freezing an approved R7 step."""
    state = json.loads(LEDGER.read_text())
    return {
        "envelope_usd": envelope_usd,
        "prior_reserved_usd": round(sum(e["reserved_usd"] for e in state["entries"]), 6),
    }


def claim(plan, work, *, ledger=LEDGER):
    """Atomically consume exactly this plan's explicit approval and finite allowance."""
    fingerprint = plan_digest(plan)
    r8 = plan.get("r8_observation")
    campaign = "R8" if r8 else "R7"
    if (
        plan.get("plan_sha256") != fingerprint
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
    ):
        raise ValueError(f"{campaign} requires a frozen single-attempt plan")
    with ledger.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        authorization = state.get(f"{campaign.lower()}_authorizations", {}).get(fingerprint) or {}
        prior = round(sum(e["reserved_usd"] for e in state["entries"]), 6)
        envelope = plan["budget"]["envelope_usd"]
        # The envelope/allowance are recorded for accounting but never gate a run:
        # per-run explicit operator approval is the only cost gate (user 2026-11-25).
        if (
            not math.isfinite(envelope)
            or prior != plan["budget"]["prior_reserved_usd"]
            or not authorization.get("user_instruction")
            or authorization.get("claimed_by")
            or authorization.get("maximum_attempts") != 1
            or authorization.get("envelope_usd") != envelope
        ):
            raise ValueError(f"fresh matching {campaign} approval required")
        identity = uuid4().hex
        authorization["claimed_by"] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": envelope,
                "gpu": r8["lane"] == "gpu" if r8 else plan.get("gpu_count", 1) > 0,
                "plan_sha256": fingerprint,
                "purpose": authorization["scope"],
                "no_retries": True,
                "work": str(work),
            }
        )
        file.seek(0)
        file.truncate()
        json.dump(state, file, indent=2)
        file.write("\n")
        file.flush()
        os.fsync(file.fileno())
    (work / "authorization-claim.json").write_text(
        json.dumps(
            {
                "claim": identity,
                "plan_sha256": fingerprint,
                "claimed_at": datetime.now(UTC).isoformat(),
            },
            indent=2,
        )
        + "\n"
    )
    return identity
