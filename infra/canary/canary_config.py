"""The canary's configuration: environments, reference apps, SLOs and spend limits (ADR-145).

Everything a run is allowed to touch is named here and checked once, before any side effect.
"""

from __future__ import annotations

import json
import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

CONFIG_PATH = Path(__file__).resolve().parent / "canary.json"
# The Semafore engine catalog (ADR-149) the CLI embeds; a reference app may name an engine.
ENGINE_CATALOG = Path(__file__).resolve().parents[2] / "pkg" / "engines" / "catalog.json"
APP_NAME = re.compile(r"^canary-[a-z0-9][a-z0-9-]{0,40}$")
ORG_ID = re.compile(r"^org_[0-9a-f]{64}$")
HF_REPOSITORY = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$")
HF_COMMIT = re.compile(r"^[0-9a-f]{40}$")
SHA256 = re.compile(r"^[0-9a-f]{64}$")
CLI_ROLES = ("candidate", "published")
REQUEST_KINDS = ("websocket", "http")
BUILD_MODES = ("docker", "remote", "inline")
FAULTS = ("worker-kill", "lease-expiry", "api-restart")
# The API restart affects every organization in the environment, not only the canary's.
SHARED_IMPACT_FAULTS = frozenset({"api-restart"})
# Deadlines the worst-case cost estimate adds to every app's ready timeout.
REQUEST_BUDGET_S = 300
TEARDOWN_BUDGET_S = 900
# How the canary gives machines back after each app:
# - "suspend": `app suspend`, confirmed when the API reports traffic_phase "suspended" (no session
#   and no allocation left). Needs only deploy:write, so it works with today's service keys; the
#   apps (and their sessions:mint keys) persist, and each run redeploys over the suspended app.
# - "delete": `app delete --wait`, confirmed by the API's "deleted" phase. Service keys cannot
#   delete apps today (DeleteOrgApp needs manage), and deleting an app revokes its session keys,
#   so this mode needs an API change first (ADR-145); a refused delete falls back to suspend.
TEARDOWN_MODES = ("suspend", "delete")


class ConfigError(ValueError):
    """The configuration is unusable; nothing was run."""


@dataclass(frozen=True)
class Slo:
    """One threshold: `max` seconds; `enforce` fails the gate, otherwise it is report-only."""

    max_s: float
    enforce: bool


@dataclass(frozen=True)
class WeightFile:
    """One file of a pinned weight manifest."""

    path: str
    size: int
    sha256: str


@dataclass(frozen=True)
class AppConfig:
    """One reference app."""

    key: str
    name: str
    enabled: bool
    template: str
    build: str
    gpu_type: str
    gpu_count: int
    deploy_with: tuple[str, ...]
    read_with: tuple[str, ...]
    ready_timeout_s: int
    request_kind: str
    request: dict[str, Any]
    slo: dict[str, Slo]
    spec_overrides: dict[str, Any] = field(default_factory=dict)
    hf_repository: str = ""
    hf_revision: str = ""
    weight_files: tuple[WeightFile, ...] = ()
    # A catalog engine (ADR-149) the app's app.json names in place of an image.
    engine: str = ""

    @property
    def uses_gpu(self) -> bool:
        return self.gpu_count > 0

    @property
    def weights_pinned(self) -> bool:
        return bool(self.hf_revision and self.weight_files)


@dataclass(frozen=True)
class EnvCanary:
    """The canary's settings for one environment."""

    name: str
    enabled: bool
    canary_org: str
    api_origin: str
    key_parameter_prefix: str
    results_bucket: str
    apps: tuple[str, ...]
    faults: tuple[str, ...]
    max_run_usd: float
    max_gpu_runs_per_day: int
    nebius_cluster_prefix: str
    teardown: str = "suspend"


@dataclass(frozen=True)
class CanaryConfig:
    """The whole file."""

    environments: dict[str, EnvCanary]
    apps: dict[str, AppConfig]
    gpu_hourly_usd: dict[str, float]
    cpu_hourly_usd: float
    published_cli_origin: str
    poll_interval_s: float

    def environment(self, name: str) -> EnvCanary:
        if name not in self.environments:
            raise ConfigError(f"no canary settings for environment {name!r}")
        return self.environments[name]

    def apps_for(self, env: EnvCanary, only: tuple[str, ...] = ()) -> list[AppConfig]:
        keys = only or env.apps
        unknown = [key for key in keys if key not in self.apps]
        if unknown:
            raise ConfigError(f"unknown canary apps {unknown}")
        return [self.apps[key] for key in keys if self.apps[key].enabled]

    def hourly_usd(self, app: AppConfig) -> float:
        if not app.uses_gpu:
            return self.cpu_hourly_usd
        if app.gpu_type not in self.gpu_hourly_usd:
            raise ConfigError(f"{app.key}: no hourly price for GPU {app.gpu_type}")
        return self.gpu_hourly_usd[app.gpu_type] * app.gpu_count


