"""CPU-first hardware admission and actual pending-owner evidence for the settlement experiment."""

import asyncio
import copy
import json
from types import SimpleNamespace
from unittest.mock import AsyncMock

import modal
import pytest

from infra.validation import checkpoint
from infra.validation.checkpoint_hooks import capture_components, require_pending_samples


@pytest.fixture
def admission(tmp_path):
    recorded = json.loads((checkpoint.ROOT / "docs/verification/gpu-budget.json").read_text())
    approval = copy.deepcopy(recorded["settlement_hardware_authorization"])
    approval.pop("claimed_by", None)
    state = {
        "approved_compute_allowance_usd": 56.176661,
        "entries": [{"id": "retained-history", "reserved_usd": 54.876661, "gpu": True}],
        "settlement_hardware_authorization": approval,
    }
    path = tmp_path / "budget.json"
    path.write_text(json.dumps(state))
    candidate = {key: approval[key] for key in ("manifest_sha256", "profile_sha256", "extension")}
    candidate.update(scenario="settlement_capture", gpu="H100")
    return path, state, candidate


@pytest.mark.parametrize(
    "fault", [None, "manifest", "profile", "scenario", "budget", "claimed", "limit"]
)
def test_one_new_authorization_retains_history_and_rejects_other_candidates(admission, fault):
    path, state, candidate = admission
    ceiling = 56.176661
    if fault in {"manifest", "profile"}:
        candidate[fault + "_sha256"] = "changed"
    elif fault == "scenario":
        candidate["scenario"] = "resident_baseline"
    elif fault == "budget":
        ceiling = 55
    elif fault == "claimed":
        state["settlement_hardware_authorization"]["claimed_by"] = "consumed"
    elif fault == "limit":
        state["settlement_hardware_authorization"]["gpu_limit_s"] = 1200
    path.write_text(json.dumps(state))
    before = path.read_bytes()
    if fault:
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, ceiling, candidate)
        assert before == path.read_bytes()
    else:
        identity = checkpoint.reserve_settlement_hardware(path, ceiling, candidate)
        after = json.loads(path.read_text())
        assert after["entries"][0] == state["entries"][0]
        assert after["entries"][-1]["id"] == identity
        assert after["entries"][-1]["reserved_usd"] == 1.266667
        assert round(sum(entry["reserved_usd"] for entry in after["entries"]), 6) == 56.143328
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, ceiling, candidate)


@pytest.mark.parametrize("fault", [None, "old_source", "unknown_authorization"])
def test_corrected_source_retest_has_its_own_claim_and_preserves_prior_authorization(
    tmp_path, fault
):
    recorded = json.loads((checkpoint.ROOT / "docs/verification/gpu-budget.json").read_text())
    key = "settlement_binding_retest_authorization"
    approval = copy.deepcopy(recorded[key])
    approval.pop("claimed_by", None)
    original = {"claimed_by": "retained-completed-claim", "maximum_attempts": 1}
    state = {
        "approved_compute_allowance_usd": 57.443328,
        "entries": [{"id": "all-prior-envelopes", "reserved_usd": 56.143328, "gpu": True}],
        "settlement_hardware_authorization": original,
        key: approval,
    }
    path = tmp_path / "retest-budget.json"
    path.write_text(json.dumps(state))
    candidate = {
        name: approval[name] for name in ("manifest_sha256", "profile_sha256", "extension")
    }
    candidate.update(scenario="settlement_capture", gpu="H100", authorization_key=key)
    if fault == "old_source":
        candidate["manifest_sha256"] = recorded["settlement_hardware_authorization"][
            "manifest_sha256"
        ]
    elif fault == "unknown_authorization":
        candidate["authorization_key"] = "arbitrary_new_allowance"
    if fault:
        before = path.read_bytes()
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, 57.443328, candidate)
        assert before == path.read_bytes()
    else:
        claim = checkpoint.reserve_settlement_hardware(path, 57.443328, candidate)
        after = json.loads(path.read_text())
        assert after["settlement_hardware_authorization"] == original
        assert after[key]["claimed_by"] == claim
        assert after["entries"][0] == state["entries"][0]
        assert round(sum(entry["reserved_usd"] for entry in after["entries"]), 6) == 57.409995
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, 57.443328, candidate)


