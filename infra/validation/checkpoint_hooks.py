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
    reports = {}
    for name in ("stage0", "ar_kv", "ar_request"):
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
    orchestrator._require_exclusive_state_control(session_id)
    return {"components": reports, "all_stage_checkpoint": False, "target_restore_exercised": False}


def install(cls) -> None:
    """Wrap only the diagnostic call, leaving all production guards and utilities intact."""
    original = cls.inspect_session_state

    async def inspect(self, request_ids):
        inventory = await original(self, request_ids)
        session_id = self.session_manager._state_barrier_session
        if (
            session_id
            and self.session_manager.runners[session_id].state_barrier.phase == "paused"
            and os.environ.get("SEMA_CHECKPOINT_SCENARIO") != "resident_baseline"
        ):
            inventory["validation_capture"] = await capture_components(self, request_ids)
        return inventory

    cls.inspect_session_state = inspect
