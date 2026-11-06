"""Weights-free CUDA gate: installed native code, tiny fixtures, one cheap GPU allocation."""

import argparse
import asyncio
import importlib
import importlib.metadata
import json
import os
import sys
import time
import traceback
from pathlib import Path
from types import SimpleNamespace
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT))

SECONDS = 120
STARTUP_SECONDS = 60
RESERVATION_USD = 0.10
MODULE = "vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_omni"


def native_imports() -> tuple[object, dict]:
    """Import whole installed modules, without AST extraction or model construction."""
    from infra.validation.checkpoint_hooks import binding_transport_canary
    from infra.validation.checkpoint_job import sha

    module = importlib.import_module(MODULE)
    return module, {
        "installed_model_module_sha256": sha(Path(module.__file__).read_bytes()),
        "versions": {
            name: importlib.metadata.version(name)
            for name in ("torch", "vllm", "vllm-omni", "transformers")
        },
        "native_named_rpc": binding_transport_canary(),
    }


def cuda_cases(module) -> dict:
    """Use real CUDA streams/events/RNG and native commit with callback collaborators."""
    import torch

    if not torch.cuda.is_available() or torch.cuda.device_count() != 1:
        raise RuntimeError("one_cuda_device_required")
    name = torch.cuda.get_device_name(0)
    expected = os.environ.get("SEMA_COMPONENT_GPU", "L4")
    if expected not in {"L4", "A10"} or expected not in name:
        raise RuntimeError("expected_cheap_gpu_no_hardware_upgrade")
    torch.cuda.reset_peak_memory_stats()
    stream = torch.cuda.Stream()
    copies = []
    for dtype in (torch.float32, torch.bfloat16):
        with torch.cuda.stream(stream):
            original = torch.arange(128, device="cuda", dtype=dtype).reshape(8, 16)
            view = original[:, ::2]  # Exercise a strided view, not only contiguous fixtures.
            host = torch.empty(view.shape, dtype=dtype, pin_memory=True)
            host.copy_(view, non_blocking=True)
            copied = host.to("cuda", non_blocking=True)
            done = torch.cuda.Event()
            done.record(stream)
        done.synchronize()
        if not host.is_pinned() or not torch.equal(view, copied):
            raise RuntimeError("pinned_copy_roundtrip_mismatch")
        copies.append(str(dtype))

    cases = []
    commit = module.MiniCPMO45OmniForConditionalGeneration._commit_minicpmo45_duplex_pending_samples
    for stage2, hit in ((True, 0), (True, 1), (False, 0)):
        calls = []
        saved_sessions, saved_payloads = {99: "saved"}, {99: {"saved": True}}
        observer = SimpleNamespace(
            _minicpmo45_duplex_row_sessions=saved_sessions,
            _minicpmo45_duplex_row_payloads=saved_payloads,
        )

        def generation(row, token, *, owner=observer, recorded=calls):
            if owner._minicpmo45_duplex_row_sessions != {2: "component"}:
                raise RuntimeError("pending_row_binding_not_installed")
            recorded.append(["generation", row, token])

        def terminator(row, token, token_ids, *, recorded=calls):
            if token_ids != {"end": 13}:
                raise RuntimeError("terminator_binding_mismatch")
            recorded.append(["terminator", row, token])

        observer._record_minicpmo45_duplex_generation_token = generation
        observer._record_minicpmo45_duplex_terminator = terminator
        generator = torch.Generator(device="cuda").manual_seed(1234)
        before = generator.get_state().clone()
        # Use the actual native Philox-offset rewind, not a substitute callback.
        rewind_native = module._generator_rewind(generator)

        def rewind(native=rewind_native, recorded=calls):
            native()
            recorded.append(["rewind"])

        with torch.cuda.stream(stream):
            if stage2:
                torch.rand(8, device="cuda", generator=generator)
            device = torch.tensor([[13, 7, hit]], device="cuda", dtype=torch.int64)
            host = torch.empty((1, 3), dtype=torch.int64, pin_memory=True)
            host.copy_(device, non_blocking=True)
            event = torch.cuda.Event()
            event.record(stream)
        after = generator.get_state().clone()
        pending = module._MiniCPMO45PendingSamples(
            host=host,
            event=event,
            row_idxs=[2],
            stage2=[stage2],
            rewinds={0: rewind},
            token_ids={"end": 13},
            row_sessions={2: "component"},
            row_payloads={2: {}},
        )
        observer._minicpmo45_duplex_pending_samples = pending
        torch.cuda.synchronize()
        if calls or observer._minicpmo45_duplex_pending_samples is not pending:
            raise RuntimeError("device_fence_unexpectedly_committed_host_state")
        commit(observer, session_ids={"foreign"})
        if calls or observer._minicpmo45_duplex_pending_samples is not pending:
            raise RuntimeError("foreign_session_mutated_pending_batch")
        commit(observer, session_ids={"component"})
        expected = (
            [["rewind"]] if stage2 and hit else [["generation", 2, 7]] if stage2 else []
        ) + [["terminator", 2, 13]]
        if calls != expected or observer._minicpmo45_duplex_pending_samples is not None:
            raise RuntimeError("native_host_commit_mismatch")
        if not torch.equal(generator.get_state(), before if stage2 and hit else after):
            raise RuntimeError("private_cuda_rng_mismatch")
        if (
            observer._minicpmo45_duplex_row_sessions is not saved_sessions
            or observer._minicpmo45_duplex_row_payloads is not saved_payloads
        ):
            raise RuntimeError("saved_binding_not_restored")
        commit(observer, session_ids={"component"})
        if calls != expected:
            raise RuntimeError("duplicate_host_commit")
        cases.append({"stage2": stage2, "hit": hit, "status": "pass", "callbacks": calls})
    torch.cuda.synchronize()
    return {
        "device": name,
        "torch_cuda": torch.version.cuda,
        "pinned_strided_roundtrip_dtypes": copies,
        "native_deferred_commit_cases": cases,
        "peak_allocated_bytes": torch.cuda.max_memory_allocated(),
        "callback_state": "explicit collaborator; no loaded model or scheduler",
        "real_cuda_event": True,
        "real_native_philox_rewind": True,
    }


