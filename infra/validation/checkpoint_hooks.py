"""Validation-only instrumentation: observe real owners without replacing their implementations."""

import asyncio
import hashlib
import os


def live_progress(runner) -> dict:
    """Observe frontend counters now; the barrier's saved frontier is a different snapshot."""
    session = runner.session
    frontier = dict(runner.state_barrier.watermark())
    expected = {"input_seq", "input_turn_seq", "turn_epoch", "accepted_model_output_seq"}
    if set(frontier) != expected or any(type(v) is not int for v in frontier.values()):
        raise RuntimeError("checkpoint_live_frontier_schema")
    return {
        "status": "observed",
        "scope": "live_native_frontend_counters_not_device_completion",
        "session_id": session.session_id,
        "native_lease_generation": session.lease_generation,
        "state_generation": runner.state_barrier.generation,
        "phase": runner.state_barrier.phase,
        "frontier": frontier,
        "pending_input_appends": runner._pending_input_appends,
        "mailbox_size": runner._mailbox.qsize(),
        "pending_append_tasks": sum(not task.done() for task in runner.tasks.append_tasks),
        "active_response": session.active_response_id is not None,
        "playback_pending_ms": session.playback.sent_ms - session.playback.committed_ms,
    }


def install_manager(cls) -> None:
    """Enrich successful validation queries without changing native controls or saved frontiers."""
    original = cls._put_result
    if getattr(original, "_semaphore_validation_live_progress", False) is True:
        return

    async def put_result(self, message, **kwargs):
        if kwargs.get("operation") == "query_state" and kwargs.get("ok") is True:
            barrier = dict(kwargs.get("state_barrier") or {})
            try:
                runner = self._require_runner(message.session_id)
                if runner.session is not kwargs.get("session"):
                    raise RuntimeError("checkpoint_query_session_changed")
                self._check_native_state_lease(runner.session, message.expected_lease_generation)
                barrier["validation_live_progress"] = live_progress(runner)
                self._check_native_state_lease(runner.session, message.expected_lease_generation)
            except Exception as exc:
                barrier["validation_live_progress"] = {
                    "status": "unavailable",
                    "error_type": type(exc).__name__,
                }
            kwargs["state_barrier"] = barrier
        return await original(self, message, **kwargs)

    put_result._semaphore_validation_live_progress = True
    cls._put_result = put_result


def worker_binding(worker, session_id: str, profile_sha256: str, model_revision: str) -> dict:
    """Read dimensions from the loaded real worker; never synthesize model/session state."""
    from vllm_omni.model_executor.models.minicpmo_4_5.streaming_audio_encoder import (
        StreamingAudioKVCache,
    )

    helper = worker.model_runner.model._minicpmo45_duplex_data_plane_helper
    if set(helper.sessions) != {session_id}:
        raise RuntimeError("checkpoint_worker_session_mismatch")
    cache = StreamingAudioKVCache.for_encoder(
        helper.thinker.apm, helper.thinker._duplex_audio_kv_page_positions()
    )
    config = worker.vllm_config.model_config.hf_text_config
    return {
        "session_id": session_id,
        "profile_sha256": profile_sha256,
        "hidden_size": config.hidden_size,
        "vocab_size": config.vocab_size,
        "audio_kv_dimensions": [
            getattr(cache, key)
            for key in ("num_layers", "embed_dim", "num_heads", "max_positions", "page_positions")
        ],
        "model_revision": model_revision,
    }


def install_worker(cls) -> None:
    """Install a fixed validation-only method reached by ordinary named native RPC."""
    cls.semaphore_validation_binding = worker_binding