def _require(condition: bool, message: str) -> None:
    if not condition:
        raise ConfigError(message)


def _slos(key: str, raw: dict) -> dict[str, Slo]:
    slos = {}
    for name, value in raw.items():
        _require(
            name in ("ready_s", "first_request_s", "recovery_s") or name.startswith("phase:"),
            f"{key}: unknown SLO {name}",
        )
        _require(
            isinstance(value.get("max"), int | float) and value["max"] > 0,
            f"{key}: SLO {name} needs max > 0",
        )
        slos[name] = Slo(float(value["max"]), bool(value.get("enforce", False)))
    return slos


def _app(key: str, raw: dict) -> AppConfig:
    name = raw.get("name", "")
    _require(bool(APP_NAME.match(name)), f"{key}: app name {name!r} must match {APP_NAME.pattern}")
    gpu = raw.get("gpu") or {}
    gpu_count = int(gpu.get("count", 0))
    _require(0 <= gpu_count <= 8, f"{key}: gpu count must be 0-8")
    template = raw.get("template", "")
    _require(template in ("echo", "llm"), f"{key}: template must be echo or llm")
    build = raw.get("build", "docker" if template == "echo" else "inline")
    _require(build in BUILD_MODES, f"{key}: build must be one of {BUILD_MODES}")
    _require(
        template == "echo" or build == "inline",
        f"{key}: the llm starter has no Dockerfile; use build inline",
    )
    deploy_with = tuple(raw.get("deploy_with", ["candidate"]))
    read_with = tuple(raw.get("read_with", []))
    _require(
        bool(deploy_with) and set(deploy_with + read_with) <= set(CLI_ROLES),
        f"{key}: deploy_with/read_with must name {CLI_ROLES}",
    )
    kind = raw.get("request", {}).get("kind", "")
    _require(kind in REQUEST_KINDS, f"{key}: request kind must be one of {REQUEST_KINDS}")
    overrides = raw.get("spec_overrides", {})
    scaling = overrides.get("scaling", {})
    # Bounded spend: a canary app never asks for more than one replica.
    _require(
        scaling.get("max_replicas", 1) == 1 and scaling.get("min_warm", 1) <= 1,
        f"{key}: canary apps run at most one replica",
    )
    _require(
        "name" not in overrides and "gpu" not in overrides,
        f"{key}: set name and gpu outside spec_overrides",
    )
    engine = raw.get("engine", "")
    if engine:
        _check_engine(key, engine, template, gpu.get("type", ""), deploy_with, overrides)
    weights = raw.get("weights") or {}
    hub = weights.get("huggingface") or {}
    files = tuple(
        WeightFile(f["path"], int(f["size"]), f["sha256"]) for f in weights.get("files", [])
    )
    if hub:
        _require(
            bool(HF_REPOSITORY.match(hub.get("repository", ""))),
            f"{key}: bad Hugging Face repository",
        )
        _require(
            hub.get("revision", "") == "" or bool(HF_COMMIT.match(hub["revision"])),
            f"{key}: Hugging Face revision must be a full commit hash",
        )
        for item in files:
            _require(
                bool(SHA256.match(item.sha256)) and item.size > 0 and ".." not in item.path,
                f"{key}: bad weight file {item.path}",
            )
    timeout = int(raw.get("ready_timeout_s", 900))
    _require(60 <= timeout <= 4 * 3600, f"{key}: ready_timeout_s must be 60-14400")
    return AppConfig(
        key=key,
        name=name,
        enabled=bool(raw.get("enabled", True)),
        template=template,
        build=build,
        gpu_type=gpu.get("type", "") if gpu_count else "",
        gpu_count=gpu_count,
        deploy_with=deploy_with,
        read_with=read_with,
        ready_timeout_s=timeout,
        request_kind=kind,
        request=dict(raw["request"]),
        slo=_slos(key, raw.get("slo", {})),
        spec_overrides=overrides,
        hf_repository=hub.get("repository", ""),
        hf_revision=hub.get("revision", ""),
        weight_files=files,
        engine=engine,
    )


