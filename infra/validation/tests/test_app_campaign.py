"""No-cloud tests for app authorization, provider ownership and native voice evidence."""

import asyncio
import base64
import copy
import io
import json
import math
import struct
from types import SimpleNamespace

import pytest

from infra.validation import app_job, app_plan, app_run, native_voice


def candidate(tmp_path):
    """Use real local input hashes with an inert executable for fake-provider tests."""
    plan = json.loads(
        (app_run.ROOT / "docs/verification/qwen-app-proof-plan-20261108b.json").read_text()
    )
    plan["sources"] = {name: app_plan.sha(app_run.ROOT / name) for name in app_plan.SOURCES}
    plan["implementation_ready"] = True
    binary = tmp_path / "binary"
    binary.write_bytes(b"inert-fake-provider-binary")
    plan["binary_sha256"] = app_plan.sha(binary)
    plan["budget"]["prior_reserved_usd"] = 100.0
    return plan, binary


def ledger_for(tmp_path, plan):
    """Make a private, explicit single-use test authorization."""
    ledger = tmp_path / "budget.json"
    key = "campaign_app_voice_authorization"
    ledger.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": 130.0,
                "entries": [{"id": "previous", "reserved_usd": 100.0}],
                app_run.STANDING: {},
                key: {
                    "standing_authorization": app_run.STANDING,
                    "maximum_attempts": 1,
                    "no_retries": True,
                    "user_instruction": "test-only fake provider",
                    "plan_sha256": app_run.plan_digest(plan),
                    "prior_reserved_usd": 100.0,
                    "additional_reserved_compute_cap_usd": 22.0,
                },
            }
        )
    )
    return ledger, key


def test_claim_is_plan_pinned_single_use_and_does_not_raise_allowance(tmp_path):
    """A changed workload or allowance ceiling cannot consume an old approval."""
    plan, binary = candidate(tmp_path)
    app_run.validate(plan, binary)
    ledger, key = ledger_for(tmp_path, plan)
    previous = ledger.read_bytes()
    altered = copy.deepcopy(plan)
    altered["probe_sha256"] = "0" * 64
    for proposal, ceiling in ((altered, 125.0), (plan, 131.0), (plan, float("nan"))):
        with pytest.raises(ValueError):
            app_run.claim(ledger, key, proposal, ceiling)
        assert ledger.read_bytes() == previous
    identity = app_run.claim(ledger, key, plan, 125.0)
    state = json.loads(ledger.read_text())
    assert state["approved_compute_allowance_usd"] == 130.0
    assert state[key]["claimed_by"] == identity
    assert state["entries"][-1]["plan_sha256"] == app_run.plan_digest(plan)
    with pytest.raises(ValueError):
        app_run.claim(ledger, key, plan, 125.0)
    stale = copy.deepcopy(plan)
    stale["sources"]["infra/validation/app_job.py"] = "bad"
    with pytest.raises(ValueError, match="stale_source"):
        app_run.validate(stale, binary)


class FakeSandbox:
    """Owned in-memory provider object; never executes a process."""

    def __init__(self, phase, events, *, term_fail=False):
        """Keep lifecycle evidence in call order."""
        self.object_id = "fake-" + phase
        self.phase, self.events, self.term_fail = phase, events, term_fail

    def poll(self):
        """Record pre-cleanup inspection."""
        self.events.append(("poll", self.phase))
        return None

    def terminate(self, *, wait):
        """Return a terminal receipt, or inject uncertain cleanup."""
        assert wait
        self.events.append(("terminate", self.phase))
        if self.term_fail:
            raise OSError("fake cleanup transport failure")
        return 137


