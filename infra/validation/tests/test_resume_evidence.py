"""Prevent delivery ACKs, saved frontiers and stale audio from qualifying resident continuation."""

import asyncio
import base64
import hashlib
import importlib.util
import json
import subprocess
import sys
from pathlib import Path
from types import ModuleType, SimpleNamespace
from unittest.mock import AsyncMock, Mock
from uuid import UUID

import pytest

from infra.validation.checkpoint_hooks import install_manager, live_progress
from infra.validation.resume_evidence import SimulatedPlayback, require_native_advance


def observation(input_seq=8, output_seq=35):
    return {
        "ok": True,
        "barrier": {
            "frontier": {"input_seq": 8, "accepted_model_output_seq": 35},
            "validation_live_progress": {
                "status": "observed",
                "session_id": "native",
                "native_lease_generation": 1,
                "phase": "running",
                "frontier": {
                    "input_seq": input_seq,
                    "input_turn_seq": 2,
                    "turn_epoch": 1,
                    "accepted_model_output_seq": output_seq,
                },
            },
        },
    }


@pytest.mark.parametrize(
    "fault", [None, "no_input", "no_output", "replaced", "reset_epoch", "saved_only"]
)
def test_continuation_requires_live_same_session_input_and_output_progress(fault):
    before, after = observation(), observation(14, 50)
    live = after["barrier"]["validation_live_progress"]
    if fault == "no_input":
        live["frontier"]["input_seq"] = 8
    elif fault == "no_output":
        live["frontier"]["accepted_model_output_seq"] = 35
    elif fault == "replaced":
        live["native_lease_generation"] = 2
    elif fault == "reset_epoch":
        live["frontier"]["turn_epoch"] = 2
    elif fault == "saved_only":
        del after["barrier"]["validation_live_progress"]
    if fault:
        with pytest.raises(RuntimeError, match="checkpoint_live"):
            require_native_advance(before, after, "native")
    else:
        # Unchanged archived pause snapshots are fine; only live observations count.
        assert before["barrier"]["frontier"] == after["barrier"]["frontier"]
        assert require_native_advance(before, after, "native")["status"] == "pass"


def audio(raw=b"\x01\x00\x02\x00", duration=20):
    return {"delta": base64.b64encode(raw).decode(), "metadata": {"audio_duration_ms": duration}}


@pytest.mark.parametrize("turn_seq", [1, 2, 3])
def test_per_turn_counter_may_reset_without_losing_monotonic_session_progress(turn_seq):
    before, after = observation(), observation(14, 50)
    after["barrier"]["validation_live_progress"]["frontier"]["input_turn_seq"] = turn_seq
    assert require_native_advance(before, after, "native")["status"] == "pass"


def test_simulated_playback_requires_separate_confirmation_and_real_audio():
    player, sidecar = SimulatedPlayback(), SimpleNamespace(acknowledge_playback=AsyncMock())
    assert asyncio.run(player.consume(sidecar, "new", audio())) == 4
    sidecar.acknowledge_playback.assert_awaited_once_with(
        response_id="new", played_ms=20, truncate=False
    )
    # Sending an ACK or consuming a journal event is not confirmation by the engine.
    assert not player.complete({"new"})
    player.observe({"response_id": "old", "played_ms": 20, "committed_ms": 20})
    assert not player.complete({"new"})
    player.observe({"response_id": "new", "played_ms": 20, "committed_ms": 20, "truncate": False})
    assert player.complete({"new"})
    assert not player.complete({"new", "another"})


@pytest.mark.parametrize(
    "fault", ["odd_pcm", "silence", "future_ack", "truncated_ack", "regression"]
)
def test_malformed_audio_or_unheard_audio_cannot_prove_playback(fault):
    player, sidecar = SimulatedPlayback(), SimpleNamespace(acknowledge_playback=AsyncMock())
    if fault == "odd_pcm":
        with pytest.raises(RuntimeError, match="invalid_fresh_audio"):
            asyncio.run(player.consume(sidecar, "new", audio(b"x")))
        sidecar.acknowledge_playback.assert_not_awaited()
        return
    asyncio.run(player.consume(sidecar, "new", audio(b"\0\0" if fault == "silence" else b"\1\0")))
    if fault == "regression":
        with pytest.raises(RuntimeError, match="invalid_fresh_audio"):
            asyncio.run(player.consume(sidecar, "new", audio(duration=10)))
        return
    duration = 21 if fault == "future_ack" else 20
    payload = {
        "response_id": "new",
        "played_ms": duration,
        "committed_ms": duration,
        "truncate": fault == "truncated_ack",
    }
    if fault in {"future_ack", "truncated_ack"}:
        with pytest.raises(RuntimeError, match="confirmation_mismatch"):
            player.observe(payload)
    else:
        player.observe(payload)
        assert not player.complete({"new"})


