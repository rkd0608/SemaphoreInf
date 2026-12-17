"""Turn a series of `sema-app app status --output json` answers into time spent per phase.

Each answer is classified into exactly one phase. A phase's seconds are the time from each sample
in that phase to the next sample, summed, so the order phases come in, and phases a start skips
(no weights, a warm machine), do not matter.
"""

from __future__ import annotations

from dataclasses import dataclass

PHASES = (
    "submitted",
    "preparation",
    "machine_boot",
    "weight_download",
    "image_pull",
    "app_start",
    "gateway_probe",
    "ready",
)
# Worker start-up steps (pkg/appcontrol/startup.go) that are the app starting, not a download.
APP_START_STEPS = frozenset(
    {
        "spec_validation",
        "worker_configuration",
        "secret_delivery",
        "container_creation",
        "image_verification",
        "mount_verification",
        "application_startup",
        "application_warmup",
    }
)
PREPARING = frozenset({"pending", "preparing", "retrying", "expired"})


def unwrap(answer: dict) -> dict:
    """The CLI prints the API envelope ({"data": ...}); accept the bare object too."""
    data = answer.get("data", answer) if isinstance(answer, dict) else {}
    return data if isinstance(data, dict) else {}


def desired_revision(status: dict) -> dict:
    runtime = status.get("runtime") or {}
    want = status.get("desired_revision_id") or status.get("active_revision_id")
    for revision in runtime.get("revisions") or []:
        if revision.get("revision_id") == want:
            return revision
    return {}


def classify(answer: dict) -> str:
    """The one phase this status answer shows, judged on the desired revision."""
    status = unwrap(answer)
    revision = desired_revision(status)
    if not revision:
        return "submitted"
    if revision.get("readiness") == "ready":
        return "ready"
    want = revision.get("revision_id")
    replicas = [
        r
        for r in (status.get("runtime") or {}).get("replicas") or []
        if r.get("revision_id") == want
    ]
    allocations = [
        a
        for a in (status.get("runtime") or {}).get("allocations") or []
        if a.get("revision_id") == want
        and a.get("phase") not in ("draining", "cleanup_pending", "release_requested")
    ]
    if revision.get("readiness") == "gateway_probe_pending" or any(
        r.get("phase") == "gateway_probe_pending" for r in replicas
    ):
        return "gateway_probe"
    steps = {
        r.get("startup_phase", "") for r in replicas if r.get("phase") in ("starting", "recycling")
    }
    downloading = any(_downloading(a) for a in allocations) or "artifact_verification" in steps
    if "image_pull" in steps:
        return "image_pull"
    if downloading:
        return "weight_download"
    if steps & APP_START_STEPS or any(r.get("phase") == "starting" for r in replicas):
        return "app_start"
    if any(a.get("phase") == "booting" for a in allocations):
        return "machine_boot"
    if revision.get("preparation") in PREPARING:
        return "preparation"
    if allocations:
        # A running machine with no replica yet: the agent has joined and is about to start.
        return "machine_boot"
    return "submitted"


def _downloading(allocation: dict) -> bool:
    weights = allocation.get("weights") or {}
    total = weights.get("total_bytes") or 0
    return total > 0 and (weights.get("downloaded_bytes") or 0) < total


@dataclass(frozen=True)
class Sample:
    """One classified status answer, `at` seconds after the deploy started."""

    at: float
    phase: str
    weights_bytes: int = 0


def sample(at: float, answer: dict) -> Sample:
    status = unwrap(answer)
    total = 0
    for allocation in (status.get("runtime") or {}).get("allocations") or []:
        total = max(total, ((allocation.get("weights") or {}).get("total_bytes") or 0))
    return Sample(at, classify(answer), total)


def phase_seconds(samples: list[Sample], end: float | None = None) -> dict[str, float]:
    """Seconds spent in each phase before the first `ready` sample (or `end`)."""
    spent: dict[str, float] = {}
    ordered = sorted(samples, key=lambda s: s.at)
    for index, current in enumerate(ordered):
        if current.phase == "ready":
            break
        following = ordered[index + 1].at if index + 1 < len(ordered) else end
        if following is None or following <= current.at:
            continue
        spent[current.phase] = round(spent.get(current.phase, 0.0) + following - current.at, 3)
    return spent


def first_ready(samples: list[Sample]) -> float | None:
    return next((s.at for s in sorted(samples, key=lambda s: s.at) if s.phase == "ready"), None)


def last_phase(samples: list[Sample]) -> str:
    return max(samples, key=lambda s: s.at).phase if samples else "submitted"
