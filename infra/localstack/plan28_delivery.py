"""Record Plan 28 delivery evidence at the boundary each fixture exercises."""

import hashlib
import json
import math
import re
from pathlib import Path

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
        "Initial local deploy, repeat with zero weight PUTs and staged replacement uploading only "
        "the changed file, with versioned placement reuse checked independently",
        {
            "delivery-artifact.jsonl": (
                PUBLIC_IMPORT_TEST,
                "TestUploadBlobReuseAcrossManifestsAndPublicImports",
                PLACEMENT_TEST,
            ),
            "delivery-timing.jsonl": ("TestPgDockerPreparedDeployToFirstUseful",),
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
        "Compiled CLI build, registry push and local weight upload through the first matching "
        "Docker worker response, with a separate failed transfer attempt",
        {"delivery-timing.jsonl": ("TestPgDockerPreparedDeployToFirstUseful",)},
    ),
}


def upload_cohort_evidence(directory, records, *, org, app, original, replacement):
    """Rehash five upload attempts; offsets alone never prove zero client transfer."""
    if len(records) != 5 or len(original["files"]) != 2 or len(replacement["files"]) != 2:
        raise ValueError("Delivery requires five measured upload attempts for its two-file cohorts")
    root = Path(directory).resolve()
    shared, first = original["files"]
    if shared != replacement["files"][0] or any(
        f["size"] <= 0 for f in (*original["files"], *replacement["files"])
    ):
        raise ValueError("Delivery requires nonempty unchanged and changed files")
    last = replacement["files"][1]
    expected = (
        ("interrupted", original, (0, 0), False, False, shared["size"], 1),
        ("resumed", original, (shared["size"], 0), False, True, first["size"], 1),
        ("unchanged", original, (shared["size"], first["size"]), True, True, 0, 0),
        ("changed_interrupted", replacement, (shared["size"], 0), False, False, 0, 0),
        ("changed", replacement, (shared["size"], 0), False, True, last["size"], 1),
    )
    ids, result = set(), {}
    for index, (record, cohort) in enumerate(zip(records, expected, strict=True), 1):
        label, manifest, offsets, initially_complete, complete, byte_count, puts = cohort
        name = f"artifact-upload-{index:02}.json"
        path = (root / name).resolve()
        if record.get("path") != name or not path.is_relative_to(root):
            raise ValueError("Delivery upload receipt path differs from the measured cohort")
        raw = path.read_bytes()
        receipt = json.loads(raw)
        if not isinstance(receipt, dict):
            raise ValueError("Delivery upload receipt must be an object")
        artifact = hashlib.sha256(json.dumps(manifest, separators=(",", ":")).encode()).hexdigest()
        files = [
            {**f, "offset": offset} for f, offset in zip(manifest["files"], offsets, strict=True)
        ]
        wanted = {
            "schema_version": 1,
            "org_id": org,
            "app": app,
            "artifact_id": artifact,
            "restart": False,
            "initial_complete": initially_complete,
            "initial_files": files,
            "outcome": "complete" if complete else "failed",
            "complete": complete,
            "put_attempts": puts,
            "accepted_puts": puts,
            "attempted_payload_bytes": byte_count,
            "accepted_payload_bytes": byte_count,
            "unconfirmed_puts": 0,
            "unconfirmed_payload_bytes": 0,
        }
        attempt = receipt.get("attempt_id")
        elapsed = receipt.get("elapsed_seconds")
        if (
            record.get("receipt") != receipt
            or record.get("sha256") != hashlib.sha256(raw).hexdigest()
            or any(
                receipt.get(k) != v or type(receipt.get(k)) is not type(v)
                for k, v in wanted.items()
            )
            or not isinstance(attempt, str)
            or not re.fullmatch(r"upload_[A-Za-z0-9]+", attempt)
            or attempt in ids
            or type(elapsed) not in (int, float)
            or not 0 < elapsed < math.inf
        ):
            raise ValueError(f"Delivery {label} lacks matching upload counts and committed offsets")
        ids.add(attempt)
        result[label] = {
            "attempt_id": attempt,
            "artifact_id": artifact,
            "accepted_payload_bytes": byte_count,
            "accepted_puts": puts,
            "report": name,
            "sha256": record["sha256"],
        }
    return {
        "schema_version": 1,
        "cohorts": result,
        "total_accepted_payload_bytes": sum(
            row["accepted_payload_bytes"] for row in result.values()
        ),
        "scope": "client PUT payload acknowledged by a successful reply; "
        "not wire bytes or billed transfer",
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
    containers = {}
    child_end = 0
    for phase in trace["phases"]:
        started, duration = phase["started_seconds"], phase["seconds"]
        elapsed = started + duration
        if not (
            math.isfinite(started) and math.isfinite(duration) and started >= 0 and duration > 0
        ):
            raise ValueError("CLI deploy phases are out of order or lack durations")
        parent = phase.get("parent")
        if parent:
            low, high = containers[parent]
            if (
                parent != "image_prepare"
                or phase["name"] not in ("image_build", "image_publish")
                or not max(low, child_end) <= started < elapsed <= high
            ):
                raise ValueError("CLI image build and publish do not fit the preparation phase")
            child_end = elapsed
            continue
        if started < phase_end or phase["name"] in ("image_build", "image_publish"):
            raise ValueError("CLI deploy phases overlap or lose their parent phase")
        containers[phase["name"]] = (started, elapsed)
        phase_end = elapsed
    if not math.isfinite(trace["elapsed_seconds"]) or phase_end > trace["elapsed_seconds"]:
        raise ValueError("CLI deploy phases exceed elapsed time")
    return phase_end


def deploy_timing_receipt(run, hashes):
    """Join the two CLI attempts to a workload result and the exact worker release."""
    files = {}
    paths = (
        "deploy-transfer-failed.json",
        "deploy-ready.json",
        "deploy-to-useful.json",
        "deploy-unchanged.json",
        "deploy-redeployments.json",
        "deploy-changed-upload.json",
        "deploy-changed-stage.json",
        "deploy-changed-promote.json",
    )
    for name in paths:
        raw = (run / name).read_bytes()
        files[name] = json.loads(raw)
        hashes[name] = hashlib.sha256(raw).hexdigest()
    failed, ready, sample = (files[name] for name in paths[:3])
    try:
        _cli_phases(failed, [("validation", "complete"), ("artifact_upload", "failed")])
        ready_phase_end = _cli_phases(
            ready,
            [
                (phase, "complete")
                for phase in (
                    "validation",
                    "registry_credential",
                    "image_prepare",
                    "image_build",
                    "image_publish",
                    "artifact_upload",
                    "api_deploy",
                    "wait_for_ready",
                )
            ],
        )
        if (
            failed["outcome"] != "failed"
            or any(
                failed.get(key) is not None for key in ("ready_seconds", "revision_id", "app_id")
            )
            or ready["outcome"] != "ready"
            or failed["attempt_id"] == ready["attempt_id"]
            or sample["cohort"] != "build_publish_local_weights"
            or sample["placement"] != "local_process"
            or not sample["image"].startswith(
                sample["registry"] + "/sema/" + sample["organization"] + "/"
            )
            or sample["upload_parts"] != 2
            or sample["upload_bytes"] <= 0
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
            "image_prefetch_end_s",
            "serving_observed_s",
            "cli_exit_s",
            "probe_start_s",
            "probe_send_s",
            "first_useful_s",
            "acceptance_to_first_useful_s",
            "fixture_delay_s",
        )
        (
            accept,
            prep_start,
            prep_end,
            prefetch,
            serving,
            cli_exit,
            probe,
            sent,
            useful,
            platform,
            delay,
        ) = (sample[field] for field in timing_fields)
        if (
            not all(
                type(sample[k]) in (int, float) and math.isfinite(sample[k]) for k in timing_fields
            )
            or not 0 < accept <= prep_start < prep_end < prefetch < serving < probe < sent < useful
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
        redeployments = _validate_redeployments(files, ready, sample)
    except (TypeError, KeyError, AttributeError) as error:
        raise ValueError("Malformed deploy-to-useful evidence") from error
    return {
        "cohort": sample["cohort"],
        "attempt_id": ready["attempt_id"],
        "failed_transfer_attempt_id": failed["attempt_id"],
        "allocation_id": sample["allocation_id"],
        "image": sample["image"],
        "base_image": sample["base_image"],
        "registry": sample["registry"],
        "placement": sample["placement"],
        "upload_bytes": sample["upload_bytes"],
        "invocation_to_useful_s": useful,
        "acceptance_to_useful_s": platform,
        "cli_invocation_to_ready_s": ready["ready_seconds"],
        "build_and_publish_included": True,
        "redeployments": redeployments,
    }


def _validate_redeployments(files, ready, initial):
    repeat = files["deploy-unchanged.json"]
    end = _cli_phases(
        repeat,
        [
            (phase, "complete")
            for phase in ("validation", "artifact_upload", "api_deploy", "wait_for_ready")
        ],
    )
    series = files["deploy-redeployments.json"]
    unchanged, changed = series["unchanged"], series["changed"]
    upload = files["deploy-changed-upload.json"]
    stage = files["deploy-changed-stage.json"]["data"]
    promotion = files["deploy-changed-promote.json"]["data"]
    if (
        repeat["outcome"] != "ready"
        or repeat["attempt_id"] == ready["attempt_id"]
        or any(
            repeat[key] != ready[key]
            for key in ("org_id", "app", "app_id", "artifact_id", "revision_id", "spec_sha256")
        )
        or series["app_id"] != initial["app_id"]
        or series["image"] != initial["image"]
        or any(
            unchanged[key] != initial[key]
            for key in ("allocation_id", "revision_id", "artifact_id")
        )
        or unchanged["generation"] <= initial["generation"]
        or unchanged["upload_bytes"] != 0
        or unchanged["upload_parts"] != 0
        or not end
        <= repeat["ready_seconds"]
        <= repeat["elapsed_seconds"]
        <= unchanged["cli_exit_s"]
        < unchanged["first_useful_s"]
        or any(
            not changed[key] or changed[key] == initial[key]
            for key in ("allocation_id", "revision_id", "artifact_id")
        )
        or len({initial["session_id"], unchanged["session_id"], changed["session_id"]}) != 3
        or not 0 < changed["upload_bytes"] == series["changed_file_size"]
        or changed["upload_parts"] != 1
        or not 0
        < changed["upload_end_s"]
        < changed["stage_end_s"]
        < changed["promotion_end_s"]
        < changed["first_useful_s"]
        or upload["artifact_id"] != changed["artifact_id"]
        or upload["complete"] is not True
        or stage["id"] != promotion["id"]
        or stage["state"] != "staged"
        or promotion["state"] != "promoted"
        or stage["revision_id"] != changed["revision_id"]
        or promotion["revision_id"] != changed["revision_id"]
    ):
        raise ValueError(
            "Redeployment evidence does not prove zero-byte reuse and one changed file"
        )
    return series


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
