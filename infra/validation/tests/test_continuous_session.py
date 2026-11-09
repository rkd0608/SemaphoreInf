"""Gate A tooling: one continuous native session on the patched frozen profile (CPU only)."""

import asyncio
import json
import subprocess
import sys
import sysconfig
from pathlib import Path
from types import SimpleNamespace

import modal
import pytest

from infra.validation import checkpoint, checkpoint_continuous, checkpoint_job

SOAK_PASS = {"pass": True, "native_release_confirmed": True, "engine_session_id": "duplex-x"}


def test_runs_and_limits_match_the_gate_a_plan():
    assert checkpoint_continuous.CONTINUOUS_SECONDS == {
        "continuous_fail_fast": 900,
        "continuous_hour": 3600,
    }
    assert checkpoint.HARDWARE_LIMITS["continuous_fail_fast"] == (240, 2100, 4.183333, 4.3)
    assert checkpoint.HARDWARE_LIMITS["continuous_hour"] == (240, 4800, 9.433333, 9.5)
    for scenario, seconds in checkpoint_continuous.CONTINUOUS_SECONDS.items():
        _cpu, gpu, _envelope, _cap = checkpoint.HARDWARE_LIMITS[scenario]
        # startup (600) + session + release/reuse/report (<=480) + exec margin (60) fit.
        assert 600 + seconds + checkpoint_job.CONTINUOUS_TAIL_S + 60 <= gpu
    assert checkpoint.CONTINUOUS_SCENARIOS == tuple(checkpoint_continuous.CONTINUOUS_SECONDS)


@pytest.mark.parametrize(
    "soak,reuse,status,reuse_status",
    [
        (SOAK_PASS, {"status": "pass"}, "pass", "pass"),
        (SOAK_PASS, {"status": "fail"}, "pass", "fail"),  # reuse never changes Gate A
        ({**SOAK_PASS, "native_release_confirmed": False}, None, "fail", "not_attempted"),
        ({**SOAK_PASS, "pass": False}, {"status": "pass"}, "fail", "pass"),
    ],
)
def test_gate_verdict_needs_the_session_and_release_only(soak, reuse, status, reuse_status):
    result = checkpoint_continuous.evaluate("continuous_hour", soak, reuse)
    assert result["status"] == status
    assert result["slot_reuse"]["status"] == reuse_status
    assert result["native_release_status"] == (
        "pass" if soak["native_release_confirmed"] else "unverified"
    )
    assert result["requested_s"] == 3600 and result["qualification_complete"] is False


@pytest.mark.parametrize(
    "probe,status",
    [
        ({"audio_bytes": 10, "native_release_confirmed": True, "errors": []}, "pass"),
        ({"audio_bytes": 0, "native_release_confirmed": True, "errors": []}, "fail"),
        ({"audio_bytes": 10, "native_release_confirmed": False, "errors": []}, "fail"),
        ({"audio_bytes": 10, "native_release_confirmed": True, "errors": ["x"]}, "fail"),
    ],
)
def test_slot_reuse_needs_real_output_and_its_own_release(probe, status):
    assert checkpoint_continuous.reuse_verdict(probe)["status"] == status


def test_progress_file_is_replaced_atomically_and_bounded(tmp_path):
    path = tmp_path / "progress.json"
    write = checkpoint_continuous.progress_writer(path)
    write({"elapsed_s": 60, "memory_samples": [{"elapsed_s": 5, "used_mib": 1}]})
    write({"elapsed_s": 120, "memory_samples": []})
    assert json.loads(path.read_text()) == {
        "elapsed_s": 120,
        "memory_samples": [],
        "progress_write_failures": 0,
    }
    assert [p.name for p in tmp_path.iterdir()] == ["progress.json"]
    with pytest.raises(ValueError, match="continuous_progress_too_large"):
        checkpoint_continuous.write_progress(
            path, {"blob": "x" * (checkpoint_continuous.PROGRESS_LIMIT_BYTES + 1)}
        )


def test_a_failed_progress_write_never_reaches_the_session(tmp_path):
    write = checkpoint_continuous.progress_writer(tmp_path / "missing" / "progress.json")
    write({"elapsed_s": 60})
    write({"blob": "x" * (checkpoint_continuous.PROGRESS_LIMIT_BYTES + 1)})
    assert write.failures["count"] == 2


