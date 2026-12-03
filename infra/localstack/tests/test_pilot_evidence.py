"""A retained pilot record keeps its original JSON and each imported attempt."""

import hashlib
import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from pilot_evidence import append_evidence, read_pilot
from workloads import Run


def test_append_preserves_baseline_and_rejects_reused_ids(tmp_path):
    path = tmp_path / "result.json"
    baseline = {
        "run_id": "pilot",
        "plan_sha256": "freeze",
        "workloads": {
            "http-stream": {
                "status": "failed",
                "error": "missing fixture",
            }
        },
    }
    path.write_text(json.dumps(baseline))
    original_sha = hashlib.sha256(path.read_bytes()).hexdigest()
    hosted = {"scope": "retained CPU", "workloads": {"http-stream": {"status": "complete"}}}
    historical = {"scope": "historical GPU", "plan_sha256": "different freeze"}
    append_evidence(path, "pilot", "freeze", "http-stream-01", hosted)
    append_evidence(path, "pilot", "freeze", "phase2", historical)
    with pytest.raises(ValueError, match="already recorded"):
        append_evidence(path, "pilot", "freeze", "phase2", {})
    with pytest.raises(ValueError, match="different run or plan"):
        append_evidence(path, "pilot", "other", "phase2b", {})
    record = read_pilot(path, "pilot", "freeze")
    extension = record.pop("pilot_evidence")
    assert extension["original_file_sha256"] == original_sha
    assert extension["entries"] == {"http-stream-01": hosted, "phase2": historical}
    assert record == baseline


def test_pilot_app_identity_is_specific_to_the_append_attempt(tmp_path):
    apps = []
    for attempt in ("delivery-01", "delivery-02"):
        attempt_dir = tmp_path / attempt
        attempt_dir.mkdir()
        stack = SimpleNamespace(dir=attempt_dir, pilot_append=True)
        run = Run(SimpleNamespace(stack=stack), "prepared-delivery", {})
        assert run.dir == attempt_dir / "prepared-delivery"
        apps.append(run.app)
    assert len(set(apps)) == 2
    assert "prepareddelivery" not in apps