def native_runner(barrier):
    return SimpleNamespace(
        state_barrier=barrier,
        _pending_input_appends=0,
        _mailbox=asyncio.Queue(),
        tasks=SimpleNamespace(append_tasks=[]),
        session=SimpleNamespace(
            session_id="native",
            lease_generation=1,
            active_response_id=None,
            playback=SimpleNamespace(sent_ms=20, committed_ms=0),
        ),
    )


def test_real_native_barrier_snapshot_stays_archived_after_resume():
    path = Path("/tmp/semaphore-engine-v032-review/vllm_omni/engine/duplex/session/quiesce.py")
    if not path.exists():
        pytest.skip("prepared pinned source required for whole-module native barrier replay")
    manifest = json.loads(Path("engine/manifest.json").read_text())
    entry = next(f for f in manifest["files"] if f["path"].endswith("session/quiesce.py"))
    assert hashlib.sha256(path.read_bytes()).hexdigest() == entry["patched_sha256"]
    spec = importlib.util.spec_from_file_location("native_barrier_replay", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)  # Whole real module; no AST-selected replacement.
    frontier = {
        "input_seq": 8,
        "input_turn_seq": 2,
        "turn_epoch": 1,
        "accepted_model_output_seq": 35,
    }
    barrier = module.DedicatedTurnBarrier(
        assert_idle=lambda: None,
        confirm_native_lease=lambda generation: None,
        pause_stages=AsyncMock(),
        resume_stages=AsyncMock(),
        watermark=lambda: frontier.copy(),
    )

    async def replay():
        await barrier.quiesce(
            operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
        )
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)

    asyncio.run(replay())
    frontier.update(input_seq=14, input_turn_seq=3, accepted_model_output_seq=50)
    assert barrier.result()["frontier"]["input_seq"] == 8
    assert live_progress(native_runner(barrier))["frontier"]["input_seq"] == 14
    assert barrier.result()["frontier"]["accepted_model_output_seq"] == 35


@pytest.mark.parametrize("lease_valid", [False, True])
def test_query_instrumentation_is_observational_and_never_changes_saved_boundary(lease_valid):
    archived = {"phase": "running", "frontier": {"input_seq": 8}}
    runner = native_runner(
        SimpleNamespace(
            generation=1,
            phase="running",
            watermark=lambda: {
                "input_seq": 14,
                "input_turn_seq": 3,
                "turn_epoch": 1,
                "accepted_model_output_seq": 50,
            },
        )
    )

    class Manager:
        _require_runner = Mock(return_value=runner)
        _check_native_state_lease = Mock(side_effect=None if lease_valid else RuntimeError("stale"))
        _put_result = AsyncMock()

    original = Manager._put_result
    install_manager(Manager)
    message = SimpleNamespace(session_id="native", expected_lease_generation=1)
    asyncio.run(
        Manager()._put_result(
            message,
            operation="query_state",
            ok=True,
            session=runner.session,
            state_barrier=archived,
        )
    )
    delivered = original.await_args.kwargs["state_barrier"]
    assert "validation_live_progress" not in archived
    assert delivered["frontier"] == {"input_seq": 8}
    observed = delivered["validation_live_progress"]
    assert observed["status"] == ("observed" if lease_valid else "unavailable")
    if lease_valid:
        assert observed["frontier"]["input_seq"] == 14 and observed["playback_pending_ms"] == 20


@pytest.mark.parametrize(
    "fault", [None, "control_fail", "memory_not_retired", "treatment_exception"]
)
def test_paired_run_never_starts_treatment_after_failed_or_unclean_control(
    monkeypatch, tmp_path, fault
):
    from infra.validation import checkpoint_job

    monkeypatch.setattr(checkpoint_job, "CACHE", tmp_path)
    identity = "a" * 32
    (tmp_path / f"checkpoint-{identity}-prepared.json").write_bytes(b"prepared source evidence")
    calls = []

    def exercise(run_id, attestation, **kwargs):
        calls.append(kwargs)
        assert (
            tmp_path / f"checkpoint-{run_id}-prepared.json"
        ).read_bytes() == b"prepared source evidence"
        assert run_id != identity and len(run_id) == 32
        if fault == "treatment_exception" and kwargs["scenario"] == "resident_baseline":
            raise RuntimeError("second process failed before readiness")
        return {
            "status": "fail" if fault == "control_fail" else "pass",
            "engine_stopped": True,
            "hardware_before": [{"uuid": "same-gpu", "memory_used_mib": 4}],
            "hardware_after": [
                {"uuid": "same-gpu", "memory_used_mib": 8 if fault == "memory_not_retired" else 4}
            ],
        }

    monkeypatch.setattr(checkpoint_job, "gpu", exercise)
    result = checkpoint_job.resident_comparison(identity, {})
    assert result["status"] == ("pass" if fault is None else "fail")
    assert len(calls) == (1 if fault in {"control_fail", "memory_not_retired"} else 2)
    assert calls[0]["scenario"] == "resident_control"
    assert all(c["startup_timeout_s"] == 300 and c["probe_timeout_s"] == 220 for c in calls)
    if fault == "treatment_exception":
        assert result["arms"][0]["status"] == "pass" and result["arms"][1]["status"] == "fail"
    assert result["qualification_complete"] is False


