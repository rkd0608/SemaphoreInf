"""S4.5 launcher checks on fakes: offline pinned plan, criteria, and cleanup on every exit path."""

import io
import json
import subprocess
import sys
from types import SimpleNamespace
from typing import ClassVar

import pytest

from infra.validation import app_run, fleet_run


def write(path, data):
    path.write_bytes(data if isinstance(data, bytes) else json.dumps(data).encode())
    return path


@pytest.fixture
def inputs(tmp_path):
    ledger = {
        "entries": [{"reserved_usd": 212.809999}],
        "approved_compute_allowance_usd": 212.809999,
    }
    return SimpleNamespace(
        spec=str(fleet_run.ROOT / "apps/examples/echo.json"),
        binary=str(write(tmp_path / "sema-app", b"\x7fELF" + b"\0" * 64)),
        host_cli=str(write(tmp_path / "sema-cli", b"#!cli")),
        fixture="",
        context_repo="",
        context_commit="",
        context_subdir="moshi",
        workdir="/app",
        region="us-east",
        ledger=str(write(tmp_path / "ledger.json", ledger)),
    )


def test_plan_is_offline_pinned_and_digest_bound(inputs, monkeypatch):
    monkeypatch.setitem(sys.modules, "modal", None)  # any cloud import would fail
    plan = fleet_run.plan(inputs)
    assert plan["plan_sha256"] == app_run.plan_digest(plan)
    assert plan["launch_ready"] is False and plan["fixture"] is None
    assert plan["budget"]["prior_reserved_usd"] == 212.809999
    assert plan["budget"]["additional_proposed_compute_envelope_usd"] == 1.5  # CPU rehearsal
    assert plan["phases"][0]["name"] == "warm_floor"
    assert set(fleet_run.SOURCES) == set(plan["sources"])
    bad = SimpleNamespace(**dict(vars(inputs), binary=inputs.host_cli))
    with pytest.raises(ValueError, match="linux"):
        fleet_run.plan(bad)


def test_evaluate_applies_the_proposal_criteria():
    def load(ok, total, clean=True, gap=0):
        summary = {"OK": ok, "Total": total, "max_receive_gap_p95_ms": gap}
        return {"summary": summary, "usage": {"clean": clean}}

    good = [
        {"name": "warm_floor", "ok": True},
        {"name": "scale_up", "report": load(2, 2), "expect_peak": 2, "peak_allocations": 2},
        {"name": "sustained", "report": load(1, 1, gap=900), "max_gap_ms": 2000},
        {"name": "delete", "ok": True},
    ]
    assert fleet_run.evaluate(good)["pass"] is True
    for broken in (
        {"name": "scale_up", "report": load(2, 2), "expect_peak": 2, "peak_allocations": 3},
        {"name": "scale_up", "report": load(1, 2), "expect_peak": 2, "peak_allocations": 2},
        {"name": "sustained", "report": load(1, 1, gap=2500), "max_gap_ms": 2000},
        {"name": "sustained", "report": load(1, 1, clean=False), "max_gap_ms": 2000},
        {"name": "delete", "ok": False},
    ):
        phases = [p for p in good if p["name"] != broken["name"]] + [broken]
        assert fleet_run.evaluate(phases)["pass"] is False, broken


class FakeModal:
    """Control plane boots, then the campaign fails; an allocated GPU sandbox is still running."""

    def __init__(self, cluster_holder):
        fake = self
        self.terminated = []

        class Box:
            def __init__(self, ident, tags):
                self.object_id, self.tags, self.exit = ident, tags, None

            def poll(self):
                return self.exit

            def terminate(self, wait=False):
                self.exit = 137
                fake.terminated.append(self.object_id)

            def tunnels(self):
                raise TimeoutError("tunnel never came up")

        class Chain:
            def __getattr__(self, _name):
                return lambda *a, **k: self

        class Sandbox:
            boxes: ClassVar[list] = []

            @staticmethod
            def create(*_args, tags, **_kwargs):
                cluster = next(iter(tags.values()))
                cluster_holder.append(cluster)
                gpu = Box("sb-gpu", {fleet_run.CLUSTER_TAG: cluster})  # allocated earlier
                control = Box("sb-control", tags)
                Sandbox.boxes = [gpu, control]
                return control

            @staticmethod
            def list(app_id, tags):
                return [b for b in Sandbox.boxes if b.tags == tags]

        self.Sandbox = Sandbox
        self.Image = SimpleNamespace(debian_slim=lambda: Chain())
        self.Secret = SimpleNamespace(from_dict=lambda d: d)
        self.App = SimpleNamespace(lookup=lambda *a, **k: SimpleNamespace(app_id="ap"))


def test_failure_still_sweeps_fleet_terminates_control_and_settles_registry(tmp_path, monkeypatch):
    monkeypatch.setenv("MODAL_TOKEN_ID", "ak-test")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "as-test")
    monkeypatch.setattr(fleet_run.time, "sleep", lambda _s: None)
    registry = write(tmp_path / "state.json", {"active_resources": [], "safe_to_handoff": True})
    clusters = []
    modal = FakeModal(clusters)
    args = SimpleNamespace(
        binary="b", host_cli="c", workdir_local=str(tmp_path), owner="claude-test"
    )
    plan = {
        "plan_sha256": "p",
        "spec": "apps/examples/echo.json",
        "phases": [],
        "gateway_queue_timeout_s": 600,
    }
    with pytest.raises(TimeoutError):
        fleet_run.campaign(modal, plan, args, "r" * 32, registry=registry)
    assert "sb-gpu" in modal.terminated and "sb-control" in modal.terminated
    state = json.loads(registry.read_text())
    assert state["active_resources"] == [] and state["safe_to_handoff"] is True