def binding_transport_canary() -> dict:
    """Check the installed native codec and wrapper dispatch on CPU with a collaborator worker."""
    from vllm import envs
    from vllm.v1.serial_utils import MsgpackDecoder, MsgpackEncoder, run_method
    from vllm.v1.worker.worker_base import WorkerWrapperBase

    if envs.VLLM_ALLOW_INSECURE_SERIALIZATION:
        raise RuntimeError("checkpoint_insecure_serialization_unexpected")

    class Worker:
        def semaphore_validation_binding(self, session_id, profile_sha256, model_revision):
            return {
                "session_id": session_id,
                "profile_sha256": profile_sha256,
                "model_revision": model_revision,
                "hidden_size": 4096,
            }

    wrapper = WorkerWrapperBase()
    wrapper.worker = Worker()
    request = ("semaphore_validation_binding", ("canary", "a" * 64, "b" * 40), {})
    decoded = MsgpackDecoder().decode(MsgpackEncoder().encode(request))
    method, args, kwargs = decoded
    result = run_method(wrapper, method, tuple(args), kwargs)
    returned = MsgpackDecoder().decode(MsgpackEncoder().encode(result))
    if returned != {
        "session_id": "canary",
        "profile_sha256": "a" * 64,
        "model_revision": "b" * 40,
        "hidden_size": 4096,
    }:
        raise RuntimeError("checkpoint_named_rpc_canary_failed")
    return {
        "scope": "CPU native MessagePack and WorkerWrapperBase with collaborator worker",
        "named_rpc_roundtrip": True,
        "insecure_serialization_enabled": False,
    }


SETTLING_SCENARIOS = ("settlement_capture", "settlement_resume")
# Pinned MiniCPM-o 4.5 tts_config (revision eb4141de): hidden 768, 6,562 audio tokens and 4,096
# positions; the codec slot and penalty windows are the engine's 16-code defaults.
TALKER_MODEL = {
    "hidden_size": 768,
    "num_audio_tokens": 6562,
    "codec_window": 16,
    "penalty_window": 16,
    "max_condition_rows": 4096,
}
STAGE_COMPONENT_TIMEOUT_S = 12
CLOSING_SCENARIOS = (*SETTLING_SCENARIOS, "closure_resume")


async def capture_components(orchestrator, request_ids: list[str]) -> dict:
    """Call implemented native utilities under their real keep-pause, returning metadata only."""
    session_id = orchestrator.session_manager._state_barrier_session
    if not session_id:
        raise RuntimeError("checkpoint_capture_requires_pause")
    orchestrator._require_exclusive_state_control(session_id)
    runner = orchestrator.session_manager.runners[session_id]
    if runner.state_barrier.phase != "paused":
        raise RuntimeError("checkpoint_capture_requires_confirmed_pause")
    pool = next(pool for pool in orchestrator.stage_pools if pool.stage_id == 0)
    binding_results = await pool.collective_rpc(
        replica_id=0,
        method="semaphore_validation_binding",
        timeout=4,
        args=(
            session_id,
            os.environ["SEMA_CHECKPOINT_PROFILE_SHA256"],
            os.environ["SEMA_CHECKPOINT_MODEL_REVISION"],
        ),
    )
    if type(binding_results) is not list or len(binding_results) != 1:
        raise RuntimeError("checkpoint_binding_ack_missing")
    binding = binding_results[0]
    settlement = None
    scenario = os.environ.get("SEMA_CHECKPOINT_SCENARIO")
    utility = pool.clients[0].call_utility_async
    evidence = {}
    if scenario in CLOSING_SCENARIOS:
        # Read-only boundary record in every closing arm, so passing and failing arms compare.
        readiness = await utility("omni_stage0_settlement_readiness", request_ids, binding)
        evidence["before"] = readiness.get("evidence")
        if not readiness.get("ready"):
            raise RuntimeError(readiness.get("refusal") or "checkpoint_boundary_not_ready")
    if scenario == "closure_resume":
        # Control arm: identical turn closure and pause, never settled or captured.
        orchestrator._require_exclusive_state_control(session_id)
        return {
            "components": {},
            "host_settlement": None,
            "boundary_evidence": evidence,
            "all_stage_checkpoint": False,
            "target_restore_exercised": False,
        }
    if scenario in SETTLING_SCENARIOS:
        settlement = await orchestrator.settle_dedicated_session(session_id, request_ids, binding)
        after = await utility("omni_stage0_settlement_readiness", request_ids, binding)
        evidence["after_settlement"] = after.get("evidence")
    reports = {}
    # The settle-only A/B arm isolates settlement from capture; it never claims capture.
    names = () if scenario == "settlement_resume" else ("stage0", "ar_kv", "ar_request")
    for name in names:
        # Capture refusal is a failed check, never a successful empty checkpoint.
        try:
            result = await asyncio.wait_for(
                pool.clients[0].call_utility_async(
                    f"omni_capture_{name}_component",
                    request_ids,
                    binding,
                ),
                timeout=12,
            )
            data = result["component"]
            if not isinstance(data, bytes) or hashlib.sha256(data).hexdigest() != result["sha256"]:
                raise RuntimeError("checkpoint_component_commitment_mismatch")
            if any(
                result.get(key) is not False
                for key in ("checkpoint_supported", "admission_eligible", "target_installed")
            ):
                raise RuntimeError("checkpoint_component_capability_claim")
            reports[name] = {
                "status": "pass",
                "bytes": len(data),
                "sha256": result["sha256"],
                "scope": result["scope"],
            }
        except Exception as exc:
            reports[name] = {"status": "fail", "error_type": type(exc).__name__, "error": str(exc)}
            # A timed-out capture may still be executing; do not resume or dispatch more work.
            if isinstance(exc, TimeoutError):
                raise
            break
    extra = {}
    if scenario == "settlement_capture":
        extra = await stage_components(orchestrator, request_ids, binding)
    orchestrator._require_exclusive_state_control(session_id)
    return {
        "components": reports,
        "host_settlement": settlement,
        "boundary_evidence": evidence,
        "all_stage_checkpoint": False,
        "target_restore_exercised": False,
        **extra,
    }