def fake_provider(
    monkeypatch,
    registry,
    *,
    fail_prepare=False,
    create_error=False,
    reconcile=False,
    term_fail=False,
):
    """Inject provider behavior and assert intent registration precedes creation."""
    events = []
    owned = {}

    def create(*args, **kwargs):
        phase = kwargs["tags"]["sema_phase"]
        state = json.loads(registry.read_text())
        assert not state["safe_to_handoff"]
        assert any(row["phase"] == phase for row in state["active_resources"])
        assert kwargs["runtime"] == "gvisor"
        assert kwargs["gpu"] == ("H100!:2" if phase == "gpu" else None)
        assert "MODAL_TOKEN_SECRET" not in kwargs["env"]
        assert kwargs["env"]["HF_HUB_CACHE"] == "/cache/hf"
        events.append(("create", phase))
        owned[phase] = FakeSandbox(phase, events, term_fail=term_fail)
        if create_error:
            raise TimeoutError("ambiguous fake creation")
        return owned[phase]

    def listing(**kwargs):
        phase = kwargs["tags"]["sema_phase"]
        events.append(("list", phase))
        return [owned[phase]] if reconcile else []

    def execute(sandbox, phase, run_id, plan):
        events.append(("execute", phase))
        return {"status": "fail" if phase == "prepare" and fail_prepare else "pass"}

    monkeypatch.setattr(
        app_run, "upload", lambda sandbox, payload: events.append(("upload", sandbox.phase))
    )
    monkeypatch.setattr(app_run, "execute", execute)
    monkeypatch.setenv("MODAL_TOKEN_ID", "fake-id")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "fake-secret")
    sdk = SimpleNamespace(
        Client=SimpleNamespace(from_credentials=lambda *args: object()),
        App=SimpleNamespace(lookup=lambda *args, **kwargs: SimpleNamespace(object_id="fake-app")),
        Image=SimpleNamespace(from_registry=lambda image: image),
        Volume=SimpleNamespace(from_name=lambda *args, **kwargs: object()),
        Sandbox=SimpleNamespace(create=create, list=listing),
    )
    return sdk, events


def run_fake(tmp_path, monkeypatch, **behavior):
    """Drive the actual launcher against fake provider lifecycle objects."""
    plan, binary = candidate(tmp_path)
    registry = tmp_path / "state.json"
    registry.write_text(json.dumps({"active_resources": [], "safe_to_handoff": True}))
    sdk, events = fake_provider(monkeypatch, registry, **behavior)
    report = app_run.launch(
        plan, binary, "fake-reservation", registry, "test-owner", tmp_path / "result.json", sdk=sdk
    )
    return report, json.loads(registry.read_text()), events


def test_cpu_failure_cleans_owner_and_never_allocates_gpu(tmp_path, monkeypatch):
    """The GPU boundary is gated by the actual prepare verdict and cleanup receipt."""
    report, state, events = run_fake(tmp_path, monkeypatch, fail_prepare=True)
    assert report["status"] == "fail" and not report["cleanup_uncertain"]
    assert [event for event in events if event[0] == "create"] == [("create", "prepare")]
    assert events.index(("poll", "prepare")) < events.index(("terminate", "prepare"))
    assert state["safe_to_handoff"] and not state["active_resources"]


def test_success_is_two_phases_and_keeps_ownership_until_terminal_receipt(tmp_path, monkeypatch):
    """CPU termination precedes the only GPU creation; all ownership is reconciled."""
    report, state, events = run_fake(tmp_path, monkeypatch)
    assert report["status"] == "pass" and not report["cleanup_uncertain"]
    assert events.index(("terminate", "prepare")) < events.index(("create", "gpu"))
    assert [event for event in events if event[0] == "create"] == [
        ("create", "prepare"),
        ("create", "gpu"),
    ]
    assert state["safe_to_handoff"]


@pytest.mark.parametrize("reconcile", [False, True])
def test_ambiguous_create_never_retries_or_proceeds_to_gpu(tmp_path, monkeypatch, reconcile):
    """An empty list is not absence proof; a found owner can be terminated honestly."""
    report, state, events = run_fake(tmp_path, monkeypatch, create_error=True, reconcile=reconcile)
    assert report["status"] == "fail"
    assert len([event for event in events if event[0] == "create"]) == 1
    assert report["phases"][0]["creation_ambiguous"]
    assert report["cleanup_uncertain"] is not reconcile
    assert state["safe_to_handoff"] is reconcile


def test_unconfirmed_termination_retains_registry_and_stops_campaign(tmp_path, monkeypatch):
    """An exception from terminate cannot free an allocation or trigger another one."""
    report, state, events = run_fake(tmp_path, monkeypatch, term_fail=True)
    assert report["cleanup_uncertain"] and not state["safe_to_handoff"]
    assert state["active_resources"][0]["provider_ids"] == ["fake-prepare"]
    assert ("create", "gpu") not in events


