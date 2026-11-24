"""R7 launcher run-gate semantics: mirror the bake gate — archive a non-complete
run-r7 dir as run-r7-failed-<ts> and proceed; refuse only a verified-complete receipt."""

import importlib.util
import json
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

LAUNCHER = Path(__file__).resolve().parents[3] / "dist/r7-session-20261124-fix/run_full_r7.py"

_spec = importlib.util.spec_from_file_location("run_full_r7", LAUNCHER)
launcher = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(launcher)


def write_receipt(work, status, verified_empty):
    work.mkdir(parents=True)
    receipt = {"status": status, "teardown": {"verified_empty": verified_empty}}
    (work / "result.json").write_text(json.dumps(receipt))


def test_missing_work_dir_proceeds(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    launcher.prepare_run_work()
    assert not work.exists()


def test_incomplete_receipt_is_archived_and_relaunch_proceeds(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    write_receipt(work, "partial", True)
    (work / "evidence").mkdir()
    (work / "evidence" / "worker-evidence.json").write_text("{}")
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    launcher.prepare_run_work()
    archives = list(tmp_path.glob("run-r7-failed-*"))
    assert len(archives) == 1
    assert not work.exists()
    assert json.loads((archives[0] / "result.json").read_text())["status"] == "partial"
    # the work dir is archived whole, not just its receipt
    assert (archives[0] / "evidence" / "worker-evidence.json").exists()


def test_existing_archive_of_the_same_stamp_does_not_crash(tmp_path, monkeypatch):
    class _Fixed(datetime):
        @classmethod
        def now(cls, tz=None):
            return datetime(2026, 11, 24, 12, 0, 0, tzinfo=UTC)

    work = tmp_path / "run-r7"
    write_receipt(work, "partial", True)
    preexisting = tmp_path / "run-r7-failed-20261124-120000"
    preexisting.mkdir()
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    monkeypatch.setattr(launcher, "datetime", _Fixed)
    launcher.prepare_run_work()
    assert not work.exists()
    assert (preexisting / "result.json").is_file() is False
    assert json.loads(
        (tmp_path / "run-r7-failed-20261124-120000-1" / "result.json").read_text()
    )["status"] == "partial"


def test_failed_receipt_is_archived(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    write_receipt(work, "failed", True)
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    launcher.prepare_run_work()
    assert list(tmp_path.glob("run-r7-failed-*"))


def test_unreadable_receipt_is_archived(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    work.mkdir()
    (work / "result.json").write_text("{not json")
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    launcher.prepare_run_work()
    assert list(tmp_path.glob("run-r7-failed-*"))


def test_complete_with_unverified_teardown_is_archived(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    write_receipt(work, "complete", False)
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    launcher.prepare_run_work()
    assert list(tmp_path.glob("run-r7-failed-*"))


def test_verified_complete_receipt_refuses_relaunch(tmp_path, monkeypatch):
    work = tmp_path / "run-r7"
    write_receipt(work, "complete", True)
    monkeypatch.setattr(launcher, "RUN_WORK", work)
    with pytest.raises(RuntimeError, match="verified-complete"):
        launcher.prepare_run_work()
    assert work.exists()
    assert not list(tmp_path.glob("run-r7-failed-*"))


# --- bake gate: only a verified pass receipt matching the current pack is reused ---

AGENT_NEW = "324e1b789a50c835b125c772dbdf527bad30d31607303ab18294fbee4ad61df7"
AGENT_OLD = "c406dba1d46edc0ed47ae5a2b0afd2fea9bd7c44d212afafd122a5f5e3595bfc"
PROFILE = "8763f0411f5cb193838f9b05ba1e5a0b5912bf302c24309fd7fdaf74895368d7"
RELEASE = {"artifacts": {"sema-linux": AGENT_NEW}}


def set_bake_work(tmp_path, monkeypatch, status, agent, preflight_ok=True):
    session = tmp_path / "session"
    session.mkdir()
    (session / "nebius-r7-template.json").write_text(json.dumps({"gpu_profile_sha256": PROFILE}))
    bake = session / "bake"
    bake.mkdir()
    (bake / "result.json").write_text(
        json.dumps({"status": status, "cleanup": {"verified_empty": True}})
    )
    preflight = {
        "environment": "real GPU",
        "passed": preflight_ok,
        "cleanup_verified": preflight_ok,
        "gpu_uuid": "GPU-x",
        "cdi_uuid": "GPU-x",
        "agent_sha256": agent,
        "profile_sha256": PROFILE,
        "image_id": "computeimage-x",
    }
    (bake / "preflight.json").write_text(json.dumps(preflight))
    monkeypatch.setattr(launcher, "BAKE_WORK", bake)
    monkeypatch.setattr(launcher, "SESSION", session)
    return bake


def test_matching_verified_bake_receipt_is_reused(tmp_path, monkeypatch):
    bake = set_bake_work(tmp_path, monkeypatch, "pass", AGENT_NEW)
    assert launcher.prepare_bake_work(RELEASE) is True
    assert bake.exists()
    assert not list(tmp_path.glob("bake-failed-*"))


def test_pre_fix_agent_bake_receipt_is_archived_and_rebaked(tmp_path, monkeypatch):
    bake = set_bake_work(tmp_path, monkeypatch, "pass", AGENT_OLD)
    assert launcher.prepare_bake_work(RELEASE) is False
    assert not bake.exists()
    assert len(list(bake.parent.glob("bake-failed-*"))) == 1


def test_bake_receipt_without_preflight_is_archived(tmp_path, monkeypatch):
    bake = set_bake_work(tmp_path, monkeypatch, "pass", AGENT_NEW)
    (bake / "preflight.json").unlink()
    assert launcher.prepare_bake_work(RELEASE) is False
    assert len(list(bake.parent.glob("bake-failed-*"))) == 1


def test_failed_bake_receipt_is_archived_even_if_preflight_matches(tmp_path, monkeypatch):
    bake = set_bake_work(tmp_path, monkeypatch, "fail", AGENT_NEW)
    assert launcher.prepare_bake_work(RELEASE) is False
    assert len(list(bake.parent.glob("bake-failed-*"))) == 1