def test_progress_lives_on_container_local_disk_not_the_volume():
    path = checkpoint_continuous.progress_file("a" * 32)
    assert path.parent == checkpoint_continuous.PROGRESS_DIR == Path("/tmp")
    assert checkpoint_job.progress_path("a" * 32) == path
    with pytest.raises(ValueError, match="invalid_checkpoint_run_id"):
        checkpoint_continuous.progress_file("../escape")


def test_window_reanchors_are_counted_from_the_engine_log():
    marker = checkpoint_continuous.REANCHOR_MARKER
    log = "\n".join(
        [
            "INFO start",
            f"(Stage0) INFO {marker} count=1 delta=4096",
            f"x {marker} count=2 delta=4096",
        ]
    )
    assert checkpoint_continuous.window_reanchors(log) == 2
    assert checkpoint_continuous.window_reanchors("nothing") == 0


def test_run_reuses_the_slot_only_after_release(monkeypatch, tmp_path):
    calls = []

    async def soak(url, pins, ref_audio, stimulus, seconds, *, progress):
        calls.append(("soak", seconds))
        progress({"elapsed_s": 60})
        return dict(SOAK_PASS)

    async def probe(url, pins, ref_audio, seconds, **kwargs):
        calls.append(("reuse", seconds))
        return {"audio_bytes": 5, "native_release_confirmed": True, "errors": []}

    monkeypatch.setattr(checkpoint_continuous, "continuous_soak", soak)
    monkeypatch.setattr(checkpoint_continuous, "session_probe", probe)
    path = tmp_path / "p.json"
    result = asyncio.run(
        checkpoint_continuous.run("ws://x", {}, b"r", b"s", "continuous_fail_fast", path)
    )
    assert calls == [("soak", 900), ("reuse", 90)]
    assert result["status"] == "pass" and result["slot_reuse"]["status"] == "pass"
    assert json.loads(path.read_text()) == {"elapsed_s": 60, "progress_write_failures": 0}

    async def unreleased(*args, **kwargs):
        return {**SOAK_PASS, "native_release_confirmed": False}

    calls.clear()
    monkeypatch.setattr(checkpoint_continuous, "continuous_soak", unreleased)
    result = asyncio.run(
        checkpoint_continuous.run("ws://x", {}, b"r", b"s", "continuous_hour", path)
    )
    assert calls == [] and result["slot_reuse"]["status"] == "not_attempted"


def test_unknown_duration_is_refused():
    with pytest.raises(ValueError, match="unknown_continuous_scenario"):
        checkpoint_continuous.seconds_for("continuous_forever")


def test_self_check_is_the_in_image_canary():
    assert checkpoint_continuous.self_check() == {"continuous_session_canary": True}


def test_soak_progress_callback_receives_partial_reports(monkeypatch):
    from infra.validation import probe as probe_module

    seen = []
    evidence = SimpleNamespace(audio_chunks=3, report=lambda elapsed: {"elapsed_s": elapsed})
    probe_module.emit_progress(evidence, 61.0, seen.append)
    assert seen == [{"elapsed_s": 61.0}]
    probe_module.emit_progress(evidence, 62.0, None)  # no callback: unchanged behaviour