def test_execute_refuses_a_stale_remote_report(tmp_path):
    """Provider files from another run never satisfy the prepare gate."""
    plan, _ = candidate(tmp_path)
    remote = {
        "run_id": "other",
        "phase": "prepare",
        "plan_sha256": app_run.plan_digest(plan),
        "status": "pass",
    }
    processes = [
        SimpleNamespace(stdout=[], wait=lambda: 0),
        SimpleNamespace(stdout=io.StringIO(json.dumps(remote)), wait=lambda: 0),
    ]
    sandbox = SimpleNamespace(exec=lambda *args, **kwargs: processes.pop(0))
    with pytest.raises(RuntimeError, match="binding_mismatch"):
        app_run.execute(sandbox, "prepare", "this-run", plan)


def test_resampler_preserves_duration_dc_and_voice_band_sine():
    """16-to-24 kHz conversion preserves waveform meaning without optional packages."""
    dc = struct.pack("<" + "h" * 320, *([1000] * 320))
    converted = native_voice.resample_pcm16(dc, 16000, 24000)
    assert len(converted) == 480 * 2
    assert {value[0] for value in struct.iter_unpack("<h", converted)} == {1000}
    source = [round(10000 * math.sin(2 * math.pi * 440 * index / 16000)) for index in range(1600)]
    converted = native_voice.resample_pcm16(
        struct.pack("<" + "h" * len(source), *source), 16000, 24000
    )
    actual = [value[0] for value in struct.iter_unpack("<h", converted)]
    assert len(actual) == 2400
    assert (
        max(
            abs(value - 10000 * math.sin(2 * math.pi * 440 * index / 24000))
            for index, value in enumerate(actual)
            if 32 < index < len(actual) - 32
        )
        < 30
    )


def test_native_voice_requires_audio_identity_natural_completion_and_shutdown_order(monkeypatch):
    """Synthetic wire events prove evidence checks, not model quality or GPU behavior."""
    from websockets.asyncio import client

    contract = json.loads((app_run.ROOT / "apps/probes/qwen3_omni_voice.json").read_text())

    class Wire:
        def __init__(self, mode):
            self.closed = False
            self.sent = []
            self.response = SimpleNamespace(headers={"X-Semaphore-Session-ID": "gateway-id"})
            payload = b"\0\0" if mode == "silent" else struct.pack("<hh", 123, -321)
            self.events = [
                {"type": "session.created", "session": {"id": "native-id"}},
                {"type": "session.updated"},
                {
                    "type": "response.output_audio.delta",
                    "response_id": "response-id",
                    "delta": base64.b64encode(payload).decode(),
                },
                {
                    "type": "response.output_audio.done",
                    "response_id": "other-id" if mode == "mixed" else "response-id",
                },
                {
                    "type": "response.done",
                    "response": {
                        "id": "response-id",
                        "status": "cancelled" if mode == "cancelled" else "completed",
                    },
                },
            ]

        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            self.closed = True

        async def send(self, data):
            self.sent.append(json.loads(data))

        async def recv(self):
            return json.dumps(self.events.pop(0))

    for mode in ("success", "silent", "mixed", "cancelled"):
        wire = Wire(mode)
        monkeypatch.setattr(client, "connect", lambda *args, _wire=wire, **kwargs: _wire)
        stopped = []

        async def stop(wire=wire, stopped=stopped):
            assert not wire.closed
            stopped.append(True)

        coroutine = native_voice.voice_session(
            "ws://local/sessions",
            "test-only",
            contract,
            struct.pack("<hh", 1, -1),
            2,
            before_close=stop,
            pace=False,
        )
        if mode == "success":
            result = asyncio.run(coroutine)
            assert result["status"] == "pass" and result["audio_peak_pcm16"] == 321
            assert [event["type"] for event in wire.sent] == [
                "session.update",
                "input_audio_buffer.append",
                "input_audio_buffer.commit",
                "response.create",
            ]
            assert stopped and wire.closed
        else:
            with pytest.raises(RuntimeError):
                asyncio.run(coroutine)