@pytest.mark.parametrize("cpu_pass", [False, True, "missing_canary", "missing_release_canary"])
def test_hardware_launch_cpu_first_limits_and_termination(admission, monkeypatch, cpu_pass):
    path, _, candidate = admission
    if cpu_pass == "missing_release_canary":
        candidate["require_native_release"] = True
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
    created, stopped = [], []

    def create(*args, **kwargs):
        created.append(kwargs)
        return SimpleNamespace(object_id="owned", terminate=lambda **kwargs: stopped.append(True))

    def execute(sandbox, phase, run_id, **kwargs):
        assert kwargs == {"cpu_timeout_s": 240, "gpu_timeout_s": 600}
        return {
            "phase": phase,
            "status": "pass" if cpu_pass else "fail",
            "instrumentation_canary": {
                "native_settlement_canary": cpu_pass is True or cpu_pass == "missing_release_canary"
            },
        }

    monkeypatch.setattr(modal.Sandbox, "create", create)
    monkeypatch.setattr(checkpoint, "upload", lambda *args: None)
    monkeypatch.setattr(checkpoint, "execute", execute)
    result = checkpoint.launch(b"", candidate, path, 56.176661, path.parent / "result.json")
    assert [item["gpu"] for item in created] == ([None, "H100!"] if cpu_pass is True else [None])
    assert [item["timeout"] for item in created] == ([240, 600] if cpu_pass is True else [240])
    assert len(stopped) == len(created)
    assert result["additional_compute_envelope_usd"] == 1.266667
    assert result["no_retries"] is True


@pytest.mark.parametrize("fault", [None, "empty", "event", "shape", "not_drained"])
def test_actual_cuda_pending_owner_and_confirmed_drain_required(fault):
    nodes = [
        {"kind": "owner", "schema": "_MiniCPMO45PendingSamples", "fields": {"event": 1, "host": 2}},
        {"kind": "unregistered_owner", "schema": "torch.cuda.streams.Event"},
        {"kind": "tensor", "dtype": "torch.int64", "shape": [1, 3]},
    ]
    inventory = {
        "stages": [
            {
                "stage_id": 0,
                "roots": [{"owner": "stage0.pending_samples", "node": 0}],
                "nodes": nodes,
            }
        ]
    }
    if fault == "empty":
        nodes[0] = {"kind": "NoneType"}
    elif fault == "event":
        nodes[1]["schema"] = "collaborator_event"
    elif fault == "shape":
        nodes[2]["shape"] = [2, 3]
    if fault:
        with pytest.raises(RuntimeError, match="checkpoint_settlement"):
            require_pending_samples(inventory, pending=fault != "not_drained")
    else:
        require_pending_samples(inventory, pending=True)
        nodes[0] = {"kind": "NoneType"}
        require_pending_samples(inventory, pending=False)


@pytest.mark.parametrize("settlement_fails", [False, True])
def test_settlement_precedes_any_capture_and_failure_stops_dispatch(monkeypatch, settlement_fails):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "settlement_capture")
    monkeypatch.setenv("SEMA_CHECKPOINT_PROFILE_SHA256", "a" * 64)
    monkeypatch.setenv("SEMA_CHECKPOINT_MODEL_REVISION", "b" * 40)
    order = []

    async def settle(*args):
        order.append("settle")
        if settlement_fails:
            raise RuntimeError("uncertain settlement")
        return {"status": "settled"}

    async def capture(method, *args):
        if method == "omni_stage0_settlement_readiness":
            order.append("readiness")
            return {"ready": True, "refusal": None, "evidence": {}}
        order.append("capture")
        raise RuntimeError("bounded deliberate capture refusal")

    pool = SimpleNamespace(
        stage_id=0,
        collective_rpc=AsyncMock(return_value=[{}]),
        clients=[SimpleNamespace(call_utility_async=capture)],
    )
    orchestrator = SimpleNamespace(
        session_manager=SimpleNamespace(
            _state_barrier_session="native",
            runners={"native": SimpleNamespace(state_barrier=SimpleNamespace(phase="paused"))},
        ),
        stage_pools=[pool],
        _require_exclusive_state_control=lambda *args: None,
        settle_dedicated_session=settle,
    )
    if settlement_fails:
        with pytest.raises(RuntimeError, match="uncertain"):
            asyncio.run(capture_components(orchestrator, ["request"]))
        assert order == ["readiness", "settle"]
    else:
        result = asyncio.run(capture_components(orchestrator, ["request"]))
        assert order == ["readiness", "settle", "readiness", "capture"]
        assert result["host_settlement"]["status"] == "settled"
        assert result["components"]["stage0"]["status"] == "fail"


