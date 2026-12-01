"""Record Plan 28 delivery evidence at the boundary each fixture exercises."""

import hashlib
import json
import math

from plan28_lifecycle import validate_start
from plan28_load import go_terminal_actions

PREPARED_TEST = "TestPgHostedArtifactUploadOnMinIO"
PUBLIC_IMPORT_TEST = "TestPublicImportObjectStoreRetryReuseAndPlacement"
PLACEMENT_TEST = "TestMinIOPlacementCopyReusesBlobsAndDeletes"

DELIVERY_CHECKS = {
    "pinned public import and private/local upload": (
        "Pinned public source and equivalent upload receipts with simulated source and object "
        "transports, durable job API with an injected publisher, and compiled CLI upload on MinIO",
        {
            "delivery-artifact.jsonl": (
                PUBLIC_IMPORT_TEST,
                "TestPublicImportObjectStoreCorruptionDoesNotPublish",
            ),
            "delivery-api.jsonl": ("TestPgPublicArtifactImportRoutesAndRunner",),
            "storage-probe.jsonl": ("TestMinIOVersionedArtifactPreparation",),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "interruption and safe retry": (
        "Durable import lease and cancellation in PostgreSQL, retry after an interrupted "
        "simulated source, and compiled CLI resume from a committed MinIO chunk",
        {
            "delivery-directory.jsonl": ("TestPgArtifactImportDurableLeaseAndCancellation",),
            "delivery-artifact.jsonl": (PUBLIC_IMPORT_TEST,),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "cold, unchanged and changed redeploy": (
        "Initial placement copy, identical copy with no new MinIO object versions, and changed "
        "file reuse; the full deploy timing cohorts remain open",
        {
            "delivery-artifact.jsonl": (
                PUBLIC_IMPORT_TEST,
                "TestUploadBlobReuseAcrossManifestsAndPublicImports",
                PLACEMENT_TEST,
            ),
        },
    ),
    "prepared placement content": (
        "Versioned MinIO copy and byte-verified download, PostgreSQL placement gating with "
        "a simulated provider, and a compiled Docker worker serving verified prepared content",
        {
            "delivery-artifact.jsonl": (PLACEMENT_TEST,),
            "delivery-directory.jsonl": (
                "TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement",
            ),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "invocation-to-useful timing": (
        "Compiled CLI deploy with a cached image and local weights through the first matching "
        "Docker worker response, with a separate failed transfer attempt",
        {"delivery-timing.jsonl": ("TestPgDockerPreparedDeployToFirstUseful",)},
    ),
}


def delivery_receipt(run, hashes):
    """Require exactly one pass for each claimed check, including optional MinIO tests."""
    evidence = {}
    rows = []
    for assertion, (scope, fixtures) in DELIVERY_CHECKS.items():
        actions = {}
        for name, names in fixtures.items():
            if name not in evidence:
                raw = (run / name).read_bytes()
                hashes[name] = hashlib.sha256(raw).hexdigest()
                evidence[name] = raw
            actions[name] = go_terminal_actions(evidence[name], names)
            if any(events != ["pass"] for events in actions[name].values()):
                raise ValueError(f"{name} is missing a required delivery test pass for {assertion}")
        rows.append(
            {
                "assertion": assertion,
                "scope": scope,
                "status": "passed" if fixtures else "blocked",
                "test_actions": actions,
            }
        )
    return rows


def _cli_phases(trace, expected):
    if (
        trace["schema_version"] != 1
        or not trace["attempt_id"].startswith("deploy_")
        or [(phase["name"], phase["outcome"]) for phase in trace["phases"]] != expected
    ):
        raise ValueError("Unexpected CLI deploy report or phases")
    phase_end = 0
    for phase in trace["phases"]:
        started, duration = phase["started_seconds"], phase["seconds"]
        if not (
            math.isfinite(started)
            and math.isfinite(duration)
            and started >= phase_end
            and duration > 0
        ):
            raise ValueError("CLI deploy phases are out of order or lack durations")
        phase_end = started + duration
    if not math.isfinite(trace["elapsed_seconds"]) or phase_end > trace["elapsed_seconds"]:
        raise ValueError("CLI deploy phases exceed elapsed time")
    return phase_end


def deploy_timing_receipt(run, hashes):
    """Join the two CLI attempts to a workload result and the exact worker release."""
    files = {}
    paths = ("deploy-transfer-failed.json", "deploy-ready.json", "deploy-to-useful.json")
    for name in paths:
        raw = (run / name).read_bytes()
        files[name] = json.loads(raw)
        hashes[name] = hashlib.sha256(raw).hexdigest()
    failed, ready, sample = (files[name] for name in paths)
    try:
        _cli_phases(failed, [("validation", "complete"), ("artifact_upload", "failed")])
        ready_phase_end = _cli_phases(
            ready,
            [
                (phase, "complete")
                for phase in ("validation", "artifact_upload", "api_deploy", "wait_for_ready")
            ],
        )
        if (
            failed["outcome"] != "failed"
            or any(
                failed.get(key) is not None for key in ("ready_seconds", "revision_id", "app_id")
            )
            or ready["outcome"] != "ready"
            or failed["attempt_id"] == ready["attempt_id"]
            or sample["cohort"] != "cached_image_local_weights"
            or sample["placement"] != "local_process"
            or type(sample["rejected_transfer_bytes"]) is not int
            or sample["rejected_transfer_bytes"] <= 0
            or any(failed[key] != ready[key] for key in ("org_id", "app"))
            or ready["org_id"] != sample["organization"]
            or any(
                not ready[key] or ready[key] != sample[key]
                for key in ("app", "app_id", "revision_id", "spec_sha256", "artifact_id")
            )
        ):
            raise ValueError(
                "Deploy attempts are missing their failed transfer or release identity"
            )
        timing_fields = (
            "acceptance_s",
            "preparation_start_s",
            "preparation_end_s",
            "serving_observed_s",
            "cli_exit_s",
            "probe_start_s",
            "probe_send_s",
            "first_useful_s",
            "acceptance_to_first_useful_s",
            "fixture_delay_s",
        )
        accept, prep_start, prep_end, serving, cli_exit, probe, sent, useful, platform, delay = (
            sample[field] for field in timing_fields
        )
        if (
            not all(
                type(sample[k]) in (int, float) and math.isfinite(sample[k]) for k in timing_fields
            )
            or not 0 < accept <= prep_start < prep_end < serving < probe < sent < useful
            or not ready_phase_end
            <= ready["ready_seconds"]
            <= ready["elapsed_seconds"]
            <= cli_exit
            < probe
            or not math.isclose(useful - accept, platform, abs_tol=0.001)
            or delay != 0.2
            or useful - sent < delay
        ):
            raise ValueError(
                "Deploy milestones do not reconcile through the delayed useful response"
            )
        _validate_worker(sample)
    except (TypeError, KeyError, AttributeError) as error:
        raise ValueError("Malformed deploy-to-useful evidence") from error
    return {
        "cohort": sample["cohort"],
        "attempt_id": ready["attempt_id"],
        "failed_transfer_attempt_id": failed["attempt_id"],
        "allocation_id": sample["allocation_id"],
        "image": sample["image"],
        "placement": sample["placement"],
        "invocation_to_useful_s": useful,
        "acceptance_to_useful_s": platform,
        "cli_invocation_to_ready_s": ready["ready_seconds"],
        "build_and_publish_included": False,
    }


def _validate_worker(sample):
    worker = sample["worker"]
    launch = worker["launch"]
    milestones = launch["milestones"]
    if (
        not all(sample[key] for key in ("allocation_id", "session_id", "preparation_job_id"))
        or worker["allocation_id"] != sample["allocation_id"]
        or worker["organization"] != sample["organization"]
        or worker["app"] != sample["app"]
        or worker["revision"] != sample["revision_id"]
        or worker["agent_epoch"] != sample["agent_epoch"]
        or worker["artifact_verified_epoch"] != sample["agent_epoch"]
        or not milestones
        or milestones[-1]["name"] != "admittable"
        or not math.isfinite(launch["admittable_seconds"])
        or launch["admittable_seconds"] <= 0
    ):
        raise ValueError("Deploy worker does not match the useful session and prepared release")
    (replica,) = [row for row in worker["replicas"] if row["replica_id"] == sample["replica_id"]]
    if (
        replica["agent_epoch"] != sample["agent_epoch"]
        or replica["generation"] != sample["generation"]
        or replica["gateway_path_healthy"] is not True
        or replica["native_probe_verified"] is not True
    ):
        raise ValueError("Deploy worker did not verify the useful session's replica generation")
    (cold,) = replica["starts"]
    validate_start(cold, "cold_start", sample["generation"])
