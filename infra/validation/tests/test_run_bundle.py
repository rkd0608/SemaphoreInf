"""Run-bundle generator tests (Program C): idempotence, re-basis, consumed-claim handling."""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from run_bundle import reprepare  # noqa: E402


def make_packet(tmp_path, ledger, live_key):
    packet = tmp_path / "packet"
    packet.mkdir()
    pinned = tmp_path / "pinned-source.txt"
    pinned.write_text("pin me")
    plan = {
        "kind": "nebius-r7-l40s-image",
        "run_id": "r7img-test",
        "budget": {"envelope_usd": 5, "prior_reserved_usd": 100},
        "files": {"pinned-source.txt": "PLACEHOLDER"},
        "plan_sha256": "PLACEHOLDER",
    }
    (packet / "image-plan.json").write_text(json.dumps(plan, indent=2) + "\n")
    ledger_path = tmp_path / "gpu-budget.json"
    ledger_path.write_text(json.dumps(ledger, indent=2) + "\n")
    return packet, ledger_path, pinned


def seed_digest(pinned, packet):
    # One preparation must pin the file and digest; this helper asserts that invariant.
    plan = json.loads((packet / "image-plan.json").read_text())
    assert plan["files"]["pinned-source.txt"] != "PLACEHOLDER"
    assert plan["plan_sha256"] != "PLACEHOLDER"


def test_reprepare_is_idempotent_with_unchanged_inputs(tmp_path):
    ledger = {"entries": [{"reserved_usd": 100}], "r7_authorizations": {}}
    packet, ledger_path, pinned = make_packet(tmp_path, ledger, 100)
    first = reprepare(packet, ledger_path, tmp_path)
    digest_one = json.loads((packet / "image-plan.json").read_text())["plan_sha256"]
    second = reprepare(packet, ledger_path, tmp_path)
    digest_two = json.loads((packet / "image-plan.json").read_text())["plan_sha256"]
    assert first["plan_sha256"] == second["plan_sha256"] == digest_one == digest_two
    assert not first["claimed_before"] and not second["claimed_before"]
    assert json.loads((packet / "image-plan.json").read_text())["budget"]["prior_reserved_usd"] == 100


def test_reprepare_rebases_on_ledger_drift(tmp_path):
    ledger = {"entries": [{"reserved_usd": 100}], "r7_authorizations": {}}
    packet, ledger_path, _ = make_packet(tmp_path, ledger, 100)
    reprepare(packet, ledger_path, tmp_path)
    ledger["entries"].append({"reserved_usd": 20})  # a claim reserved more since
    ledger_path.write_text(json.dumps(ledger, indent=2) + "\n")
    result = reprepare(packet, ledger_path, tmp_path)
    plan = json.loads((packet / "image-plan.json").read_text())
    assert result["live_basis"] == 120
    assert plan["budget"]["prior_reserved_usd"] == 120


def test_reprepare_bumps_run_id_after_a_consumed_claim(tmp_path):
    ledger = {"entries": [{"reserved_usd": 100}, {"reserved_usd": 5}],
              "r7_authorizations": {}}
    packet, ledger_path, _ = make_packet(tmp_path, ledger, 100)
    first = reprepare(packet, ledger_path, tmp_path)
    # The first attempt's claim was consumed (aborted): bump and re-basis.
    ledger["r7_authorizations"][first["plan_sha256"]] = {"claimed_by": "someone"}
    ledger_path.write_text(json.dumps(ledger, indent=2) + "\n")
    second = reprepare(packet, ledger_path, tmp_path)
    plan = json.loads((packet / "image-plan.json").read_text())
    assert second["claimed_before"] is True
    assert plan["run_id"] != "r7img-test"
    assert plan["budget"]["prior_reserved_usd"] == 105


def test_reprepare_refreshes_drifted_pins(tmp_path):
    ledger = {"entries": [{"reserved_usd": 100}], "r7_authorizations": {}}
    packet, ledger_path, pinned = make_packet(tmp_path, ledger, 100)
    reprepare(packet, ledger_path, tmp_path)
    plan_before = json.loads((packet / "image-plan.json").read_text())
    pinned.write_text("changed on disk")  # source drift between preparation and relaunch
    result = reprepare(packet, ledger_path, tmp_path)
    plan_after = json.loads((packet / "image-plan.json").read_text())
    assert plan_after["files"]["pinned-source.txt"] != plan_before["files"]["pinned-source.txt"]
    assert plan_after["plan_sha256"] != plan_before["plan_sha256"]
    assert result["plan_sha256"] == plan_after["plan_sha256"]