def _launch(tmp_path, monkeypatch, scenario, prepare_canary, gpu_raises=False, rehearsal=False):
    seconds = checkpoint_continuous.CONTINUOUS_SECONDS[scenario]
    cpu_s, gpu_s, envelope, cap = checkpoint.HARDWARE_LIMITS[scenario]
    key = f"campaign_test_{scenario}_authorization"
    approval = {
        "standing_authorization": checkpoint.STANDING_CAMPAIGN,
        "manifest_sha256": "m",
        "profile_sha256": "p",
        "extension": "e",
        "cpu_limit_s": cpu_s,
        "gpu_limit_s": gpu_s,
        "maximum_attempts": 1,
        "additional_reserved_compute_cap_usd": cap,
        "prior_reserved_usd": 10.0,
        "require_native_release": True,
    }
    ledger = tmp_path / "budget.json"
    ledger.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": round(10 + envelope, 6),
                "entries": [{"id": "prior", "reserved_usd": 10.0, "gpu": True}],
                checkpoint.STANDING_CAMPAIGN: {},
                key: approval,
            }
        )
    )
    candidate = {
        "manifest_sha256": "m",
        "profile_sha256": "p",
        "extension": "e",
        "gpu": "H100",
        "scenario": scenario,
        "authorization_key": key,
        "require_native_release": True,
        "requested_session_s": seconds,
    }
    monkeypatch.setenv("MODAL_TOKEN_ID", "test")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *args: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *args, **kwargs: object())
    monkeypatch.setattr(modal.Volume, "from_name", lambda *args, **kwargs: object())
    monkeypatch.setattr(
        modal.Image,
        "from_registry",
        lambda *args: SimpleNamespace(run_commands=lambda *args: object()),
    )
    order, created = [], []

    def create(*args, **kwargs):
        created.append(kwargs)

        def exec_(*command, **kw):
            order.append(("exec", command[0]))
            progress = json.dumps({"elapsed_s": 1200, "audio_chunks": 400})
            return SimpleNamespace(stdout=SimpleNamespace(read=lambda: progress), wait=lambda: 0)

        return SimpleNamespace(
            object_id=f"sb-{len(created)}",
            poll=lambda: order.append("poll") or None,
            exec=exec_,
            terminate=lambda **kw: order.append("terminate"),
        )

    def execute(sandbox, phase, run_id, **kwargs):
        if phase == "gpu" and gpu_raises:
            raise ConnectionError("stream lost")
        canary = dict.fromkeys(
            (
                "native_request_list_shape_canary",
                "native_ordered_close_handoff_canary",
                "native_release_census_report_canary",
                "native_release_source_identity_canary",
            ),
            True,
        )
        canary["native_settlement_canary"] = False
        canary["continuous_session_canary"] = prepare_canary
        return {"phase": phase, "status": "pass", "instrumentation_canary": canary}

    monkeypatch.setattr(modal.Sandbox, "create", create)
    monkeypatch.setattr(checkpoint, "upload", lambda *args: None)
    monkeypatch.setattr(checkpoint, "execute", execute)
    report = checkpoint.launch(
        b"",
        candidate,
        ledger,
        round(10 + envelope, 6),
        tmp_path / "result.json",
        cpu_rehearsal=rehearsal,
    )
    return report, order, created


@pytest.mark.parametrize("scenario", ["continuous_fail_fast", "continuous_hour"])
def test_launch_sizes_lifetimes_and_needs_only_the_continuous_canary(
    tmp_path, monkeypatch, scenario
):
    report, order, created = _launch(tmp_path, monkeypatch, scenario, prepare_canary=True)
    assert report["status"] == "pass"
    assert [c["timeout"] for c in created] == list(checkpoint.HARDWARE_LIMITS[scenario][:2])
    assert [c["env"]["SEMA_CHECKPOINT_SCENARIO"] for c in created] == [scenario] * 2
    # Provider status is captured before each cleanup.
    assert order == ["poll", "terminate", "poll", "terminate"]
    assert all("pre_cleanup_exit_code" in p for p in report["phases"])


def test_launch_refuses_gpu_without_the_continuous_canary(tmp_path, monkeypatch):
    report, _order, created = _launch(
        tmp_path, monkeypatch, "continuous_fail_fast", prepare_canary=False
    )
    assert report["status"] == "fail" and len(created) == 1
    assert report["phases"][0]["error"] == "checkpoint_exact_image_continuous_canary_required"


def test_broken_stream_keeps_the_last_progress_before_cleanup(tmp_path, monkeypatch):
    report, order, _created = _launch(
        tmp_path, monkeypatch, "continuous_hour", prepare_canary=True, gpu_raises=True
    )
    gpu = report["phases"][1]
    assert gpu["status"] == "fail" and gpu["error_type"] == "ConnectionError"
    assert gpu["last_progress"] == {"elapsed_s": 1200, "audio_chunks": 400}
    assert order[-3:] == [("exec", "cat"), "poll", "terminate"]


def test_plan_requires_mandatory_release_for_continuous_runs(monkeypatch, tmp_path, capsys):
    monkeypatch.setattr(
        checkpoint, "plan", lambda *args: (b"", {"prior_reserved_usd": 1.0, "gpu": "H100"})
    )
    ledger = tmp_path / "b.json"
    ledger.write_text(json.dumps({"approved_compute_allowance_usd": 20}))
    base = ["checkpoint", "--source", str(tmp_path), "--budget-ledger", str(ledger)]
    monkeypatch.setattr("sys.argv", [*base, "--continuous-hour"])
    with pytest.raises(SystemExit):
        checkpoint.main()
    monkeypatch.setattr(
        "sys.argv",
        [
            *base,
            "--continuous-hour",
            "--require-native-release",
            "--settlement-authorization",
            "campaign_x_authorization",
            "--budget-usd",
            "11",
        ],
    )
    checkpoint.main()
    plan = json.loads(capsys.readouterr().out)
    assert plan["scenario"] == "continuous_hour" and plan["requested_session_s"] == 3600
    assert plan["gpu_timeout_s"] == 4800 and plan["additional_compute_envelope_usd"] == 9.433333
    assert plan["cumulative_reserved_usd"] == 10.433333 and plan["within_requested_ceiling"]