def test_instrumentation_import_timeout_retains_stack_without_retry(monkeypatch):
    from infra.validation import checkpoint_job

    calls = []

    def timeout(command, **kwargs):
        calls.append(command)
        assert "dump_traceback_later(25" in command[-1] and kwargs["timeout"] == 90
        raise subprocess.TimeoutExpired(command, 90, stderr=b"captured import stack")

    monkeypatch.setattr(checkpoint_job.subprocess, "run", timeout)
    with pytest.raises(RuntimeError, match="instrumentation_timeout:captured import stack"):
        checkpoint_job.instrumentation_canary()
    assert len(calls) == 1


@pytest.mark.parametrize(
    "fault", [None, "gpu_started", "unconfirmed_cleanup", "changed_engine", "over_budget"]
)
def test_cpu_continuation_keeps_old_envelope_and_cannot_claim_gpu_twice(tmp_path, fault):
    from infra.validation import checkpoint

    ledger, report = tmp_path / "ledger.json", tmp_path / "failed.json"
    ledger.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": 4,
                "entries": [
                    {"id": "original", "gpu": True, "reserved_usd": round(checkpoint.ENVELOPE, 6)}
                ],
            }
        )
    )
    candidate = {
        "manifest_sha256": "same",
        "profile_sha256": "same",
        "scenario": "resident_comparison",
    }
    previous = {
        **candidate,
        "status": "fail",
        "reservation_id": "original",
        "phases": [
            {
                "phase": "prepare",
                "status": "fail",
                "sandbox_terminated": True,
                "error": "checkpoint_native_instrumentation_timeout:trace",
            }
        ],
    }
    if fault == "gpu_started":
        previous["phases"].append({"phase": "gpu", "status": "fail"})
    elif fault == "unconfirmed_cleanup":
        previous["phases"][0]["sandbox_terminated"] = False
    elif fault == "changed_engine":
        candidate["manifest_sha256"] = "different"
    report.write_text(json.dumps(previous))
    ceiling = 2.9 if fault == "over_budget" else 4
    if fault:
        with pytest.raises(ValueError):
            checkpoint.reserve_cpu_continuation(ledger, ceiling, report, candidate)
        assert len(json.loads(ledger.read_text())["entries"]) == 1
    else:
        original, cpu, _ = checkpoint.reserve_cpu_continuation(ledger, ceiling, report, candidate)
        state = json.loads(ledger.read_text())
        assert original == "original" and state["entries"][0]["reserved_usd"] == round(
            checkpoint.ENVELOPE, 6
        )
        assert state["entries"][1]["id"] == cpu and state["entries"][1]["reserved_usd"] == 0.125
        with pytest.raises(ValueError, match="not_available"):
            checkpoint.reserve_cpu_continuation(ledger, ceiling, report, candidate)
        assert len(json.loads(ledger.read_text())["entries"]) == 2