def job(phase: str, run_id: str) -> dict:
    """Attest exact installed source before importing it; never load weights or contact a hub."""
    from infra.validation.checkpoint_job import install_overlay

    result = {"run_id": run_id, "phase": phase, "status": "fail"}
    started = time.monotonic()
    try:
        result["attestation"] = install_overlay()
        module, result["imports"] = native_imports()
        from infra.validation.component_kv import check_kv_components

        result["kv_components"] = check_kv_components("cuda" if phase == "cuda" else "cpu")
        if phase == "cuda":
            result["cuda"] = cuda_cases(module)
        result["status"] = "pass"
    except Exception as exc:
        result.update(
            error_type=type(exc).__name__, error=str(exc), traceback=traceback.format_exc()
        )
    result["elapsed_s"] = round(time.monotonic() - started, 3)
    Path(f"/tmp/cuda-components-{run_id}-{phase}.json").write_text(json.dumps(result, indent=2))
    return result


def execute(sandbox, phase: str, run_id: str) -> dict:
    """Retrieve an invocation-bound final report, including remote startup failures."""
    process = sandbox.exec(
        "python",
        "/work/semaphore/infra/validation/cuda_components.py",
        phase,
        "--run-id",
        run_id,
        timeout=90,
    )
    stdout, stderr = process.stdout.read(), process.stderr.read()
    code = process.wait()
    read = sandbox.exec("cat", f"/tmp/cuda-components-{run_id}-{phase}.json", timeout=5)
    raw = read.stdout.read()
    if read.wait() != 0:
        raise RuntimeError("component_report_missing:" + (stdout + stderr)[-4000:])
    report = json.loads(raw)
    if report.get("run_id") != run_id or report.get("phase") != phase:
        raise RuntimeError("component_report_identity_mismatch")
    if (code == 0) != (report.get("status") == "pass"):
        raise RuntimeError("component_exit_report_mismatch")
    return report


def create_sandbox(*args, **kwargs):
    """Bound placement separately from runtime; caller cleans up by unique invocation tags."""
    import modal

    async def scheduled():
        return await asyncio.wait_for(
            modal.Sandbox.create.aio(*args, **kwargs), timeout=STARTUP_SECONDS
        )

    return asyncio.run(scheduled())


