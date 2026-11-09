"""Loopback-only, token-protected control bridge for one disposable validation server."""

import hmac
import json
import os
import sys

_FLAGS = ("true", "false", "other")
_TOKEN_CLASSES = (
    "none",
    "other",
    "unclassified",
    "listen",
    "chunk_eos",
    "chunk_tts_eos",
    "turn_eos",
    "tts_bos",
    "text",
    "negative",
)
_LATCH_STATE = {
    "current_turn_ended": _FLAGS,
    "pending_speech_response_open": _FLAGS,
    "pending_speech_context": _FLAGS,
    "pending_terminator": _TOKEN_CLASSES,
    "last_terminator": _TOKEN_CLASSES,
}

_READABLE_SAMPLE_FIELDS = {
    "event",
    "readable",
    "final",
    "raw",
    "hit",
    "stage2",
    "force_listen",
    "speech",
    "turn_ended_after_commit",
}


def _valid_pending_sample(sample) -> bool:
    """Accept only the declared non-blocking sample classification, never raw ids or payloads."""
    if sample is None:
        return True
    events = ("absent", "complete", "incomplete", "unavailable")
    if type(sample) is not dict or sample.get("event") not in events:
        return False
    if sample.get("readable") is False:
        return set(sample) == {"event", "readable"}
    return (
        sample.get("readable") is True
        and sample["event"] in ("absent", "complete")
        and set(sample) == _READABLE_SAMPLE_FIELDS
        and sample["final"] in _TOKEN_CLASSES
        and sample["raw"] in _TOKEN_CLASSES
        and all(type(sample[key]) is bool for key in ("hit", "stage2", "force_listen"))
        and sample["turn_ended_after_commit"] in (*_FLAGS, "unavailable")
        and sample["speech"] in _FLAGS
    )


def _valid_latch(latch) -> bool:
    return (
        type(latch) is dict
        and set(latch) == {*_LATCH_STATE, "pending_sample"}
        and all(
            type(latch[key]) is str and latch[key] in allowed
            for key, allowed in _LATCH_STATE.items()
        )
        and _valid_pending_sample(latch["pending_sample"])
    )


def worker_readiness_failure(message: str | None) -> dict | None:
    """Decode only the bounded primitive diagnostic carried by native utility failures."""
    marker = "stage0_capture_model_work_pending:"
    if not isinstance(message, str) or marker not in message:
        return None
    payload = message.split(marker, 1)[1]
    if len(payload) > 1024:
        return None
    try:
        report = json.loads(payload)
    except ValueError:
        return None
    fields = {
        "execute_model_idle",
        "turn_ended",
        "staged_prefill_absent",
        "pending_samples_allowed_or_absent",
        "prefetch_empty_declared_dict",
        "idle_listening",
    }
    if (
        type(report) is not dict
        or set(report) not in ({"phase", "readiness"}, {"phase", "readiness", "latch"})
        or report["phase"]
        not in (
            "capture_check",
            "settlement_precheck",
            "settlement_initial",
            "settlement_fenced",
            "settlement_committed",
        )
        or type(report["readiness"]) is not dict
        or set(report["readiness"]) != fields
        or any(type(value) is not bool for value in report["readiness"].values())
        or all(report["readiness"].values())
        or ("latch" in report)
        != (
            report["readiness"]["turn_ended"] is False
            or report["readiness"]["idle_listening"] is False
        )
        or ("latch" in report and not _valid_latch(report["latch"]))
    ):
        return None
    decoded = {
        "phase": report["phase"],
        "readiness": report["readiness"],
        "reasons": sorted(key for key, ready in report["readiness"].items() if not ready),
    }
    if "latch" in report:
        decoded["latch"] = report["latch"]
    return decoded


async def describe_control(operation, rejection_type: type[Exception]) -> dict:
    """Preserve native reason-coded rejections instead of turning expected faults into HTTP 500."""
    try:
        result = await operation
    except rejection_type as exc:
        report = {
            "ok": False,
            "error_code": exc.code,
            "error_message": str(exc),
            "barrier": None,
            "inventory": None,
        }
    else:
        report = {
            "ok": result.ok,
            "error_code": result.error_code,
            "error_message": result.error_message,
            "barrier": result.state_barrier,
            "inventory": result.state_inventory,
        }
    if report["ok"] is False:
        diagnostic = worker_readiness_failure(report["error_message"])
        if diagnostic is not None:
            report["worker_readiness_failure"] = diagnostic
    return report


