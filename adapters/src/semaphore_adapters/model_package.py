"""Model packages: how a customer's model is described to the platform (plan 10, M1).

One validated JSON document per model says which pinned engine and deploy config to launch, on
how many GPUs, the session template, the declared capabilities, the continuity tier and how a
finished session's resources are released. Platform code reads packages; it never branches on a
model's name. Unsupported behaviour is declared, not faked.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from enum import StrEnum
from pathlib import Path
from typing import Any, Literal, Self

from pydantic import BaseModel, ConfigDict, Field, ValidationError, model_validator

from semaphore_adapters.state_tiers import ContinuityTier

__all__ = [
    "LAUNCH_PLAN_FIELDS",
    "ModelPackage",
    "PackageError",
    "ReleaseMode",
    "engine_config",
    "launch_plan",
    "load_package",
    "load_package_text",
    "serve_command",
]

# Exactly the JSON fields of Go's agent.EngineLaunch (asserted by tests on both sides).
LAUNCH_PLAN_FIELDS = (
    "argv",
    "env",
    "health_url",
    "gpus",
    "startup_timeout_s",
    "baseline_tolerance_mib",
    "baseline_wait_s",
    "release_mode",
)

PACKAGE_LIMIT_BYTES = 64 * 1024
TEMPLATE_LIMIT_BYTES = 16 * 1024
_SHA1 = r"^[0-9a-f]{40}$"
_SHA256 = r"^[0-9a-f]{64}$"


class PackageError(ValueError):
    """A package is missing, unpinned, inconsistent or unsafe; the reason names the field."""


class ReleaseMode(StrEnum):
    """How the platform reclaims a finished session's engine resources."""

    # The engine proves session owners are gone (an independent native census).
    NATIVE_VERIFIED = "native_verified"
    # No native proof: stop the dedicated engine process, confirm the GPU returned to its
    # baseline, relaunch from the package, then free capacity. Model-neutral and honest.
    PROCESS_RESTART = "process_restart"


class _Strict(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)


class ModelIdentity(_Strict):
    id: str = Field(pattern=r"^[A-Za-z0-9][\w.-]*/[\w.-]+$", max_length=128)
    revision: str = Field(pattern=_SHA1)


class DeployConfig(_Strict):
    """Either a config bundled with the pinned engine, or a repository file pinned by digest."""

    bundled: str | None = Field(default=None, pattern=r"^[\w.-]+\.ya?ml$")
    path: str | None = Field(default=None, pattern=r"^[\w./-]+\.(?:json|ya?ml)$", max_length=256)
    sha256: str | None = Field(default=None, pattern=_SHA256)

    @model_validator(mode="after")
    def _one_source(self) -> Self:
        bundled = self.bundled is not None
        pinned_file = self.path is not None and self.sha256 is not None
        if bundled == pinned_file or (self.path is None) != (self.sha256 is None):
            raise ValueError("deploy_config_requires_bundled_name_or_pinned_path")
        if self.path is not None and (".." in Path(self.path).parts or self.path.startswith("/")):
            raise ValueError("deploy_config_path_must_be_repository_relative")
        return self


class EngineSpec(_Strict):
    image: str = Field(pattern=r"^[\w./-]+@sha256:[0-9a-f]{64}$")
    commit: str = Field(pattern=_SHA1)
    deploy_config: DeployConfig
    # Experimental engine patches the package needs, by manifest path; None for a stock engine.
    patch_manifest: str | None = Field(default=None, pattern=r"^[\w./-]+\.json$")
    gpus: int = Field(ge=1, le=8)
    gpu_type: str = Field(pattern=r"^[A-Za-z0-9-]{2,32}$")


class SessionSpec(_Strict):
    template: dict[str, Any]
    turn_policy: Literal["model_native", "client_commit", "server_vad"]
    # Whether the model accepts operator-supplied reference voice audio at session open.
    reference_voice: bool


class Capabilities(_Strict):
    """Declared engine-side behaviour; the runner still checks what the engine reports."""

    model_native_turn_policy: bool
    barge_in: bool
    playback_ack: bool
    session_resume: bool
    audio_truncate: bool


class ReleaseSpec(_Strict):
    mode: ReleaseMode
    verifier: str | None = Field(default=None, pattern=r"^[A-Za-z_][\w.]*$")

    @model_validator(mode="after")
    def _verifier_matches_mode(self) -> Self:
        if (self.mode is ReleaseMode.NATIVE_VERIFIED) != (self.verifier is not None):
            raise ValueError("native_verified_release_requires_a_verifier_and_only_it")
        return self


class ModelPackage(_Strict):
    """Everything the platform needs to serve one model, with no model-specific code."""

    schema_version: Literal[1]
    name: str = Field(pattern=r"^[a-z0-9][a-z0-9-]{0,63}$")
    description: str = Field(max_length=512)
    model: ModelIdentity
    engine: EngineSpec
    session: SessionSpec
    capabilities: Capabilities
    continuity: ContinuityTier
    release: ReleaseSpec

    @model_validator(mode="after")
    def _template_matches_declarations(self) -> Self:
        template = self.session.template
        if len(json.dumps(template).encode()) > TEMPLATE_LIMIT_BYTES:
            raise ValueError("session_template_too_large")
        if template.get("model") != self.model.id:
            raise ValueError("template_model_must_equal_model_id")
        if template.get("playback_commit_policy") != "ack_only":
            raise ValueError("ack_only_playback_policy_required")
        if "ref_audio" in template:
            # Voice audio is operator-owned deployment input, never part of a package.
            raise ValueError("reference_voice_audio_must_not_be_embedded")
        extra = template.get("extra_body") or {}
        if not isinstance(extra, dict):
            raise ValueError("template_extra_body_must_be_an_object")
        native = self.session.turn_policy == "model_native"
        if native != self.capabilities.model_native_turn_policy:
            raise ValueError("turn_policy_must_match_declared_model_native_turn_policy")
        if not native and extra.get("auto_response"):
            raise ValueError("turn_policy_without_model_native_turns_cannot_auto_respond")
        return self