def launch(payload: bytes, ledger: Path, ceiling: float, output: Path, evidence: dict) -> dict:
    """Reserve once, gate GPU on CPU success, terminate owned containers, and never retry."""
    import modal

    from infra.validation.checkpoint import PINS, reserve_budget, upload

    if output.exists():
        raise ValueError("component_report_exists_choose_a_new_output_path")
    gpu = evidence.get("gpu", "L4")
    reservation_usd = 0.15 if gpu == "A10" else RESERVATION_USD
    if gpu not in {"A10", "L4"}:
        raise ValueError("unsupported_component_gpu")
    if not os.environ.get("MODAL_TOKEN_ID") or not os.environ.get("MODAL_TOKEN_SECRET"):
        raise ValueError("Modal credentials required in environment")
    reservation = reserve_budget(ledger, ceiling, reservation_usd, True)
    report = {**evidence, "reservation_id": reservation, "status": "fail", "phases": []}
    run_id = uuid4().hex
    try:
        client = modal.Client.from_credentials(
            os.environ["MODAL_TOKEN_ID"], os.environ["MODAL_TOKEN_SECRET"]
        )
        app = modal.App.lookup("semaphoreinf-gpu-validation", create_if_missing=True, client=client)
        image = modal.Image.from_registry(PINS["engine_image"]).run_commands(
            "uv pip install --python /usr/bin/python3 librosa==0.11.0 "
            "HyperPyYAML==1.2.2 ruamel.yaml==0.18.16",
            "uv pip install --python /usr/bin/python3 --no-deps stepaudio2-minicpmo==0.1.1",
        )
        for phase in ("cpu", "cuda"):
            sandbox = None
            result = {"phase": phase, "status": "fail"}
            tags = {"semaphore_component_run": run_id, "phase": phase}
            try:
                print(f"Starting weights-free {phase} component gate", flush=True)
                sandbox = create_sandbox(
                    "sleep",
                    "infinity",
                    app=app,
                    client=client,
                    image=image,
                    gpu=gpu if phase == "cuda" else None,
                    cpu=(2, 2),
                    memory=(8192, 8192),
                    timeout=SECONDS,
                    idle_timeout=60,
                    block_network=True,
                    tags=tags,
                    env={
                        "HF_HUB_OFFLINE": "1",
                        "TRANSFORMERS_OFFLINE": "1",
                        "HF_HUB_DISABLE_TELEMETRY": "1",
                        "VLLM_ALLOW_INSECURE_SERIALIZATION": "0",
                        "SEMA_COMPONENT_GPU": gpu,
                    },
                )
                upload(sandbox, payload)
                result = execute(sandbox, phase, run_id)
                if phase == "cuda" and result.get("attestation") != report["phases"][0].get(
                    "attestation"
                ):
                    result.update(status="fail", error="cpu_gpu_source_attestation_mismatch")
            except (Exception, KeyboardInterrupt) as exc:
                result.update(status="fail", error_type=type(exc).__name__, error=str(exc))
            finally:
                # Creation may queue a container before returning its handle.
                # Cancel only containers belonging to this invocation and phase.
                try:
                    owned = (
                        [sandbox]
                        if sandbox is not None
                        else list(modal.Sandbox.list(tags=tags, client=client))
                    )
                    result["owned_sandbox_ids"] = [s.object_id for s in owned]
                    for owned_sandbox in owned:
                        owned_sandbox.terminate(wait=True)
                    result["sandbox_terminated"] = True
                    if sandbox is not None:
                        result["sandbox_id"] = sandbox.object_id
                except Exception as exc:
                    result.update(status="fail", sandbox_terminated=False, cleanup_error=str(exc))
                report["phases"].append(result)
                output.parent.mkdir(parents=True, exist_ok=True)
                output.write_text(json.dumps(report, indent=2) + "\n")
            print(f"{phase} component gate: {result['status']}", flush=True)
            if result["status"] != "pass":
                break
        if len(report["phases"]) == 2 and all(p["status"] == "pass" for p in report["phases"]):
            report["status"] = "pass"
    except Exception as exc:
        report.update(error_type=type(exc).__name__, error=str(exc))
    finally:
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_text(json.dumps(report, indent=2) + "\n")
    return report


def main() -> None:
    """Choose an offline plan or one CUDA gate after recorded-budget checks."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("plan", "run", "cpu", "cuda"))
    parser.add_argument("--run-id")
    parser.add_argument("--source", type=Path, default=Path("/tmp/semaphore-engine-v032-review"))
    parser.add_argument("--ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json")
    parser.add_argument("--ceiling", type=float, default=49.05)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--gpu", choices=("L4", "A10"), default="L4")
    args = parser.parse_args()
    if args.phase in ("cpu", "cuda"):
        if not args.run_id or not args.run_id.isalnum():
            parser.error("job phase requires an alphanumeric invocation identity")
        result = job(args.phase, args.run_id)
    else:
        from infra.validation.checkpoint import build_bundle

        payload, evidence = build_bundle(args.source)
        evidence.update(
            scope="weights_free_cuda_components_only",
            gpu=args.gpu,
            cpu_timeout_s=SECONDS,
            gpu_timeout_s=SECONDS,
            placement_timeout_s=STARTUP_SECONDS,
            reserved_compute_usd=0.15 if args.gpu == "A10" else RESERVATION_USD,
            no_retries=True,
            model_weights_loaded=False,
            model_serving_tested=False,
            settlement_provider_qualified=False,
            qualification_complete=False,
        )
        result = (
            evidence
            if args.phase == "plan"
            else launch(
                payload,
                args.ledger,
                args.ceiling,
                args.output or ROOT / "docs/verification" / f"cuda-components-{uuid4().hex}.json",
                evidence,
            )
        )
    print(json.dumps(result, indent=2))
    if result.get("status") == "fail":
        raise SystemExit(1)


if __name__ == "__main__":
    main()