def test_native_voice_over_real_local_websocket():
    """Exercise the actual WebSocket client/library against a synthetic CPU server."""
    from websockets.asyncio.server import serve

    contract = json.loads((app_run.ROOT / "apps/probes/qwen3_omni_voice.json").read_text())
    observed = []

    async def exercise():
        async def server(wire):
            assert "duplex=0" in wire.request.path
            await wire.send(
                json.dumps({"type": "session.created", "session": {"id": "native-local"}})
            )
            async for payload in wire:
                event = json.loads(payload)
                observed.append(event["type"])
                if event["type"] == "session.update":
                    await wire.send(json.dumps({"type": "session.updated"}))
                if event["type"] == "response.create":
                    for response in (
                        {
                            "type": "response.output_audio.delta",
                            "response_id": "r-local",
                            "delta": base64.b64encode(struct.pack("<hh", 120, -250)).decode(),
                        },
                        {"type": "response.output_audio.done", "response_id": "r-local"},
                        {
                            "type": "response.done",
                            "response": {"id": "r-local", "status": "completed"},
                        },
                    ):
                        await wire.send(json.dumps(response))

        async def response_headers(connection, request, response):
            response.headers["X-Semaphore-Session-ID"] = "gateway-local"
            return response

        async with serve(server, "127.0.0.1", 0, process_response=response_headers) as listener:
            port = listener.sockets[0].getsockname()[1]
            return await native_voice.voice_session(
                f"ws://127.0.0.1:{port}/session",
                "test-only",
                contract,
                struct.pack("<hh", 1, -1),
                2,
                pace=False,
            )

    result = asyncio.run(exercise())
    assert result["response_completed"] and result["audio_peak_pcm16"] == 250
    assert observed == [
        "session.update",
        "input_audio_buffer.append",
        "input_audio_buffer.commit",
        "response.create",
    ]


@pytest.mark.parametrize("bad_baseline", [False, True])
def test_in_container_job_binds_two_sessions_usage_and_physical_cleanup(
    tmp_path, monkeypatch, bad_baseline
):
    """Fake devices test orchestration invariants; this is explicitly not GPU evidence."""
    plan, _ = candidate(tmp_path)
    plan["plan_sha256"] = app_run.plan_digest(plan)
    run_id = "a" * 32
    monkeypatch.setattr(app_job, "CACHE", tmp_path)
    contract = json.loads((app_run.ROOT / plan["probe"]).read_text())
    snapshot = app_job.pinned_snapshot(contract["model_cache"])
    snapshot.mkdir(parents=True)
    (snapshot / "config.json").write_text("{}")
    pcm = struct.pack("<hh", 1, -1)
    (tmp_path / f"app-{run_id}-input.pcm").write_bytes(pcm)
    (tmp_path / f"app-{run_id}-prepared.json").write_text(
        json.dumps(
            {
                "run_id": run_id,
                "plan_sha256": plan["plan_sha256"],
                "pcm_sha256": app_job.digest(pcm),
            }
        )
    )
    baseline = {"GPU-A": 4, "GPU-B": 4}
    calls = []
    stopped = []
    hardware_calls = []

    def devices():
        hardware_calls.append(True)
        return [
            {
                "uuid": uuid,
                "name": "NVIDIA H100",
                "total_mib": 80000,
                "used_mib": 60000 if bad_baseline and len(hardware_calls) > 1 else 4,
            }
            for uuid in baseline
        ]

    process = SimpleNamespace(poll=lambda: 0 if stopped else None)
    monkeypatch.setattr(app_job, "hardware", devices)
    monkeypatch.setattr(app_job.subprocess, "Popen", lambda *args, **kwargs: process)

    def ready(process, token, timeout, *, minimum_restarts=0, usage_count=0):
        calls.append(("ready", minimum_restarts))
        return {
            "execution": {
                "contained": True,
                "restarts": minimum_restarts,
                "idle_baseline_mib": baseline,
            }
        }

    def stop(process):
        if not stopped:
            stopped.append(True)
            (tmp_path / f"app-{run_id}-usage.jsonl").write_text(
                "\n".join(
                    json.dumps(
                        {
                            "session_id": f"g{i}",
                            "tenant_id": "b5-proof",
                            "app": "qwen3-omni",
                            "session_minutes": 0.01,
                        }
                    )
                    for i in (1, 2)
                )
                + "\n"
            )

    async def voice(*args, before_close=None, **kwargs):
        index = 1 + len([call for call in calls if call[0] == "voice"])
        calls.append(("voice", index))
        if before_close:
            await before_close()
        return {
            "status": "pass",
            "gateway_session_id": f"g{index}",
            "native_session_id": f"n{index}",
            "response_id": f"r{index}",
        }

    monkeypatch.setattr(app_job, "wait_ready", ready)
    monkeypatch.setattr(app_job, "stop_entry", stop)
    monkeypatch.setattr(app_job, "voice_session", voice)
    result = app_job.gpu(plan, run_id)
    assert calls == [("ready", 0), ("voice", 1), ("ready", 1), ("voice", 2)]
    assert stopped and result["entry_exit_code"] == 0
    assert result["status"] == ("fail" if bad_baseline else "pass")
    assert result["gpu_idle_baseline_confirmed"] is not bad_baseline