def _reason(error: ValidationError) -> str:
    parts = []
    for item in error.errors():
        location = ".".join(str(part) for part in item["loc"])
        parts.append(f"{location}: {item['msg']}" if location else item["msg"])
    return "invalid_package: " + "; ".join(parts)


def load_package_text(text: str) -> ModelPackage:
    """Validate one package document; refusals name the offending field."""
    if len(text.encode()) > PACKAGE_LIMIT_BYTES:
        raise PackageError("package_too_large")
    try:
        data = json.loads(text)
    except json.JSONDecodeError as exc:
        raise PackageError("invalid_package: not JSON") from exc
    try:
        return ModelPackage.model_validate(data)
    except ValidationError as exc:
        raise PackageError(_reason(exc)) from exc


def load_package(path: str | Path) -> ModelPackage:
    """Read a bounded package file."""
    with Path(path).open("rb") as stream:
        raw = stream.read(PACKAGE_LIMIT_BYTES + 1)
    if len(raw) > PACKAGE_LIMIT_BYTES:
        raise PackageError("package_too_large")
    return load_package_text(raw.decode())


def engine_config(package: ModelPackage, engine_url: str) -> dict[str, Any]:
    """The runner's existing ``--engine-config`` document, derived only from the package."""
    return {
        "engine_url": engine_url,
        "engine_revision": package.engine.commit,
        "model_revision": package.model.revision,
        "session": json.loads(json.dumps(package.session.template)),
    }


def serve_command(
    package: ModelPackage, *, model_path: str, port: int, deploy_config_path: str
) -> list[str]:
    """Launch the package's engine on loopback; the caller resolves the deploy config file."""
    return [
        "vllm",
        "serve",
        model_path,
        "--omni",
        "--host",
        "127.0.0.1",
        "--port",
        str(port),
        "--served-model-name",
        package.model.id,
        "--trust-remote-code",
        "--revision",
        package.model.revision,
        "--deploy-config",
        deploy_config_path,
    ]


def _check_deploy_config(package: ModelPackage, deploy_config_path: str) -> None:
    source = package.engine.deploy_config
    path = Path(deploy_config_path)
    if source.bundled is not None and path.name != source.bundled:
        raise PackageError("deploy_config_does_not_match_the_bundled_name")
    if source.sha256 is not None:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        if digest != source.sha256:
            raise PackageError("deploy_config_digest_mismatch")


def launch_plan(
    package: ModelPackage,
    *,
    model_path: str,
    port: int,
    deploy_config_path: str,
    gpus: list[str],
    startup_timeout_s: int = 900,
    baseline_tolerance_mib: int = 512,
    baseline_wait_s: int = 60,
) -> dict[str, Any]:
    """The agent's ``--engine-launch`` plan for a process-restart package (plan 10, M2)."""
    if package.release.mode is not ReleaseMode.PROCESS_RESTART:
        raise PackageError("launch_plan_requires_process_restart_release")
    if len(gpus) != package.engine.gpus or len(set(gpus)) != len(gpus):
        raise PackageError("launch_plan_gpu_count_must_match_the_package")
    if not 1 <= port <= 65535:
        raise PackageError("launch_plan_port_out_of_range")
    _check_deploy_config(package, deploy_config_path)
    command = serve_command(
        package, model_path=model_path, port=port, deploy_config_path=deploy_config_path
    )
    plan = {
        "argv": command,
        # The deploy config numbers devices from zero within this visible set.
        "env": [f"CUDA_VISIBLE_DEVICES={','.join(gpus)}"],
        "health_url": f"http://127.0.0.1:{port}/health",
        "gpus": list(gpus),
        "startup_timeout_s": startup_timeout_s,
        "baseline_tolerance_mib": baseline_tolerance_mib,
        "baseline_wait_s": baseline_wait_s,
        "release_mode": package.release.mode.value,
    }
    assert tuple(plan) == LAUNCH_PLAN_FIELDS
    return plan


def main(argv: list[str] | None = None) -> int:
    """``launch-plan``: write the agent's launch plan and engine config from one package."""
    parser = argparse.ArgumentParser(prog="python -m semaphore_adapters.model_package")
    sub = parser.add_subparsers(dest="command", required=True)
    plan = sub.add_parser("launch-plan")
    plan.add_argument("--package", type=Path, required=True)
    plan.add_argument("--model-path", required=True)
    plan.add_argument("--deploy-config", required=True)
    plan.add_argument("--gpus", required=True, help="comma-separated GPU indexes or UUIDs")
    plan.add_argument("--port", type=int, default=8099)
    plan.add_argument("--out-launch", type=Path, required=True)
    plan.add_argument("--out-engine", type=Path, required=True)
    args = parser.parse_args(argv)
    package = load_package(args.package)
    launch = launch_plan(
        package,
        model_path=args.model_path,
        port=args.port,
        deploy_config_path=args.deploy_config,
        gpus=[item for item in args.gpus.split(",") if item],
    )
    args.out_launch.write_text(json.dumps(launch, indent=2) + "\n")
    url = f"ws://127.0.0.1:{args.port}/v1/realtime"
    args.out_engine.write_text(json.dumps(engine_config(package, url), indent=2) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