async def bridge_canary() -> dict:
    """Exercise real FastAPI/HTTP and native exception types on CPU before another GPU allocation.

    The engine response is a declared collaborator, not evidence of running native controls.
    """
    from types import SimpleNamespace
    from uuid import uuid4

    import httpx
    from fastapi import FastAPI
    from vllm_omni.engine.duplex.messages import DuplexSessionError

    async def query(session_id, *, expected_lease_generation, **kwargs):
        if expected_lease_generation != 1:
            raise DuplexSessionError("Session generation changed", code="stale_generation")
        return SimpleNamespace(
            ok=True,
            error_code=None,
            error_message=None,
            state_barrier={"phase": "running"},
            state_inventory=None,
        )

    app = FastAPI()
    engine = SimpleNamespace(query_session_state_async=query)
    handle = SimpleNamespace(session_id="cpu-bridge", lease_generation=1)
    omni = SimpleNamespace(
        engine=engine, get_session=lambda sid: handle if sid == handle.session_id else None
    )
    app.state.openai_serving_duplex = SimpleNamespace(_omni=omni)
    server = SimpleNamespace(build_openai_app=lambda *a, **kw: app)
    old_token = os.environ.get("SEMA_CHECKPOINT_TOKEN")
    token = uuid4().hex
    os.environ["SEMA_CHECKPOINT_TOKEN"] = token
    try:
        install_bridge(server)
        server.build_openai_app()
        transport = httpx.ASGITransport(app=app, raise_app_exceptions=False)
        async with httpx.AsyncClient(transport=transport, base_url="http://127.0.0.1") as client:
            body = {"session_id": "cpu-bridge", "action": "query"}
            denied = await client.post("/_checkpoint/control", json=body)
            if denied.status_code != 403:
                raise RuntimeError("checkpoint_bridge_auth_canary_failed")
            headers = {"x-checkpoint-token": token}
            good = await client.post("/_checkpoint/control", json=body, headers=headers)
            stale = await client.post(
                "/_checkpoint/control", json={**body, "stale_lease": True}, headers=headers
            )
            if good.status_code != 200 or good.json().get("ok") is not True:
                raise RuntimeError("checkpoint_bridge_query_canary_failed")
            if (
                stale.status_code != 200
                or stale.json().get("ok") is not False
                or stale.json().get("error_code") != "stale_generation"
            ):
                raise RuntimeError("checkpoint_bridge_rejection_canary_failed")
    finally:
        if old_token is None:
            os.environ.pop("SEMA_CHECKPOINT_TOKEN", None)
        else:
            os.environ["SEMA_CHECKPOINT_TOKEN"] = old_token
    return {
        "scope": "CPU HTTP bridge with native error class and collaborator engine",
        "query_success": True,
        "positive_generation_refusal": True,
        "unauthorized_refused": True,
    }


def install_bridge(api_server) -> None:
    """Expose trusted Python controls in this test process, with no public port mapping."""
    from fastapi import HTTPException, Request
    from vllm_omni.engine.duplex.messages import DuplexSessionError

    original = api_server.build_openai_app
    token = os.environ["SEMA_CHECKPOINT_TOKEN"]

    def build(*args, **kwargs):
        app = original(*args, **kwargs)

        async def control(request: Request):
            if request.client.host not in {"127.0.0.1", "::1"} or not hmac.compare_digest(
                request.headers.get("x-checkpoint-token", ""), token
            ):
                raise HTTPException(status_code=403)
            body = await request.json()
            if type(body) is not dict or set(body) - {
                "session_id",
                "action",
                "operation_id",
                "generation",
                "stale_lease",
            }:
                raise HTTPException(status_code=400)
            omni = app.state.openai_serving_duplex._omni
            handle = omni.get_session(body.get("session_id"))
            if handle is None:
                raise HTTPException(status_code=404)
            # Use a positive noncurrent generation. Generation zero tests input
            # validation, not the engine's actual generation-fencing branch.
            lease = (
                handle.lease_generation + 1 if body.get("stale_lease") else handle.lease_generation
            )
            kwargs = {"expected_lease_generation": lease, "timeout": 45}
            action = body.get("action")
            if action == "query":
                operation = omni.engine.query_session_state_async(handle.session_id, **kwargs)
            elif action == "pause":
                operation = omni.engine.quiesce_session_async(
                    handle.session_id,
                    operation_id=body["operation_id"],
                    expected_state_generation=body["generation"],
                    **kwargs,
                )
            elif action == "resume":
                operation = omni.engine.resume_generation_async(
                    handle.session_id,
                    operation_id=body["operation_id"],
                    state_generation=body["generation"],
                    **kwargs,
                )
            elif action == "inspect":
                operation = omni.engine.inspect_session_state_async(handle.session_id, **kwargs)
            else:
                raise HTTPException(status_code=400)
            return await describe_control(operation, DuplexSessionError)

        app.add_api_route(
            "/_checkpoint/control", control, methods=["POST"], include_in_schema=False
        )
        return app

    api_server.build_openai_app = build


def main() -> None:
    """Run the native CLI after installing only a trusted test control bridge."""
    from vllm_omni.entrypoints.cli.main import main as native_main
    from vllm_omni.entrypoints.openai import api_server

    if "--host" not in sys.argv or sys.argv[sys.argv.index("--host") + 1] != "127.0.0.1":
        raise ValueError("checkpoint_server_requires_loopback")
    install_bridge(api_server)
    native_main()


if __name__ == "__main__":
    main()