def test_every_validation_module_the_job_imports_is_uploaded():
    """R1 failed before GPU: checkpoint_continuous.py was imported by the job but not uploaded."""
    import ast

    folder = checkpoint.ROOT / "infra/validation"
    shipped = {name for name in checkpoint.HARNESS if name.endswith(".py")}
    pending, seen = ["checkpoint_job.py"], set()
    while pending:
        name = pending.pop()
        if name in seen:
            continue
        seen.add(name)
        for node in ast.walk(ast.parse((folder / name).read_text())):
            modules = []
            if isinstance(node, ast.ImportFrom) and node.module:
                modules.append(node.module)
                if node.module == "infra.validation":
                    modules += [f"infra.validation.{alias.name}" for alias in node.names]
            elif isinstance(node, ast.Import):
                modules += [alias.name for alias in node.names]
            for module in modules:
                if module.startswith("infra.validation."):
                    pending.append(module.split(".")[2] + ".py")
    missing = sorted(seen - shipped)
    assert missing == []
    assert "checkpoint_continuous.py" in seen


def test_plan_budget_flags_round_like_the_reservation(monkeypatch, tmp_path, capsys):
    """132.86 + 4.183333 exceeds 137.043333 in floating point; the plan must not say so."""
    monkeypatch.setattr(
        checkpoint, "plan", lambda *args: (b"", {"prior_reserved_usd": 132.86, "gpu": "H100"})
    )
    ledger = tmp_path / "b.json"
    ledger.write_text(json.dumps({"approved_compute_allowance_usd": 137.043333}))
    monkeypatch.setattr(
        "sys.argv",
        [
            "checkpoint",
            "--source",
            str(tmp_path),
            "--budget-ledger",
            str(ledger),
            "--continuous-fail-fast",
            "--require-native-release",
            "--settlement-authorization",
            "campaign_x_authorization",
            "--budget-usd",
            "137.043333",
        ],
    )
    checkpoint.main()
    plan = json.loads(capsys.readouterr().out)
    assert plan["within_recorded_approval"] is True and plan["within_requested_ceiling"] is True


def test_canary_failure_drops_periodic_dumps_and_keeps_the_cause():
    dump = "\n".join(
        ["Timeout (0:00:25)!", "Thread 0x0001 (most recent call first):"]
        + ['  File "/usr/lib/vllm/config.py", line 17 in <module>'] * 400
    )
    cause = (
        'Traceback (most recent call last):\n  File "<string>", line 1, in <module>\nAssertionError'
    )
    text = checkpoint_job.canary_failure(1, dump + "\n" + cause + "\n" + dump)
    assert text.startswith("rc=1:periodic_dumps=2:")
    assert text.endswith("AssertionError") and "vllm/config.py" not in text
    assert '  File "<string>", line 1, in <module>' in text  # real tracebacks keep their frames


def test_continuous_canary_reads_the_installed_file_instead_of_importing(monkeypatch):
    import types
    from unittest import mock

    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "continuous_hour")
    monkeypatch.setenv("SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE", "1")
    captured = {}

    def fake(command, **kwargs):
        captured["script"] = command[-1]
        return types.SimpleNamespace(returncode=0, stderr="")

    with mock.patch.object(checkpoint_job.subprocess, "run", fake):
        checkpoint_job.instrumentation_canary()
    script = captured["script"]
    compile(script, "<canary>", "exec")
    assert "duplex/window_kv.py').read_text()" in script
    assert "import window_kv" not in script and "duplex import" not in script


def _import_like_the_image(roots: list[str]) -> subprocess.CompletedProcess:
    """Third-party packages on the path, ours only where PYTHONPATH puts them (no .pth files).

    The local venv installs our packages in editable mode, which hid the R1b canary failure.
    """
    site = sysconfig.get_paths()["purelib"]
    code = (
        "import sys; sys.path[:] = sys.argv[1].split(':') + [sys.argv[2]] + "
        "[p for p in sys.path if 'site-packages' not in p]; "
        "import infra.validation.checkpoint_continuous"
    )
    return subprocess.run(
        [sys.executable, "-S", "-c", code, ":".join(roots), site],
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )


def test_the_canary_subprocess_can_import_the_gate_a_module_in_the_image():
    root_only = _import_like_the_image([str(checkpoint_job.ROOT)])
    assert root_only.returncode != 0 and "No module named 'semaphore'" in root_only.stderr
    assert _import_like_the_image(list(checkpoint_job.SOURCE_PATHS)).returncode == 0


def test_canary_subprocess_gets_the_bundle_source_paths(monkeypatch):
    import types
    from unittest import mock

    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "continuous_hour")
    monkeypatch.setenv("SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE", "1")
    seen = {}

    def fake(command, **kwargs):
        seen["path"] = kwargs["env"]["PYTHONPATH"]
        return types.SimpleNamespace(returncode=0, stderr="")

    with mock.patch.object(checkpoint_job.subprocess, "run", fake):
        checkpoint_job.instrumentation_canary()
    assert seen["path"].split(":") == list(checkpoint_job.SOURCE_PATHS)


def test_rehearsal_full_fail_fast_run_through_the_real_session_loop(monkeypatch, tmp_path):
    """900 simulated seconds of the real continuous_soak, progress, release, then slot reuse."""
    import functools

    from infra.validation import probe
    from infra.validation.tests.test_qualification import Clock, StreamingWire

    clock = Clock()
    wire = StreamingWire(clock)
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [{"memory_used_mib": 54000}])
    monkeypatch.setattr(
        checkpoint_continuous,
        "continuous_soak",
        functools.partial(probe.continuous_soak, clock=clock),
    )
    snapshots = []
    real_write = checkpoint_continuous.write_progress

    def recording(path, report):
        snapshots.append(report["elapsed_s"])
        real_write(path, report)

    monkeypatch.setattr(checkpoint_continuous, "write_progress", recording)

    async def reuse(url, pins, ref_audio, seconds, **kwargs):
        assert wire.closed  # the first session was released before the slot is reused
        return {"audio_bytes": 9, "native_release_confirmed": True, "errors": []}

    monkeypatch.setattr(checkpoint_continuous, "session_probe", reuse)
    path = tmp_path / "progress.json"
    result = asyncio.run(
        checkpoint_continuous.run(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            bytes(32000),
            "continuous_fail_fast",
            path,
        )
    )
    soak = result["soak"]
    assert result["status"] == "pass" and result["slot_reuse"]["status"] == "pass"
    assert soak["elapsed_s"] >= 900 and wire.open_count == 1
    assert soak["native_release_confirmed"] is True and soak["errors"] == []
    assert soak["input_chunks"] >= 900 and soak["max_input_gap_s"] <= 2.5
    assert len(soak["memory_samples"]) >= 90
    # Progress was written about once a minute and the file holds the latest partial report.
    assert len(snapshots) >= 14 and snapshots == sorted(snapshots)
    latest = json.loads(path.read_text())
    assert latest["elapsed_s"] == snapshots[-1] and latest["progress_write_failures"] == 0
    assert latest["engine_session_id"] == soak["engine_session_id"]


def test_cpu_rehearsal_runs_only_the_prepare_phase_and_never_a_gpu(tmp_path, monkeypatch):
    report, order, created = _launch(
        tmp_path, monkeypatch, "continuous_hour", prepare_canary=True, rehearsal=True
    )
    assert report["status"] == "pass" and report["gpu_allocated"] is False
    assert [c["gpu"] for c in created] == [None] and order == ["poll", "terminate"]
    ledger = json.loads((tmp_path / "budget.json").read_text())
    assert ledger["entries"][-1]["reserved_usd"] == checkpoint.CPU_REHEARSAL_ENVELOPE == 0.1
    assert ledger["entries"][-1]["gpu"] is False
    # The GPU claim is untouched, so the real run can still use it.
    assert "claimed_by" not in ledger["campaign_test_continuous_hour_authorization"]


def test_cpu_rehearsal_still_requires_the_installed_canaries(tmp_path, monkeypatch):
    report, _order, created = _launch(
        tmp_path, monkeypatch, "continuous_fail_fast", prepare_canary=False, rehearsal=True
    )
    assert report["status"] == "fail" and len(created) == 1
    assert report["phases"][0]["error"] == "checkpoint_exact_image_continuous_canary_required"
