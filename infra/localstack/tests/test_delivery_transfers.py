"""A complete server offset must not hide a retransmitted or unconfirmed payload."""

import hashlib
import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import workloads
from plan28_closeout import native_closeout
from plan28_delivery import upload_cohort_evidence
from plan28_staging import plan_digest


@pytest.fixture
def measured(tmp_path):
    tmp_path = tmp_path / "prepared-delivery"
    tmp_path.mkdir()

    def file(name, value):
        return {
            "path": name,
            "size": len(value),
            "sha256": "sha256:" + hashlib.sha256(value).hexdigest(),
        }

    shared = file("a-shared.txt", b"aa")
    original = {
        "mount_path": "/semaphore/artifacts",
        "files": [shared, file("b-revision.txt", b"old")],
    }
    replacement = {
        "mount_path": "/semaphore/artifacts",
        "files": [shared, file("b-revision.txt", b"new!")],
    }
    cases = [
        (original, [0, 0], False, False, 2, 1),
        (original, [2, 0], False, True, 3, 1),
        (original, [2, 3], True, True, 0, 0),
        (replacement, [2, 0], False, False, 0, 0),
        (replacement, [2, 0], False, True, 4, 1),
    ]
    records = []
    for i, (bundle, offsets, initial_complete, complete, size, puts) in enumerate(cases, 1):
        receipt = {
            "schema_version": 1,
            "attempt_id": f"upload_fixture{i}",
            "org_id": "org",
            "app": "delivery",
            "artifact_id": hashlib.sha256(
                json.dumps(bundle, separators=(",", ":")).encode()
            ).hexdigest(),
            "restart": False,
            "initial_complete": initial_complete,
            "complete": complete,
            "initial_files": [
                {**f, "offset": o} for f, o in zip(bundle["files"], offsets, strict=True)
            ],
            "outcome": "complete" if complete else "failed",
            "elapsed_seconds": 1,
            "put_attempts": puts,
            "accepted_puts": puts,
            "unconfirmed_puts": 0,
            "attempted_payload_bytes": size,
            "accepted_payload_bytes": size,
            "unconfirmed_payload_bytes": 0,
        }
        name = f"artifact-upload-{i:02}.json"
        raw = json.dumps(receipt).encode()
        (tmp_path / name).write_bytes(raw)
        records.append(
            {"path": name, "sha256": hashlib.sha256(raw).hexdigest(), "receipt": receipt}
        )
    return tmp_path, records, original, replacement


def verify(measured):
    path, records, original, replacement = measured
    return upload_cohort_evidence(
        path, records, org="org", app="delivery", original=original, replacement=replacement
    )


def test_measured_payload_is_distinct_from_committed_offsets(measured):
    result = verify(measured)
    assert result["total_accepted_payload_bytes"] == 9
    assert result["cohorts"]["unchanged"]["accepted_puts"] == 0
    assert result["cohorts"]["resumed"]["accepted_payload_bytes"] == 3
    assert result["cohorts"]["changed"]["accepted_payload_bytes"] == 4


@pytest.mark.parametrize(
    "index,key,value",
    [
        (2, "put_attempts", 1),
        (2, "accepted_payload_bytes", 5),
        (1, "unconfirmed_payload_bytes", 3),
        (4, "accepted_payload_bytes", 6),
        (0, "org_id", "other"),
        (1, "attempt_id", "upload_fixture1"),
        (4, "elapsed_seconds", float("nan")),
        (2, "initial_complete", False),
    ],
)
def test_invalid_counts_are_rejected_even_with_matching_receipt_hash(measured, index, key, value):
    path, records, _, _ = measured
    records[index]["receipt"][key] = value
    raw = json.dumps(records[index]["receipt"]).encode()
    (path / records[index]["path"]).write_bytes(raw)
    records[index]["sha256"] = hashlib.sha256(raw).hexdigest()
    with pytest.raises(ValueError):
        verify(measured)


def test_missing_or_tampered_raw_receipt_stays_unproved(measured):
    path, records, _, _ = measured
    (path / records[2]["path"]).write_text("{}")
    with pytest.raises(ValueError):
        verify(measured)
    records.pop()
    with pytest.raises(ValueError, match="five measured"):
        verify(measured)


def test_native_closeout_rehashes_the_uploads_instead_of_trusting_summary(measured):
    path, records, original, replacement = measured
    plan = {"kind": "aws-staging-suite", "inputs": {"run_id": "run"}}
    plan["plan_sha256"] = plan_digest(plan)
    steps = {
        "delivery_manifests": {"original": original, "replacement": replacement},
        "delivery_identity": {"organization": "org", "app": "delivery", "app_id": "incarnation"},
        "artifact_upload_attempts": records,
        "delivery_transfer": verify(measured),
    }
    result = {
        "plan_sha256": plan["plan_sha256"],
        "run_id": "run",
        "workloads_requested": ["prepared-delivery"],
        "workloads": {
            "prepared-delivery": {"steps": steps, "observation": str(path / "observation.json")}
        },
        "teardown": {"verified_empty": False, "kept": True, "local_left": {}},
    }

    def close():
        return native_closeout(json.dumps(plan).encode(), json.dumps(result).encode(), path.parent)[
            "workloads"
        ][0]

    assert close()["delivery_transfer"] == steps["delivery_transfer"]
    (path / records[2]["path"]).write_text("[]")
    finding = close()
    assert finding["delivery_transfer"] is None
    assert any("delivery transfer evidence unavailable" in p for p in finding["problems"])


def test_harness_retains_the_receipt_when_the_cli_fails(tmp_path):
    def cli(*args, **kwargs):
        report = Path(args[args.index("--report") + 1])
        report.write_text('{"outcome":"failed","accepted_payload_bytes":17}')
        raise RuntimeError("upload b-revision.txt: fixture missing")

    run = SimpleNamespace(
        name="prepared-delivery",
        org="org",
        app="delivery",
        dir=tmp_path,
        outcome={"steps": {}},
        stack=SimpleNamespace(cli=cli),
    )
    with pytest.raises(RuntimeError):
        workloads.Run.upload_artifacts(run, tmp_path / "spec.json", tmp_path)
    records = run.outcome["steps"]["artifact_upload_attempts"]
    assert len(records) == 1 and records[0]["receipt"]["accepted_payload_bytes"] == 17
    assert (
        records[0]["sha256"]
        == hashlib.sha256((tmp_path / records[0]["path"]).read_bytes()).hexdigest()
    )