def _campaign_state(key, *, standing=True, cites=True):
    approval = {
        "cpu_limit_s": 240,
        "gpu_limit_s": 600,
        "maximum_attempts": 1,
        "additional_reserved_compute_cap_usd": 1.30,
        "prior_reserved_usd": 10.0,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    if cites:
        approval["standing_authorization"] = checkpoint.STANDING_CAMPAIGN
    state = {
        "approved_compute_allowance_usd": 11.266667,
        "entries": [{"id": "prior", "reserved_usd": 10.0, "gpu": True}],
        key: approval,
    }
    if standing:
        state[checkpoint.STANDING_CAMPAIGN] = {"date": "2026-11-06"}
    return state


@pytest.mark.parametrize(
    ("key", "standing", "cites", "accepted"),
    [
        ("campaign_run1_authorization", True, True, True),
        ("campaign_run1_authorization", False, True, False),
        ("campaign_run1_authorization", True, False, False),
        ("other_run1_authorization", True, True, False),
    ],
)
def test_campaign_records_claim_once_only_under_the_standing_authorization(
    tmp_path, key, standing, cites, accepted
):
    path = tmp_path / "ledger.json"
    path.write_text(json.dumps(_campaign_state(key, standing=standing, cites=cites)))
    candidate = {
        "scenario": "settlement_capture",
        "gpu": "H100",
        "authorization_key": key,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    if not accepted:
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, 11.266667, candidate)
        return
    checkpoint.reserve_settlement_hardware(path, 11.266667, candidate)
    with pytest.raises(ValueError, match="settlement_hardware"):
        checkpoint.reserve_settlement_hardware(path, 11.266667, candidate)


def _ab_state(key, *, cpu=240, gpu=2700, cap=5.50, campaign=True):
    approval = {
        "cpu_limit_s": cpu,
        "gpu_limit_s": gpu,
        "maximum_attempts": 1,
        "additional_reserved_compute_cap_usd": cap,
        "prior_reserved_usd": 10.0,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    if campaign:
        approval["standing_authorization"] = checkpoint.STANDING_CAMPAIGN
    return {
        "approved_compute_allowance_usd": 15.35,
        "entries": [{"id": "prior", "reserved_usd": 10.0, "gpu": True}],
        key: approval,
        checkpoint.STANDING_CAMPAIGN: {"date": "2026-11-06"},
    }


@pytest.mark.parametrize(
    ("key", "kwargs", "accepted"),
    [
        ("campaign_ab_authorization", {}, True),
        ("campaign_ab_authorization", {"gpu": 600, "cap": 1.30}, False),
        ("campaign_ab_authorization", {"campaign": False}, False),
    ],
)
def test_continuation_ab_has_its_own_limits_and_single_claim(tmp_path, key, kwargs, accepted):
    path = tmp_path / "ledger.json"
    path.write_text(json.dumps(_ab_state(key, **kwargs)))
    candidate = {
        "scenario": "continuation_ab",
        "gpu": "H100",
        "authorization_key": key,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    if not accepted:
        with pytest.raises(ValueError, match="settlement_hardware"):
            checkpoint.reserve_settlement_hardware(path, 15.35, candidate)
        return
    checkpoint.reserve_settlement_hardware(path, 15.35, candidate)
    entry = json.loads(path.read_text())["entries"][-1]
    assert entry["reserved_usd"] == checkpoint.AB_ENVELOPE == 5.35
    assert entry["gpu_limit_s"] == 2700
    with pytest.raises(ValueError, match="settlement_hardware"):
        checkpoint.reserve_settlement_hardware(path, 15.35, candidate)


def test_settle_only_arm_settles_without_capturing(monkeypatch):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "settlement_resume")
    monkeypatch.setenv("SEMA_CHECKPOINT_PROFILE_SHA256", "p" * 64)
    monkeypatch.setenv("SEMA_CHECKPOINT_MODEL_REVISION", "rev")
    barrier = SimpleNamespace(phase="paused")

    async def readiness_only(method, *args):
        assert method == "omni_stage0_settlement_readiness", "settle-only arm must not capture"
        return {"ready": True, "refusal": None, "evidence": {"current_turn_ended": "true"}}

    utility = AsyncMock(side_effect=readiness_only)
    orchestrator = SimpleNamespace(
        session_manager=SimpleNamespace(
            _state_barrier_session="s", runners={"s": SimpleNamespace(state_barrier=barrier)}
        ),
        _require_exclusive_state_control=lambda session_id: None,
        stage_pools=[
            SimpleNamespace(
                stage_id=0,
                collective_rpc=AsyncMock(return_value=[{"session_id": "s"}]),
                clients=[SimpleNamespace(call_utility_async=utility)],
            )
        ],
        settle_dedicated_session=AsyncMock(return_value={"status": "settled"}),
    )
    report = asyncio.run(capture_components(orchestrator, ["r"]))
    assert report["components"] == {} and report["host_settlement"] == {"status": "settled"}
    assert [c.args[0] for c in utility.await_args_list] == ["omni_stage0_settlement_readiness"] * 2
    assert set(report["boundary_evidence"]) == {"before", "after_settlement"}


def test_closure_control_arm_never_settles_or_captures(monkeypatch):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "closure_resume")
    monkeypatch.setenv("SEMA_CHECKPOINT_PROFILE_SHA256", "p" * 64)
    monkeypatch.setenv("SEMA_CHECKPOINT_MODEL_REVISION", "rev")
    calls = []

    async def utility(method, *args):
        calls.append(method)
        assert method == "omni_stage0_settlement_readiness"
        return {"ready": True, "refusal": None, "evidence": {"current_turn_ended": "true"}}

    orchestrator = SimpleNamespace(
        session_manager=SimpleNamespace(
            _state_barrier_session="s",
            runners={"s": SimpleNamespace(state_barrier=SimpleNamespace(phase="paused"))},
        ),
        _require_exclusive_state_control=lambda session_id: None,
        stage_pools=[
            SimpleNamespace(
                stage_id=0,
                collective_rpc=AsyncMock(return_value=[{"session_id": "s"}]),
                clients=[SimpleNamespace(call_utility_async=utility)],
            )
        ],
        settle_dedicated_session=AsyncMock(side_effect=AssertionError("control must not settle")),
    )
    report = asyncio.run(capture_components(orchestrator, ["r"]))
    assert calls == ["omni_stage0_settlement_readiness"]
    assert report["components"] == {} and report["host_settlement"] is None
    assert report["boundary_evidence"] == {"before": {"current_turn_ended": "true"}}

    async def not_ready(method, *args):
        return {"ready": False, "refusal": "stage0_capture_model_work_pending:{}", "evidence": {}}

    orchestrator.stage_pools[0].clients[0].call_utility_async = not_ready
    with pytest.raises(RuntimeError, match="stage0_capture_model_work_pending"):
        asyncio.run(capture_components(orchestrator, ["r"]))


def test_launcher_and_job_declare_the_same_ab_arms():
    from infra.validation import checkpoint_job

    assert checkpoint.AB_ARMS == checkpoint_job.AB_ARMS
    assert checkpoint_job.AB_ARMS.count("closure_resume") == checkpoint_job.AB_ARMS.count(
        "settlement_resume"
    )


def test_single_arm_allocation_has_its_own_limits_and_single_claim(tmp_path):
    key = "campaign_arm_authorization"
    path = tmp_path / "ledger.json"
    state = _ab_state(key, gpu=900, cap=2.00)
    state["approved_compute_allowance_usd"] = 11.85
    path.write_text(json.dumps(state))
    candidate = {
        "scenario": "continuation_arm",
        "gpu": "H100",
        "authorization_key": key,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    checkpoint.reserve_settlement_hardware(path, 11.85, candidate)
    entry = json.loads(path.read_text())["entries"][-1]
    assert entry["reserved_usd"] == checkpoint.ARM_ENVELOPE == 1.85
    assert (entry["cpu_limit_s"], entry["gpu_limit_s"]) == (240, 900)
    with pytest.raises(ValueError, match="settlement_hardware"):
        checkpoint.reserve_settlement_hardware(path, 11.85, candidate)


def test_single_arm_allocation_refuses_the_six_arm_approval(tmp_path):
    key = "campaign_arm_authorization"
    path = tmp_path / "ledger.json"
    path.write_text(json.dumps(_ab_state(key)))
    candidate = {
        "scenario": "continuation_arm",
        "gpu": "H100",
        "authorization_key": key,
        "manifest_sha256": "m" * 64,
        "profile_sha256": "p" * 64,
        "extension": "ext",
    }
    with pytest.raises(ValueError, match="settlement_hardware"):
        checkpoint.reserve_settlement_hardware(path, 15.35, candidate)


def test_launcher_and_job_declare_the_same_arm_specs():
    from infra.validation import checkpoint_job

    assert checkpoint.ARM_SPECS == checkpoint_job.ARM_SPECS
    assert set(checkpoint.AB_ARMS) <= checkpoint.ARM_SPECS


def test_settlement_capture_records_talker_and_code2wav_at_the_same_boundary(monkeypatch):
    import hashlib

    from infra.validation.checkpoint_hooks import TALKER_MODEL

    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "settlement_capture")
    monkeypatch.setenv("SEMA_CHECKPOINT_PROFILE_SHA256", "a" * 64)
    monkeypatch.setenv("SEMA_CHECKPOINT_MODEL_REVISION", "b" * 40)
    binding = {"session_id": "native", "profile_sha256": "a" * 64, "model_revision": "b" * 40}
    calls = []

    def component(scope, data=b"bytes"):
        return {
            "component": data,
            "sha256": hashlib.sha256(data).hexdigest(),
            "scope": scope,
            "checkpoint_supported": False,
            "admission_eligible": False,
            "target_installed": False,
        }

    def stage(stage_id):
        async def utility(method, *args):
            calls.append((stage_id, method, args))
            if method == "omni_stage0_settlement_readiness":
                return {"ready": True, "refusal": None, "evidence": {}}
            if method.startswith("omni_capture_") and stage_id == 0:
                return component("stage0")
            if method == "omni_capture_talker_component":
                return component("talker_model_state_component")
            if method == "omni_capture_talker_kv_component":
                raise RuntimeError("kv_codec_group:{}")
            if method == "omni_capture_talker_request_component":
                return component("talker_request_metadata_component")
            if method == "omni_capture_code2wav_request_component":
                raise ValueError("request_buffer_unsettled:meta.is_segment_finished")
            if method == "omni_code2wav_boundary":
                return {
                    "evidence": {
                        "request_state_absent": True,
                        "prefetch_absent": True,
                        "prompt_key": "c" * 64,
                    }
                }
            if method == "omni_describe_native_requests":
                return {"scope": "native_request_shape_diagnostic", "stage_id": stage_id}
            raise AssertionError(method)

        return SimpleNamespace(
            stage_id=stage_id,
            collective_rpc=AsyncMock(return_value=[binding]),
            clients=[SimpleNamespace(call_utility_async=utility)],
        )

    async def settle(*args):
        return {"status": "settled"}

    orchestrator = SimpleNamespace(
        session_manager=SimpleNamespace(
            _state_barrier_session="native",
            runners={"native": SimpleNamespace(state_barrier=SimpleNamespace(phase="paused"))},
        ),
        stage_pools=[stage(0), stage(1), stage(2)],
        _require_exclusive_state_control=lambda *args: None,
        settle_dedicated_session=settle,
    )
    result = asyncio.run(capture_components(orchestrator, ["request"]))
    assert {k: v["status"] for k, v in result["stage_components"].items()} == {
        "talker_state": "pass",
        "talker_kv": "fail",
        "talker_request": "pass",
        "code2wav": "pass",
        "code2wav_request": "fail",
    }
    # A refusal is recorded by name and never stops the other captures at the same boundary.
    assert result["stage_components"]["code2wav_request"]["error"] == (
        "request_buffer_unsettled:meta.is_segment_finished"
    )
    assert result["stage_components"]["talker_request"]["scope"] == (
        "talker_request_metadata_component"
    )
    assert result["stage_components"]["talker_kv"]["error"] == "kv_codec_group:{}"
    assert result["stage_components"]["code2wav"]["prompt_key_present"] is True
    assert set(result["native_request_shapes"]) == {"1", "2"}
    talker_args = next(a for s, m, a in calls if m == "omni_capture_talker_component")
    assert talker_args == (["request"], {**binding, **TALKER_MODEL})
    request_args = next(a for s, m, a in calls if m == "omni_capture_talker_request_component")
    assert request_args == talker_args
    code2wav_args = next(a for s, m, a in calls if m == "omni_capture_code2wav_request_component")
    assert code2wav_args == (
        ["request"],
        {**binding, "num_audio_tokens": TALKER_MODEL["num_audio_tokens"]},
    )
    assert [m for s, m, a in calls if s == 2] == [
        "omni_code2wav_boundary",
        "omni_capture_code2wav_request_component",
        "omni_describe_native_requests",
    ]


def test_release_campaign_refuses_spending_without_its_required_release_criterion(admission):
    path, state, candidate = admission
    state["settlement_hardware_authorization"]["require_native_release"] = True
    path.write_text(json.dumps(state))
    before = path.read_bytes()
    with pytest.raises(ValueError, match="settlement_hardware_requires"):
        checkpoint.reserve_settlement_hardware(path, 56.176661, candidate)
    assert path.read_bytes() == before
    candidate["require_native_release"] = True
    assert checkpoint.reserve_settlement_hardware(path, 56.176661, candidate)