def test_outer_gate_refuses_pass_without_physical_release_and_voice_receipts(tmp_path):
    """A verdict string alone cannot qualify the actual GPU path."""
    plan, _ = candidate(tmp_path)
    remote = {
        "run_id": "this-run",
        "phase": "gpu",
        "plan_sha256": app_run.plan_digest(plan),
        "status": "pass",
    }
    processes = [
        SimpleNamespace(stdout=[], wait=lambda: 0),
        SimpleNamespace(stdout=io.StringIO(json.dumps(remote)), wait=lambda: 0),
    ]
    sandbox = SimpleNamespace(exec=lambda *args, **kwargs: processes.pop(0))
    with pytest.raises(RuntimeError, match="gpu_proof_receipt_missing"):
        app_run.execute(sandbox, "gpu", "this-run", plan)


def test_bundle_imports_without_repository_packages_or_provider_sdk(tmp_path):
    """The exact uploaded job cannot depend on absent adapters, runners or transcripts."""
    import subprocess
    import sys
    import zipfile

    plan, binary = candidate(tmp_path)
    receipt = {
        "run_id": "r",
        "container_id": "owned",
        "image": plan["image"],
        "spec_sha256": plan["spec_sha256"],
    }
    archive = zipfile.ZipFile(io.BytesIO(app_run.bundle(plan, binary, receipt)))
    assert set(archive.namelist()) == {
        *app_run.JOBS,
        plan["app_spec"],
        plan["probe"],
        "bin/sema-app",
        "plan.json",
        "receipt.json",
    }
    extracted = tmp_path / "uploaded"
    archive.extractall(extracted)
    completed = subprocess.run(
        [sys.executable, "-S", str(extracted / "infra/validation/app_job.py"), "--help"],
        capture_output=True,
        text=True,
        timeout=10,
    )
    assert completed.returncode == 0, completed.stderr


def test_corrupt_prepared_input_refuses_before_model_or_device_use(tmp_path, monkeypatch):
    """A failed cache commitment is not repaired or silently reused in the GPU phase."""
    plan, _ = candidate(tmp_path)
    plan["plan_sha256"] = app_run.plan_digest(plan)
    run_id = "b" * 32
    monkeypatch.setattr(app_job, "CACHE", tmp_path)
    (tmp_path / f"app-{run_id}-input.pcm").write_bytes(b"\0\0")
    (tmp_path / f"app-{run_id}-prepared.json").write_text(
        json.dumps({"run_id": run_id, "plan_sha256": plan["plan_sha256"], "pcm_sha256": "wrong"})
    )
    monkeypatch.setattr(
        app_job, "hardware", lambda: pytest.fail("device sampled despite corrupt input")
    )
    with pytest.raises(ValueError, match="prepared_inputs_not_bound"):
        app_job.gpu(plan, run_id)


def _prepare_case(tmp_path, monkeypatch, *, serve="snapshot", complete=True):
    """CPU prepare with a faked model fetch; returns (plan, spec, contract, downloaded)."""
    import sys
    import wave

    plan, _ = candidate(tmp_path)
    plan["plan_sha256"] = app_run.plan_digest(plan)
    spec = json.loads((app_run.ROOT / plan["app_spec"]).read_text())
    contract = json.loads((app_run.ROOT / plan["probe"]).read_text())
    cache = tmp_path / "cache"
    cache.mkdir()
    monkeypatch.setattr(app_job, "CACHE", cache)
    snapshot = app_job.pinned_snapshot(contract["model_cache"])
    spec["command"][2] = contract["model_cache"]["repo"] if serve == "repo_id" else str(snapshot)
    config = tmp_path / "deploy.yaml"
    config.write_text("session_mode: duplex\n")
    spec["command"][spec["command"].index("--deploy-config") + 1] = str(config)
    buffer = io.BytesIO()
    with wave.open(buffer, "wb") as audio:
        audio.setnchannels(1)
        audio.setsampwidth(2)
        audio.setframerate(16000)
        audio.writeframes(struct.pack("<" + "h" * 320, *([500] * 320)))
    wav = buffer.getvalue()
    contract["stimulus"]["sha256"] = app_job.digest(wav)
    for name, data in ((plan["app_spec"], spec), (plan["probe"], contract)):
        target = tmp_path / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(json.dumps(data))
    monkeypatch.setattr(app_job, "ROOT", tmp_path)
    downloaded = []

    def fetch(*args, **kwargs):
        downloaded.append((args, kwargs))
        snapshot.mkdir(parents=True, exist_ok=True)
        if complete:
            (snapshot / "config.json").write_text("{}")
        return str(snapshot)

    monkeypatch.setitem(sys.modules, "huggingface_hub", SimpleNamespace(snapshot_download=fetch))
    monkeypatch.setattr(app_job.urllib.request, "urlopen", lambda *args, **kwargs: io.BytesIO(wav))

    def help_command(args, **kwargs):
        assert args == [*spec["command"], "--help=all"]
        return SimpleNamespace(
            stdout="--omni --revision --deploy-config --served-model-name", stderr=""
        )

    monkeypatch.setattr(app_job.subprocess, "run", help_command)
    return plan, spec, contract, downloaded