def test_run_refuses_before_claim_without_owner_or_credentials(tmp_path, monkeypatch):
    plan = {"x": 1}
    plan["plan_sha256"] = app_run.plan_digest(plan)
    path = write(tmp_path / "plan.json", plan)
    for key in ("MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET"):
        monkeypatch.delenv(key, raising=False)
    result = subprocess.run(
        [sys.executable, "-m", "infra.validation.fleet_run", "run", "--plan", str(path),
         "--owner", "o", "--output", str(tmp_path / "r.json")],
        cwd=fleet_run.ROOT, capture_output=True, text=True, check=False,
    )  # fmt: skip
    assert result.returncode != 0 and "nothing claimed" in result.stderr
    report = json.loads((tmp_path / "r.json").read_text())
    assert report["status"] == "fail"
    assert report["failure"] == {"step": "preflight", "error_type": "ValueError"}


@pytest.mark.parametrize(
    ("failed_step", "delete_fails"), [("prewarm", False), ("cache_check", False), ("prewarm", True)]
)
def test_run_persists_failed_cache_step_output_and_cleanup(
    inputs, tmp_path, monkeypatch, failed_step, delete_fails
):
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-modal-id")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-modal-secret")
    monkeypatch.setattr(fleet_run.time, "sleep", lambda _seconds: None)

    def unauthorized(url, **_kwargs):
        raise fleet_run.urllib.error.HTTPError(url, 401, "unauthorized", {}, None)

    monkeypatch.setattr(fleet_run.urllib.request, "urlopen", unauthorized)
    monkeypatch.setattr(fleet_run, "http", lambda *_a, **_k: {"key": "test-tenant-key"})
    monkeypatch.setattr(app_run, "claim", lambda *_a: "reservation-id")

    fake = FakeModal([])
    boxes, deleted = [], []

    def create(*_command, tags, **kwargs):
        tag, cluster = next(iter(tags.items()))
        name = tag.rsplit(".", 1)[-1]
        assert "gpu" not in kwargs
        box = SimpleNamespace(
            object_id=f"box-{name}",
            tags={tag: cluster},
            returncode=None,
            stdout=io.StringIO(f"stdout for {name}"),
            stderr=io.StringIO(f"stderr for {name}: test-modal-secret test-tenant-key"),
            tunnels=lambda: {p: SimpleNamespace(url=f"http://localhost:{p}") for p in (8090, 8080)},
        )
        box.wait = lambda **_kw: setattr(box, "returncode", int(name == failed_step))
        box.poll = lambda: box.returncode
        box.terminate = lambda **_kw: setattr(box, "returncode", 137)
        boxes.append(box)
        return box

    fake.Sandbox = SimpleNamespace(
        create=create,
        list=lambda app_id, tags: [box for box in boxes if box.tags == tags],
    )
    fake.Image.from_registry = lambda *_a: fake.Image.debian_slim()

    def delete_volume(name):
        if delete_fails:
            raise OSError("volume delete failed")
        deleted.append(name)

    fake.Volume = SimpleNamespace(
        from_name=lambda *_a, **_kw: object(),
        objects=SimpleNamespace(delete=delete_volume),
    )
    monkeypatch.setitem(sys.modules, "modal", fake)
    proposal = fleet_run.plan(inputs)
    proposal["cache"] = fleet_run.CACHE_PLAN
    proposal["plan_sha256"] = app_run.plan_digest(proposal)
    args = SimpleNamespace(
        **vars(inputs),
        owner="test-owner",
        output=str(tmp_path / "result.json"),
        authorization="test",
        budget_usd=1.5,
        workdir_local=str(tmp_path),
        plan=str(write(tmp_path / "plan.json", proposal)),
        registry=str(
            write(tmp_path / "state.json", {"active_resources": [], "safe_to_handoff": True})
        ),
    )
    with pytest.raises(RuntimeError, match=f"{failed_step} failed with exit 1"):
        fleet_run.run(args)
    raw = (tmp_path / "result.json").read_text()
    report = json.loads(raw)
    assert "test-modal-secret" not in raw and "test-tenant-key" not in raw
    assert report["failure"]["step"] == failed_step and report["status"] == "fail"
    assert report[failed_step]["exit"] == 1
    assert report[failed_step]["stdout"] == f"stdout for {failed_step}"
    assert report[failed_step]["stderr"] == f"stderr for {failed_step}: [REDACTED] [REDACTED]"
    assert report["cleanup_confirmed"] is not delete_fails
    assert report["cache_volume_deleted"] is not delete_fails
    assert bool(deleted) is not delete_fails
    assert report["phases"] == [] and "start_controller" not in report["steps"]
    active = json.loads((tmp_path / "state.json").read_text())["active_resources"]
    assert bool(active) is delete_fails
    if delete_fails:
        assert report["cleanup_errors"]["cache_volume"] == "OSError"


def test_local_step_retains_partial_stdout_and_stderr_on_timeout(monkeypatch):
    def timeout(command, **_kwargs):
        raise subprocess.TimeoutExpired(command, 2, output=b"started", stderr=b"still waiting")

    monkeypatch.setattr(fleet_run.subprocess, "run", timeout)
    record = {}
    with pytest.raises(subprocess.TimeoutExpired):
        fleet_run.run_local(["sema-app"], record, [], env={}, timeout=2)
    assert record == {"stdout": "started", "stderr": "still waiting"}