async def stage_components(orchestrator, request_ids: list[str], binding: dict) -> dict:
    """Talker state, KV and request, Code2Wav evidence and request at one settled boundary.

    Value-free request shapes are recorded too.

    Each call is recorded with its outcome and never stops the others; the probe fails the run at
    the end when any did not pass. A timed-out call may still be running, so it stops dispatch.
    """
    pools = {pool.stage_id: pool for pool in orchestrator.stage_pools}
    talker = {
        "session_id": binding.get("session_id"),
        "profile_sha256": binding.get("profile_sha256"),
        "model_revision": binding.get("model_revision"),
        **TALKER_MODEL,
    }
    code2wav = {
        "session_id": binding.get("session_id"),
        "profile_sha256": binding.get("profile_sha256"),
        "model_revision": binding.get("model_revision"),
        "num_audio_tokens": TALKER_MODEL["num_audio_tokens"],
    }
    calls = (
        ("talker_state", 1, "omni_capture_talker_component", (request_ids, talker)),
        ("talker_kv", 1, "omni_capture_talker_kv_component", (request_ids, talker)),
        ("talker_request", 1, "omni_capture_talker_request_component", (request_ids, talker)),
        ("code2wav", 2, "omni_code2wav_boundary", (request_ids, binding.get("model_revision"))),
        (
            "code2wav_request",
            2,
            "omni_capture_code2wav_request_component",
            (request_ids, code2wav),
        ),
    )
    components, shapes = {}, {}
    for key, stage, method, args in calls:
        try:
            result = await asyncio.wait_for(
                pools[stage].clients[0].call_utility_async(method, *args),
                timeout=STAGE_COMPONENT_TIMEOUT_S,
            )
            components[key] = _stage_receipt(key, result)
        except Exception as exc:
            components[key] = {
                "status": "fail",
                "error_type": type(exc).__name__,
                "error": str(exc)[:1024],
            }
            if isinstance(exc, TimeoutError):
                raise
    for stage in (1, 2):
        try:
            shapes[str(stage)] = await asyncio.wait_for(
                pools[stage]
                .clients[0]
                .call_utility_async("omni_describe_native_requests", request_ids),
                timeout=STAGE_COMPONENT_TIMEOUT_S,
            )
        except Exception as exc:
            shapes[str(stage)] = {
                "status": "fail",
                "error_type": type(exc).__name__,
                "error": str(exc)[:1024],
            }
            if isinstance(exc, TimeoutError):
                raise
    return {"stage_components": components, "native_request_shapes": shapes}


