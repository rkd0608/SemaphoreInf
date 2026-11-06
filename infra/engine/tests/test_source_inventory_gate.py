"""The owner ledger cannot silently accept source/field drift or become GPU proof."""

import copy
import hashlib
import json
from pathlib import Path

from tools import check_engine_inventory


def test_current_owner_ledger_matches_actual_source_without_claiming_completeness(source):
    path = Path(__file__).resolve().parents[3] / "engine/state-owners.json"
    ledger = json.loads(path.read_text())
    report = check_engine_inventory.check(source, ledger)
    assert report["reviewed_source_matches"]
    assert report["field_count"] >= report["owner_count"] > 0
    assert report["unresolved_dependencies"] and not report["complete_session_inventory"]
    assert not report["checkpoint_supported"]


def test_dependency_owner_ledger_checks_actual_source_without_becoming_state_support(vllm_source):
    path = Path(__file__).resolve().parents[3] / "engine/vllm-state-owners.json"
    result = check_engine_inventory.check(vllm_source, json.loads(path.read_text()))
    assert result["reviewed_source_matches"] and result["field_count"] > result["owner_count"]
    assert result["unresolved_dependencies"] and not result["complete_session_inventory"]
    assert not result["checkpoint_supported"]


def test_new_fields_are_rejected_even_if_somebody_refreshes_only_the_file_hash(
    source, tmp_path, monkeypatch
):
    path = Path(__file__).resolve().parents[3] / "engine/state-owners.json"
    ledger = json.loads(path.read_text())
    owner = next(item for item in ledger["owners"] if item["class"] == "StreamingAudioKVCache")
    reduced = {**ledger, "owners": [copy.deepcopy(owner)]}
    original = (source / owner["path"]).read_text()
    changed = original.replace(
        "    num_layers: int", "    newly_added_cache: object = None\n    num_layers: int"
    )
    target = tmp_path / owner["path"]
    target.parent.mkdir(parents=True)
    target.write_text(changed)
    reduced["owners"][0]["source_sha256"] = hashlib.sha256(changed.encode()).hexdigest()
    monkeypatch.setattr(
        check_engine_inventory.subprocess, "check_output", lambda *a, **kw: ledger["base_commit"]
    )
    report = check_engine_inventory.check(tmp_path, reduced)
    assert not report["reviewed_source_matches"]
    assert "owner_fields_changed:StreamingAudioKVCache" in report["problems"]


def test_wrong_revision_and_duplicate_owners_cannot_pass(source, monkeypatch):
    path = Path(__file__).resolve().parents[3] / "engine/state-owners.json"
    ledger = json.loads(path.read_text())
    ledger["owners"].append(copy.deepcopy(ledger["owners"][0]))
    monkeypatch.setattr(
        check_engine_inventory.subprocess, "check_output", lambda *a, **kw: "different-revision"
    )
    result = check_engine_inventory.check(source, ledger)
    assert "source_revision_mismatch" in result["problems"]
    assert any(reason.startswith("duplicate_owner:") for reason in result["problems"])