def test_cpu_prepare_preserves_native_dispatch_and_all_help_flags(tmp_path, monkeypatch):
    """Dropping --omni selects the wrong CLI; grouped help can hide required flags."""
    plan, spec, contract, downloaded = _prepare_case(tmp_path, monkeypatch)
    result = app_job.prepare(plan, "test-run")
    assert result["status"] == "pass" and len(downloaded) == 1
    cache = contract["model_cache"]
    assert downloaded[0][0] == (cache["repo"],)
    assert downloaded[0][1]["revision"] == cache["revision"]
    assert downloaded[0][1]["revision"] == spec["command"][spec["command"].index("--revision") + 1]
    assert result["prepared"]["sample_rate_hz"] == 24000
    assert result["prepared"]["pcm_bytes"] == 960
    assert result["prepared"]["model"] == cache["repo"]


def test_prepare_refuses_an_app_that_serves_the_model_by_name(tmp_path, monkeypatch):
    """B5 run 1: a repo id makes the engine re-resolve 'main' offline and exit at startup."""
    plan, _spec, _contract, downloaded = _prepare_case(tmp_path, monkeypatch, serve="repo_id")
    with pytest.raises(ValueError, match="app_must_serve_the_pinned_local_snapshot"):
        app_job.prepare(plan, "test-run")
    assert downloaded == []


def test_prepare_refuses_an_incomplete_pinned_snapshot(tmp_path, monkeypatch):
    plan, _spec, _contract, _downloaded = _prepare_case(tmp_path, monkeypatch, complete=False)
    with pytest.raises(ValueError, match="pinned_snapshot_incomplete"):
        app_job.prepare(plan, "test-run")


def test_gpu_phase_refuses_a_missing_snapshot_before_touching_devices(tmp_path, monkeypatch):
    plan, _ = candidate(tmp_path)
    plan["plan_sha256"] = app_run.plan_digest(plan)
    run_id = "c" * 32
    monkeypatch.setattr(app_job, "CACHE", tmp_path)
    monkeypatch.setattr(app_job, "ROOT", app_run.ROOT)
    pcm = b"\x01\x00"
    (tmp_path / f"app-{run_id}-input.pcm").write_bytes(pcm)
    prepared = {
        "run_id": run_id,
        "plan_sha256": plan["plan_sha256"],
        "pcm_sha256": app_job.digest(pcm),
    }
    (tmp_path / f"app-{run_id}-prepared.json").write_text(json.dumps(prepared))
    monkeypatch.setattr(
        app_job, "hardware", lambda: pytest.fail("device sampled despite a missing model snapshot")
    )
    with pytest.raises(ValueError, match="pinned_snapshot_missing"):
        app_job.gpu(plan, run_id)


def test_plan_requires_the_spec_to_serve_the_declared_snapshot():
    contract = json.loads((app_run.ROOT / "apps/probes/qwen3_omni_voice.json").read_text())
    spec = json.loads((app_run.ROOT / "apps/examples/qwen3_omni.json").read_text())
    cache = contract["model_cache"]
    expected = (
        f"/cache/{cache['cache_subdir']}/models--{cache['repo'].replace('/', '--')}"
        f"/snapshots/{cache['revision']}"
    )
    assert spec["command"][2] == expected
    served = spec["command"][spec["command"].index("--served-model-name") + 1]
    assert served == cache["repo"] == contract["session_update"]["session"]["model"]
    app_plan.check_model_cache(spec, contract)
    by_name = copy.deepcopy(spec)
    by_name["command"][2] = cache["repo"]
    with pytest.raises(ValueError, match="app_must_serve_the_pinned_local_snapshot"):
        app_plan.check_model_cache(by_name, contract)