def _stage_receipt(key: str, result: dict) -> dict:
    """Metadata only: digest-checked byte counts, never component bytes; evidence for Code2Wav."""
    if key == "code2wav":
        evidence = result.get("evidence") if type(result) is dict else None
        ok = (
            type(evidence) is dict
            and evidence.get("request_state_absent") is True
            and evidence.get("prefetch_absent") is True
        )
        return {
            "status": "pass" if ok else "fail",
            "request_state_absent": (evidence or {}).get("request_state_absent"),
            "prefetch_absent": (evidence or {}).get("prefetch_absent"),
            "prompt_key_present": isinstance((evidence or {}).get("prompt_key"), str),
        }
    data = result.get("component") if type(result) is dict else None
    if not isinstance(data, bytes) or hashlib.sha256(data).hexdigest() != result.get("sha256"):
        raise RuntimeError("checkpoint_component_commitment_mismatch")
    if any(
        result.get(k) is not False
        for k in ("checkpoint_supported", "admission_eligible", "target_installed")
    ):
        raise RuntimeError("checkpoint_component_capability_claim")
    return {
        "status": "pass",
        "bytes": len(data),
        "sha256": result["sha256"],
        "scope": result["scope"],
    }


def install(cls) -> None:
    """Wrap only the diagnostic call, leaving all production guards and utilities intact."""
    original = cls.inspect_session_state

    async def inspect(self, request_ids):
        session_id = self.session_manager._state_barrier_session
        capture = bool(
            session_id
            and self.session_manager.runners[session_id].state_barrier.phase == "paused"
            and os.environ.get("SEMA_CHECKPOINT_SCENARIO") != "resident_baseline"
        )
        settling = os.environ.get("SEMA_CHECKPOINT_SCENARIO") in SETTLING_SCENARIOS
        try:
            inventory = await original(self, request_ids)
            inventory_error = None
        except Exception as exc:
            # Sweep mode: a read-only diagnostic's own size limit must not hide independent
            # capture/resume evidence. The report keeps the failure and the probe fails the run.
            if not (capture and settling) or "state_inventory_" not in str(exc):
                raise
            inventory_error = str(exc)[:1024]
            inventory = {"stages": [], "native_inventory_error": inventory_error}
        if capture:
            if settling and inventory_error is None:
                require_pending_samples(inventory, pending=True)
            inventory["validation_capture"] = await capture_components(self, request_ids)
            if settling and inventory_error is None:
                after = await original(self, request_ids)
                require_pending_samples(after, pending=False)
                inventory["validation_capture"]["real_cuda_pending_owner_before"] = True
                inventory["validation_capture"]["pending_owner_drained_after"] = True
            elif settling:
                inventory["validation_capture"]["real_cuda_pending_owner_before"] = "unverified"
                inventory["validation_capture"]["pending_owner_drained_after"] = "unverified"
        return inventory

    cls.inspect_session_state = inspect


def require_pending_samples(inventory: dict, *, pending: bool) -> None:
    """Require actual loaded-model CUDA work, then its absence under the same native pause."""
    stages = [stage for stage in inventory.get("stages", []) if stage.get("stage_id") == 0]
    if len(stages) != 1:
        raise RuntimeError("checkpoint_settlement_stage0_inventory_missing")
    stage = stages[0]
    roots = [
        root for root in stage.get("roots", []) if root.get("owner") == "stage0.pending_samples"
    ]
    if len(roots) != 1:
        raise RuntimeError("checkpoint_settlement_pending_root_missing")
    nodes = stage["nodes"]
    node = nodes[roots[0]["node"]]
    if not pending:
        if node.get("kind") != "NoneType":
            raise RuntimeError("checkpoint_settlement_pending_owner_not_drained")
        return
    if node.get("kind") != "owner" or node.get("schema") != "_MiniCPMO45PendingSamples":
        raise RuntimeError("checkpoint_settlement_requires_real_pending_owner")
    event = nodes[node["fields"]["event"]]
    host = nodes[node["fields"]["host"]]
    if (
        event.get("schema") != "torch.cuda.streams.Event"
        or host.get("kind") != "tensor"
        or host.get("dtype") != "torch.int64"
        or host.get("shape") != [1, 3]
    ):
        raise RuntimeError("checkpoint_settlement_requires_real_cuda_event_and_host_samples")