@pytest.mark.parametrize("fault", [None, "cuda_count", "wrong_uuid", "extra_rows"])
def test_hardware_monitoring_binds_to_cuda_uuid_without_selecting_an_unassigned_gpu(
    monkeypatch, fault
):
    import sys

    from infra.validation import probe

    identity = UUID("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
    cuda = SimpleNamespace(
        device_count=lambda: 2 if fault == "cuda_count" else 1,
        get_device_properties=lambda index: SimpleNamespace(
            uuid=SimpleNamespace(bytes=list(identity.bytes)),
            name="NVIDIA H100",
            total_memory=80 * 1024**3,
        ),
    )
    monkeypatch.setitem(sys.modules, "torch", SimpleNamespace(cuda=cuda))
    commands = []

    def monitor(command, **kwargs):
        commands.append(command)
        assert "--id=GPU-" + str(identity) in command
        target = str(identity) if fault != "wrong_uuid" else "11111111-2222-3333-4444-555555555555"
        line = f"NVIDIA H100, GPU-{target}, 81559, 4, 0\n"
        return SimpleNamespace(stdout=line * (2 if fault == "extra_rows" else 1))

    monkeypatch.setattr(probe.subprocess, "run", monitor)
    if fault:
        with pytest.raises(RuntimeError, match="gpu_"):
            probe.gpu_sample()
    else:
        sample = probe.gpu_sample()[0]
        assert sample["cuda_uuid_verified"] and sample["uuid"] == "GPU-" + str(identity)
    if fault == "cuda_count":
        assert not commands


@pytest.mark.parametrize(
    "fault", [None, "long_lifetime", "started_model", "changed_report", "unclean"]
)
def test_pre_model_hardware_replacement_requires_bounded_lifetime_and_one_claim(tmp_path, fault):
    from infra.validation import checkpoint

    ledger, report, proof = [
        tmp_path / name for name in ("ledger.json", "failed.json", "proof.json")
    ]
    ledger.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": 4,
                "entries": [
                    {
                        "id": "original",
                        "gpu": True,
                        "reserved_usd": round(checkpoint.ENVELOPE, 6),
                        "gpu_continuation_claimed_by": "earlier-cpu-only",
                    }
                ],
            }
        )
    )
    candidate = {
        "manifest_sha256": "same",
        "profile_sha256": "same",
        "scenario": "resident_comparison",
    }
    previous = {
        **candidate,
        "reservation_id": "original",
        "status": "fail",
        "phases": [
            {"phase": "prepare", "status": "pass", "sandbox_terminated": True},
            {
                "phase": "gpu",
                "status": "fail",
                "sandbox_terminated": fault != "unclean",
                "arms": [
                    {
                        "error_type": "ValueError",
                        "error": "checkpoint_hardware_mismatch",
                    }
                ],
            },
        ],
    }
    if fault == "started_model":
        previous["phases"][-1]["arms"][0]["startup_s"] = 1
    report.write_text(json.dumps(previous))
    proof.write_text(
        json.dumps(
            {
                "report_sha256": "different"
                if fault == "changed_report"
                else checkpoint.digest(report.read_bytes()),
                "conservative_gpu_seconds": 200,
                "birthtime": 100,
                "mtime": 301 if fault == "long_lifetime" else 114,
            }
        )
    )
    if fault:
        with pytest.raises(ValueError, match="hardware_replacement"):
            checkpoint.reserve_cpu_continuation(ledger, 4, report, candidate, lifetime_proof=proof)
    else:
        checkpoint.reserve_cpu_continuation(ledger, 4, report, candidate, lifetime_proof=proof)
        with pytest.raises(ValueError, match="not_available"):
            checkpoint.reserve_cpu_continuation(ledger, 4, report, candidate, lifetime_proof=proof)
        assert len(json.loads(ledger.read_text())["entries"]) == 2


def test_actual_native_serialized_playback_event_reaches_the_confirmed_frontier(monkeypatch):
    source = Path("/tmp/semaphore-engine-v032-review")
    if not source.exists():
        pytest.skip("prepared pinned source required for whole native wire modules")
    manifest = json.loads(Path("engine/manifest.json").read_text())
    base = manifest["base_commit"]
    # Isolate package initialization only; load every native protocol module whole.
    for name in (
        "vllm_omni",
        "vllm_omni.protocol",
        "vllm_omni.protocol.realtime",
        "vllm_omni.protocol.duplex",
    ):
        package = ModuleType(name)
        package.__path__ = [str(source / name.replace(".", "/"))]
        monkeypatch.setitem(sys.modules, name, package)
    for suffix in ("realtime.errors", "realtime.events", "duplex.errors", "duplex.events"):
        name = "vllm_omni.protocol." + suffix
        relative = name.replace(".", "/") + ".py"
        entry = next((f for f in manifest["files"] if f["path"] == relative), None)
        if entry:
            assert (
                hashlib.sha256((source / relative).read_bytes()).hexdigest()
                == entry["patched_sha256"]
            )
        else:
            data = subprocess.run(
                ["git", "-C", str(source), "show", base + ":" + relative],
                check=True,
                capture_output=True,
            ).stdout
            assert data == (source / relative).read_bytes()
        spec = importlib.util.spec_from_file_location(name, source / relative)
        module = importlib.util.module_from_spec(spec)
        monkeypatch.setitem(sys.modules, name, module)
        spec.loader.exec_module(module)
        parent, attribute = name.rsplit(".", 1)
        monkeypatch.setattr(sys.modules[parent], attribute, module, raising=False)
    wire_type = sys.modules["vllm_omni.protocol.duplex.events"].PlaybackAcknowledged
    wire = wire_type(
        details={
            "type": "playback.acknowledged",
            "item_id": "item_native",
            "played_ms": 20,
            "committed_ms": 20,
            "truncate": False,
        }
    ).to_realtime()
    assert "event" in wire and "item_id" not in wire
    player = SimulatedPlayback()
    player.sent["native"] = 20
    player.nonzero_audio = True
    player.observe(wire)
    assert player.complete({"native"})
