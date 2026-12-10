"""Bounded CPU companion: a fresh allocation reuses the same verified placement copy."""

import copy
import json
import re
from datetime import UTC, datetime

import target as caps


def validate_controls(plan):
    """Require an explicit CPU copy placement and room for both lifecycle phases."""
    controls = plan.get("plan28_copy_reuse")
    if not isinstance(controls, dict) or set(controls) != {"placement", "lifecycle_timeout_s"}:
        raise ValueError("delivery-copy-reuse requires frozen placement and lifecycle_timeout_s")
    timeout = controls["lifecycle_timeout_s"]
    if type(timeout) is not int or not 300 <= timeout <= 900:
        raise ValueError("copy reuse lifecycle_timeout_s must be 300 to 900 seconds")
    inputs = plan.get("inputs") or {}
    nebius = inputs.get("nebius") or {}
    if not nebius or nebius.get("gpu") or inputs.get("capacity", {}).get("nebius_gpu"):
        raise ValueError(
            "copy reuse needs a CPU copy placement; GPU-only M0 cannot serve this fixture"
        )
    if controls["placement"] != "nebius-cpu":
        raise ValueError("copy reuse placement differs from the frozen CPU profile")
    if plan.get("max_wall_clock_s", 0) < 2 * timeout + 300:
        raise ValueError("copy reuse requires two lifecycle allowances plus 300 seconds")
    return controls


def copy_identity(info, *, placement, revision, artifact):
    """Require a byte/image-identified, immutable copy, never a readiness flag alone."""
    copied = info.get("copy") or {}
    if (
        info.get("placement") != placement
        or copied.get("placement") != placement
        or copied.get("revision_id") != revision
        or copied.get("artifact_sha256") != artifact
        or not copied.get("object_ref")
        or not copied.get("copied_at")
        or not isinstance(copied.get("image_digest"), str)
        or not re.fullmatch(r"sha256:[0-9a-f]{64}", copied["image_digest"])
    ):
        raise ValueError("worker lacks the exact verified placement copy")
    return copy.deepcopy(copied)


def run_copy_reuse(run):
    """Release one worker before resuming the same app/revision on another allocation."""
    from workloads import first_prepared_reply, prepared_content_check

    caps.require(run.stack, caps.PLACEMENTS, caps.PLACEMENT_COPIES)
    controls = validate_controls(run.stack.runner.plan)
    placement, timeout = controls["placement"], controls["lifecycle_timeout_s"]
    if run.stack.copy_placement != placement or run.stack.seconds_left() < 2 * timeout + 120:
        raise ValueError("copy reuse target or remaining lifecycle budget differs from the freeze")
    fixture = json.loads((run.stack.assets / "websocket-spec.json").read_bytes())
    manifest = fixture.get("artifacts")
    if not manifest or not manifest.get("files") or fixture.get("gpu", {}).get("count", 0) != 0:
        raise ValueError(
            "copy reuse requires a pinned CPU fixture with a nonempty artifact manifest"
        )
    steps = run.outcome["steps"]
    evidence = steps["copy_reuse"] = {"placement": placement, "cycles": []}
    started = datetime.now(UTC)
    run.deploy(
        warm=1,
        max_replicas=1,
        wait_timeout_s=timeout,
        placement=[run.stack.placements[placement]["provider"]],
        command_prefix=prepared_content_check(manifest),
    )
    revision = steps["deploy"]["revision"]
    artifact = steps["deploy"]["artifact_id"]
    initial_status = run.status()
    app_id = initial_status["app_id"]
    image = initial_status.get("resolved_image") or {}
    digest = image.get("reference", "").split("@")[-1]
    run.begin()
    for index in range(2):
        rows = [
            r
            for r in run.stack.allocations()
            if r.get("app") == run.app and r.get("state") not in ("terminated", "failed", "absent")
        ]
        if len(rows) != 1 or rows[0].get("placement") != placement:
            raise ValueError("copy reuse requires exactly one worker on the selected placement")
        allocation = rows[0]["allocation_id"]
        identity = copy_identity(
            run.stack.placement_copy_of(allocation),
            placement=placement,
            revision=revision,
            artifact=artifact,
        )
        if (
            identity["image_digest"] != digest
            or rows[0].get("running_image")
            not in (
                digest,
                image.get("config_digest"),
            )
            or not rows[0].get("running_image")
        ):
            raise ValueError("worker running image differs from the verified revision")
        cycle = {
            "allocation_id": allocation,
            "copy": identity,
            "running_image": rows[0]["running_image"],
        }
        evidence["cycles"].append(cycle)
        if index and (
            allocation == evidence["cycles"][0]["allocation_id"]
            or identity != evidence["cycles"][0]["copy"]
        ):
            raise ValueError("fresh worker did not reuse the same retained placement copy")
        cycle["reply"] = first_prepared_reply(run, f"copy-{index}", started)
        run.checkpoint()
        if index == 0:
            # Uses the existing positive suspension/empty-allocation cleanup verifier.
            run.release()
            evidence["between_workers_release"] = copy.deepcopy(run.outcome["release"])
            if (
                evidence["between_workers_release"].get("last_status", {}).get("verified")
                is not True
            ):
                raise ValueError("old worker release is unverified")
            started = datetime.now(UTC)
            run.stack.api("app", "resume", "--org", run.org, "--name", run.app)
            run.wait_slots(1, timeout=timeout)
            status = run.status()
            if status.get("app_id") != app_id or status.get("active_revision_id") != revision:
                raise ValueError("copy reuse resume changed the app incarnation or revision")
    run.end()
    sessions = run.outcome["usage"]["sessions"]
    ids = {c["reply"]["session_id"] for c in evidence["cycles"]}
    if (
        len(ids) != 2
        or len(sessions) != 2
        or {s["session_id"] for s in sessions} != ids
        or any(s.get("app_id") != app_id or s.get("revision_id") != revision for s in sessions)
    ):
        raise ValueError("copy reuse replies do not join to exact revision usage")
    evidence.update(app_id=app_id, revision=revision, artifact_id=artifact, verified=True)


run_copy_reuse.needs = frozenset({caps.PLACEMENTS, caps.PLACEMENT_COPIES})