def _check_engine(
    key: str, engine: str, template: str, gpu_type: str, deploy_with: tuple, overrides: dict
) -> None:
    """A canary engine is a published catalog entry for the app's GPU, deployed by a CLI that
    resolves engines (the candidate: a published CLI may predate them)."""
    catalog = json.loads(ENGINE_CATALOG.read_text())
    entry = next((e for e in catalog.get("engines", []) if e.get("ref") == engine), None)
    _require(entry is not None, f"{key}: engine {engine!r} is not in the engine catalog")
    _require(bool(entry.get("image")), f"{key}: engine {engine} is not published yet")
    _require(template == "llm", f"{key}: an engine runs the llm starter")
    _require(
        gpu_type in entry.get("gpu_types", []),
        f"{key}: engine {engine} is not tested on {gpu_type or 'CPU'}",
    )
    _require(deploy_with == ("candidate",), f"{key}: an engine app deploys with the candidate CLI")
    _require(
        "image" not in overrides and "engine" not in overrides,
        f"{key}: set engine outside spec_overrides, and no image with it",
    )


def _environment(name: str, raw: dict) -> EnvCanary:
    org = raw.get("canary_org", "")
    _require(org == "" or bool(ORG_ID.match(org)), f"{name}: canary_org must be an org_<64 hex> ID")
    faults = tuple(raw.get("faults", []))
    _require(set(faults) <= set(FAULTS), f"{name}: unknown fault cases")
    _require(
        name != "prod" or not set(faults) & SHARED_IMPACT_FAULTS,
        "prod may not enable faults that affect other organizations",
    )
    prefix = raw.get("key_parameter_prefix", f"/semaphore/{name}/canary")
    _require(
        prefix.startswith(f"/semaphore/{name}/"),
        f"{name}: key parameters must live under /semaphore/{name}/",
    )
    origin = raw.get("api_origin", "")
    _require(origin == "" or origin.startswith("https://"), f"{name}: api_origin must be https")
    teardown = raw.get("teardown", "suspend")
    _require(teardown in TEARDOWN_MODES, f"{name}: teardown must be one of {TEARDOWN_MODES}")
    return EnvCanary(
        name=name,
        enabled=bool(raw.get("enabled", False)),
        canary_org=org,
        api_origin=origin.rstrip("/"),
        key_parameter_prefix=prefix,
        results_bucket=raw.get("results_bucket", ""),
        apps=tuple(raw.get("apps", [])),
        faults=faults,
        max_run_usd=float(raw.get("max_run_usd", 10)),
        max_gpu_runs_per_day=int(raw.get("max_gpu_runs_per_day", 4)),
        nebius_cluster_prefix=raw.get("nebius_cluster_prefix", f"{name}-"),
        teardown=teardown,
    )


def parse(raw: dict) -> CanaryConfig:
    """Validate the configuration document."""
    _require(raw.get("schema_version") == 1, "canary config schema_version must be 1")
    apps = {key: _app(key, value) for key, value in raw.get("apps", {}).items()}
    names = [app.name for app in apps.values()]
    _require(len(names) == len(set(names)), "canary app names must be unique")
    environments = {
        name: _environment(name, value) for name, value in raw.get("environments", {}).items()
    }
    for env in environments.values():
        _require(
            set(env.apps) <= set(apps),
            f"{env.name}: unknown apps {sorted(set(env.apps) - set(apps))}",
        )
    prices = {k: float(v) for k, v in raw.get("gpu_hourly_usd", {}).items()}
    origin = raw.get("published_cli_origin", "https://get.semafore.app")
    _require(origin.startswith("https://"), "published_cli_origin must be https")
    return CanaryConfig(
        environments=environments,
        apps=apps,
        gpu_hourly_usd=prices,
        cpu_hourly_usd=float(raw.get("cpu_hourly_usd", 0.0208)),
        published_cli_origin=origin.rstrip("/"),
        poll_interval_s=float(raw.get("poll_interval_s", 5)),
    )


def load(path: Path = CONFIG_PATH) -> CanaryConfig:
    return parse(json.loads(path.read_text()))
