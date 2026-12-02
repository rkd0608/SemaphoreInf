"""Only owned worker resources may settle; missing or misleading recycle evidence refuses."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_prepared_cleanup as cleanup


def test_disk_headroom_fails_before_any_service_or_worker_start(tmp_path, monkeypatch):
    gib = 2**30
    monkeypatch.setattr(
        cleanup.shutil, "disk_usage", lambda _: SimpleNamespace(total=460 * gib, free=2 * gib)
    )
    with pytest.raises(ValueError, match="requires 5.60 GiB"):
        cleanup.check_headroom(tmp_path)
    monkeypatch.setattr(
        cleanup.shutil, "disk_usage", lambda _: SimpleNamespace(total=460 * gib, free=11 * gib)
    )
    assert cleanup.check_headroom(tmp_path)["headroom_ok"] is True
    with pytest.raises(ValueError, match="existing directory"):
        cleanup.check_headroom(tmp_path / "missing")


def test_private_backend_keeps_a_host_scratch_budget(tmp_path, monkeypatch):
    gib = 2**30
    monkeypatch.setattr(
        cleanup.shutil, "disk_usage", lambda _: SimpleNamespace(total=460 * gib, free=4 * gib)
    )
    assert cleanup.check_headroom(tmp_path, private_minio=True)["required_free_bytes"] == 3 * gib
    with pytest.raises(ValueError):
        cleanup.check_headroom(tmp_path)
    monkeypatch.setattr(
        cleanup.shutil, "disk_usage", lambda _: SimpleNamespace(total=460 * gib, free=2 * gib)
    )
    with pytest.raises(ValueError):
        cleanup.check_headroom(tmp_path, private_minio=True)


def test_private_storage_close_requires_verified_detach_and_preserves_image(tmp_path, monkeypatch):
    image = tmp_path / "minio-backend.dmg"
    image.write_bytes(b"backend bytes")
    mounted = [True]
    monkeypatch.setattr(cleanup.os.path, "ismount", lambda _: mounted[0])
    calls = []

    def detach(args, **kwargs):
        calls.append(args)
        mounted[0] = False

    monkeypatch.setattr(cleanup.subprocess, "run", detach)
    receipt = cleanup.private_storage(tmp_path, close=True)
    assert receipt["detached"] and len(receipt["sha256"]) == 64
    assert image.read_bytes() == b"backend bytes"
    assert calls == [["hdiutil", "detach", str(tmp_path / "minio-volume")]]
    mounted[0] = True
    monkeypatch.setattr(cleanup.subprocess, "run", lambda *a, **kw: None)
    with pytest.raises(ValueError, match="still mounted"):
        cleanup.private_storage(tmp_path, close=True)


def test_private_storage_refuses_existing_backend(tmp_path):
    (tmp_path / "minio-backend.dmg").write_bytes(b"existing")
    with pytest.raises(ValueError, match="must be new"):
        cleanup.private_storage(tmp_path)


def test_cleanup_checks_only_recorded_pids_and_allocation_labels(tmp_path, monkeypatch):
    (tmp_path / "worker-resources.jsonl").write_text(
        json.dumps({"allocation_id": "owned-one", "pid": 123}) + "\n"
    )
    calls = []

    def absent(pid, signal):
        assert pid == 123 and signal == 0
        raise ProcessLookupError()

    def docker(args, **kwargs):
        calls.append(args)
        assert args[-2:] == ["--filter", "label=semaphore.agent=owned-one"]
        assert not any(word in args for word in ("rm", "prune", "stop", "kill"))
        return SimpleNamespace(returncode=0, stdout="")

    monkeypatch.setattr(cleanup.os, "kill", absent)
    monkeypatch.setattr(cleanup.subprocess, "run", docker)
    assert cleanup.check_cleanup(tmp_path) == {
        "allocations_checked": 1,
        "worker_pids_checked": 1,
        "gateway_pids_checked": 0,
        "controller_pids_checked": 0,
        "load_pids_checked": 0,
        "database_dirs_checked": 0,
        "database_pids_checked": 0,
        "clean": True,
    }
    assert len(calls) == 3
    monkeypatch.setattr(cleanup.os, "kill", lambda *_: None)
    with pytest.raises(ValueError, match="still live"):
        cleanup.check_cleanup(tmp_path)


@pytest.mark.parametrize("kind", ["gateway", "controller", "load"])
def test_fault_process_must_be_recorded_and_absent(tmp_path, monkeypatch, kind):
    path = tmp_path / f"{kind}-resources.jsonl"
    path.write_text(json.dumps({"pid": 123}) + "\n")
    monkeypatch.setattr(cleanup.os, "kill", lambda *_: None)
    with pytest.raises(ValueError, match="still live"):
        cleanup.check_cleanup(tmp_path)

    def absent(*_):
        raise ProcessLookupError()

    monkeypatch.setattr(cleanup.os, "kill", absent)
    assert cleanup.check_cleanup(tmp_path)[f"{kind}_pids_checked"] == 1
    path.write_text(json.dumps({"pid": 0}) + "\n")
    with pytest.raises(ValueError, match=f"invalid local {kind}"):
        cleanup.check_cleanup(tmp_path)


@pytest.mark.parametrize("status,output", [(0, "leftover-container"), (1, "")])
def test_leftovers_or_unreadable_docker_never_settle(tmp_path, monkeypatch, status, output):
    (tmp_path / "worker-resources.jsonl").write_text(
        json.dumps({"allocation_id": "owned", "pid": 0}) + "\n"
    )
    monkeypatch.setattr(
        cleanup.subprocess,
        "run",
        lambda *args, **kwargs: SimpleNamespace(returncode=status, stdout=output),
    )
    with pytest.raises(ValueError, match="cleanup is unresolved"):
        cleanup.check_cleanup(tmp_path)


def test_join_verification_requires_registered_allocation_and_actual_next_generation(tmp_path):
    (tmp_path / "worker-resources.jsonl").write_text(
        json.dumps({"allocation_id": "owned", "pid": 0}) + "\n"
    )
    folder = tmp_path / "prepared-capacity-one"
    folder.mkdir()
    report = {
        "admitted_samples": 1,
        "ready_before_request": 1,
        "unknown": 0,
        "ready_before_request_rate": 1,
        "warm_hit_rate": None,
        "sessions": [{"allocation_id": "owned", "replica_id": "r", "generation": 1}],
    }
    before = {
        "organization": "org",
        "app": "echo",
        "app_id": "app-id",
        "revision_id": "rev",
        "spec_sha256": "digest",
        "replicas": [{"replica_id": "r", "generation": 1}],
    }
    after = {**before, "replicas": [{"replica_id": "r", "generation": 2}]}

    def write():
        (folder / "joined.json").write_text(json.dumps(report))
        (folder / "before.json").write_text(json.dumps({"evidence": before}))
        (folder / "after.json").write_text(json.dumps({"evidence": after}))

    write()
    assert cleanup.verify_joins(tmp_path)["joined_recycle_samples"] == 1
    after["replicas"][0]["generation"] = 1
    write()
    with pytest.raises(ValueError, match="advance"):
        cleanup.verify_joins(tmp_path)
    after["replicas"][0]["generation"] = 2
    report["sessions"][0]["allocation_id"] = "foreign"
    write()
    with pytest.raises(ValueError, match="not registered"):
        cleanup.verify_joins(tmp_path)


def test_no_worker_creation_is_clean_but_cannot_pass_rehearsal(tmp_path):
    assert cleanup.check_cleanup(tmp_path)["clean"] is True
    with pytest.raises(ValueError, match="did not execute"):
        cleanup.verify_joins(tmp_path)


def test_database_directories_and_pids_must_be_settled(tmp_path, monkeypatch):
    data = tmp_path / "database-failover-dial" / "primary"
    data.mkdir(parents=True)
    path = tmp_path / "database-resources.jsonl"
    path.write_text(
        json.dumps({"data_dir": str(data), "pid": 0})
        + "\n"
        + json.dumps({"data_dir": str(data), "pid": 123})
        + "\n"
    )
    monkeypatch.setattr(cleanup.os, "kill", lambda *_: None)
    with pytest.raises(ValueError, match="still live"):
        cleanup.check_cleanup(tmp_path)

    def absent(*_):
        raise ProcessLookupError()

    monkeypatch.setattr(cleanup.os, "kill", absent)
    assert cleanup.check_cleanup(tmp_path)["database_pids_checked"] == 1
    (data / "postmaster.pid").write_text("123\n")
    with pytest.raises(ValueError, match="database cleanup is unresolved"):
        cleanup.check_cleanup(tmp_path)
    path.write_text(json.dumps({"data_dir": "/unowned/primary", "pid": 123}) + "\n")
    with pytest.raises(ValueError, match="invalid private database"):
        cleanup.check_cleanup(tmp_path)
