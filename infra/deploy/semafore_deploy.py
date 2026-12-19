"""Deploy Semafore to its permanent stage and prod environments.

    python3 infra/deploy/semafore_deploy.py state                  # once: the Terraform state bucket
    python3 infra/deploy/semafore_deploy.py infra   --env stage    # create or update the environment
    python3 infra/deploy/semafore_deploy.py build                  # build a release from this checkout
    python3 infra/deploy/semafore_deploy.py boot    --env stage    # once per environment: first boot
    python3 infra/deploy/semafore_deploy.py release --env stage    # roll a release out, host by host
    python3 infra/deploy/semafore_deploy.py status  --env stage
    python3 infra/deploy/semafore_deploy.py logs    --env prod --id req_...   # operator lookup

A release is one Linux binary (API, console, gateway, controller and worker agent) plus the
database migrations. `release` uploads it, publishes the worker agent so GPU workers download it
at boot, renews the gateway certificate, and restarts the hosts one at a time, waiting for each
to be healthy again. It never regenerates an environment's secrets. AWS credentials come from
AWS_PROFILE (or the CI role); boot also needs SEMA_AUTH0_CLIENT_SECRET and Nebius sign-in.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from functools import cached_property
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "infra/validation"))
sys.path.insert(0, str(Path(__file__).resolve().parent))

import release_gate  # noqa: E402
from staging_nebius import NEBIUS_DRIVER_CUDA_MAX  # noqa: E402

ACCOUNT = "014498623375"
REGION = "eu-north-1"
TERRAFORM = ROOT / "infra/terraform"
RELEASES = ROOT / "dist/releases"
# Pinned infrastructure inputs that do not change per release: the RDS trust bundle and the
# console's ClickHouse image (from the last qualified hosted release).
INFRA_ASSETS = ROOT / "dist/m0-h100-assets-20261213"
GPU_PROFILE = ROOT / "infra/worker-ami/gpu/h100.json"
# The public download host (CloudFront over the site bucket's get/ prefix).
SITE_BUCKET = "semafore-site-014498623375"
DOWNLOAD_ORIGIN = "https://get.semafore.app"
# Workers boot from this image only for its NVIDIA driver, Docker and container toolkit; the
# agent itself is downloaded at boot from DOWNLOAD_ORIGIN and checked against the release hash.
NEBIUS_GPU_IMAGE = "computeimage-e00q00k3ynmtj8rs8k"
NEBIUS_SERVICE_ACCOUNT = Path.home() / ".config/semaphore/nebius/controller-sa.json"
AWS_CPU_PRICE_MICROS = 20800  # t3.small, eu-north-1 on-demand
AWS_CPU_CAP = 4
CPU_RUNTIME_IMAGES: dict[str, str] = {"stage": "ami-08c47c596d5b5187d"}
CA_DAYS = 3650
GATEWAY_CERT_DAYS = 30
ROLL_ORDER = ("relay", "relay-b", "analytics", "api", "api-b", "controller", "controller-b",
              "gateway-a", "gateway-b")
HEALTH_TIMEOUT_S = 600

NEBIUS = {
    "controller_service_account": "serviceaccount-e00txs1ygf4hhjpqxr",
    "bucket": "nebius-controller-artifacts",
    "project": "project-e00grpdppr00rfn67esey8",
    "tenant": "tenant-e00m5gz4brmqv4maec",
    "region": "eu-north1",
    "subnet": "vpcsubnet-e00brjgpz749kg4r52",
    "network": "vpcnetwork-e00kskh1g1q5y9qfpq",
    "worker_service_account": "serviceaccount-e00cr8zx214mm31x8b",
    "platform": "gpu-h100-sxm",
    "preset": "1gpu-16vcpu-200gb",
    # ADR-150: weights and the image land on the boot disk, so its write bandwidth bounds a cold
    # start. Network SSD at 120 GiB wrote 60 MiB/s; five 93 GiB non-replicated units write
    # 410 MiB/s and read 550 MiB/s. Eight workers (the eu-north1 instance quota) fit the 4 TiB
    # non-replicated disk quota.
    "disk_gib": 465,
    "disk_type": "network_ssd_non_replicated",
    "registry": "registry-e00pte19fe1b9448k3",
    "price_micros": 4500000,
    "cap": 1,
    "gpu": {"type": "H100", "count": 1},
    "gpu_profile_path": "/opt/semaphore/gpu-profile.json",
    "gpu_profile_sha256": "fb85f3d4b8757346d7168440c9aebb49b77711368ee1c3324bc89d769ae0de8b",
    "serving_check": "local",
    "image_id": NEBIUS_GPU_IMAGE,
}

AUTH0 = {
    "oidc_issuer": "https://dev-18svoczficsp84yk.us.auth0.com/",
    "oidc_client_id": "BIpbeeiRSU8pUndmTBbR3MmmULFw51YO",
    "oidc_connections": {"email": "email"},
    "oidc_open_signup": True,
}


@dataclass(frozen=True)
class EnvConfig:
    name: str
    gateway_count: int
    nebius_cap: int
    pilot_subjects: tuple[str, ...]

    @property
    def terraform(self) -> Path:
        return TERRAFORM / "envs" / self.name


ENVS = {
    "stage": EnvConfig("stage", gateway_count=1, nebius_cap=1, pilot_subjects=()),
    # Prod may rent as many H100s at once as the Nebius quota allows (8); apps scale themselves.
    "prod": EnvConfig("prod", gateway_count=2, nebius_cap=8, pilot_subjects=()),
}


def log(message: str) -> None:
    print(f"[{datetime.now().strftime('%H:%M:%S')}] {message}", file=sys.stderr, flush=True)


def sha256(path: Path) -> str:
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def run(command: list[str], *, cwd: Path = ROOT, env: dict | None = None, stdin: bytes | None = None,
        timeout: int = 3600, capture: bool = True) -> str:
    """Run one command; fail with its stderr, never its stdin."""
    result = subprocess.run(
        command, cwd=cwd, env=env, input=stdin, timeout=timeout,
        stdout=subprocess.PIPE if capture else None, stderr=subprocess.PIPE if capture else None,
    )
    if result.returncode != 0:
        detail = (result.stderr or b"").decode(errors="replace")[-2000:] if capture else ""
        raise RuntimeError(f"{command[0]} {command[1] if len(command) > 1 else ''} failed: {detail}")
    return (result.stdout or b"").decode() if capture else ""


def aws(*args: str, stdin: bytes | None = None, timeout: int = 600) -> str:
    return run(["aws", "--region", REGION, "--output", "json", *args], stdin=stdin, timeout=timeout)


# -- release ---------------------------------------------------------------------------------


@dataclass(frozen=True)
class Release:
    directory: Path
    version: str
    agent_sha256: str
    cli_sha256: str

    @property
    def agent(self) -> Path:
        return self.directory / "sema-linux"

    @property
    def cli(self) -> Path:
        return self.directory / "sema-cli"

    @property
    def agent_url(self) -> str:
        return f"{DOWNLOAD_ORIGIN}/agent/{self.agent_sha256}/sema-linux-amd64"

    @staticmethod
    def load(directory: Path) -> "Release":
        manifest = json.loads((directory / "release.json").read_text())
        release = Release(directory, manifest["version"], manifest["agent_sha256"], manifest["cli_sha256"])
        if sha256(release.agent) != release.agent_sha256 or sha256(release.cli) != release.cli_sha256:
            raise ValueError(f"release {directory} does not match its manifest")
        return release


def git_version() -> str:
    commit = run(["git", "rev-parse", "--short=12", "HEAD"]).strip()
    dirty = run(["git", "status", "--porcelain", "--untracked-files=no", "--", ".", ":!sema-app"]).strip()
    return f"{commit}-dirty" if dirty else commit


def build(output: Path | None = None) -> Release:
    """Build the console, the Linux server/agent binary and a host CLI for certificate tools."""
    version = git_version()
    output = output or RELEASES / version
    if output.exists():
        shutil.rmtree(output)
    output.mkdir(parents=True)
    log(f"building release {version}")
    console = ROOT / "console"
    if not (console / "node_modules").is_dir():
        run(["npm", "ci", "--prefix", str(console)], capture=False)
    run(["npm", "run", "build", "--prefix", str(console)], capture=False)
    linux = {**os.environ, "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"}
    base = ["go", "build", "-trimpath", "-buildvcs=false", "-ldflags", f"-X main.cliVersion={version}"]
    run([*base, "-tags", "console", "-o", str(output / "sema-linux"), "./cmd/sema-app"], env=linux)
    run([*base, "-o", str(output / "sema-cli"), "./cmd/sema-app"])
    manifest = {
        "version": version,
        "built_at": datetime.now(UTC).isoformat(timespec="seconds"),
        "agent_sha256": sha256(output / "sema-linux"),
        "cli_sha256": sha256(output / "sema-cli"),
    }
    (output / "release.json").write_text(json.dumps(manifest, indent=2) + "\n")
    log(f"release {version} in {output.relative_to(ROOT)} (agent {manifest['agent_sha256'][:12]})")
    return Release.load(output)


def latest_release() -> Release:
    candidates = sorted(RELEASES.glob("*/release.json"), key=lambda p: p.stat().st_mtime)
    if not candidates:
        raise SystemExit("no release built yet: run `semafore_deploy.py build` first")
    return Release.load(candidates[-1].parent)


def publish_agent(release: Release) -> None:
    """Publish the worker agent at a content-addressed public URL GPU workers download at boot."""
    key = f"get/agent/{release.agent_sha256}/sema-linux-amd64"
    aws("s3", "cp", "--only-show-errors", "--content-type", "application/octet-stream",
        "--cache-control", "public, max-age=31536000, immutable",
        str(release.agent), f"s3://{SITE_BUCKET}/{key}")
    with urllib.request.urlopen(urllib.request.Request(release.agent_url, method="HEAD"), timeout=30) as r:
        if r.status != 200:
            raise RuntimeError(f"published agent not reachable at {release.agent_url}")
    log(f"worker agent published at {release.agent_url}")


# -- environment -----------------------------------------------------------------------------


@dataclass
class Environment:
    """A permanent environment: its Terraform outputs and the AWS calls the bootstrap needs."""

    config: EnvConfig
    outputs: dict = field(default_factory=dict)
    # Read by infra/validation/staging_boot.bootstrap_staging.
    persistent: bool = True
    ca_days: int = CA_DAYS
    gateway_cert_days: int = GATEWAY_CERT_DAYS

    @property
    def run_id(self) -> str:
        return self.config.name

    @property
    def work(self) -> Path:
        path = ROOT / "dist/envs" / self.config.name
        path.mkdir(parents=True, exist_ok=True, mode=0o700)
        return path

    def aws(self, *args: str, stdin: bytes | None = None, timeout: int = 600) -> str:
        return aws(*args, stdin=stdin, timeout=timeout)

    def tf(self, *args: str, capture: bool = True) -> str:
        return run(["terraform", f"-chdir={self.config.terraform}", *args], timeout=7200, capture=capture)

    @cached_property
    def worker_image(self) -> str:
        """The stock Amazon Linux 2023 AMI CPU workers boot: the one the hosts already run."""
        return current_relay_ami(self) or relay_ami()

    def load_outputs(self) -> dict:
        self.tf("init", "-input=false")
        self.outputs = json.loads(self.tf("output", "-json", "platform"))
        return self.outputs

    def ssm(self, instance: str, command: str, timeout: int = 900) -> str:
        sent = json.loads(self.aws(
            "ssm", "send-command", "--document-name", "AWS-RunShellScript",
            "--instance-ids", instance,
            "--parameters", json.dumps({"commands": [command], "executionTimeout": [str(timeout)]}),
            "--timeout-seconds", "600",
        ))["Command"]["CommandId"]
        deadline = time.monotonic() + timeout + 60
        while time.monotonic() < deadline:
            time.sleep(3)
            try:
                result = json.loads(self.aws(
                    "ssm", "get-command-invocation", "--command-id", sent, "--instance-id", instance))
            except RuntimeError:
                continue
            if result["Status"] in ("Pending", "InProgress", "Delayed"):
                continue
            if result["Status"] != "Success":
                raise RuntimeError(f"{instance}: {result['Status']}: "
                                   f"{result.get('StandardErrorContent', '')[-1500:]}")
            return result.get("StandardOutputContent", "")
        raise TimeoutError(f"{instance}: SSM command {sent} did not finish")

    def parameter(self, name: str) -> str | None:
        try:
            return json.loads(self.aws(
                "ssm", "get-parameter", "--name", f"/semaphore/{self.run_id}/{name}",
                "--with-decryption"))["Parameter"]["Value"]
        except RuntimeError as error:
            if "ParameterNotFound" in str(error):
                return None
            raise

    def put_parameter(self, name: str, value: str) -> None:
        self.aws("ssm", "put-parameter", "--name", f"/semaphore/{self.run_id}/{name}",
                 "--type", "SecureString", "--overwrite", "--value", "file:///dev/stdin",
                 stdin=value.encode())

    def nodes(self) -> dict[str, str]:
        """Role host name -> instance ID, in rollout order."""
        found = {"relay": self.outputs["turn_instance_id"]}
        # A second relay (hardening E15) is listed under outputs["relays"].
        found.update({name: relay["instance_id"] for name, relay in self.outputs.get("relays", {}).items()
                      if name != "relay"})
        found.update({name: host["instance_id"] for name, host in self.outputs["services"].items()})
        return {name: found[name] for name in ROLL_ORDER if name in found}

    @property
    def api_origin(self) -> str:
        return self.outputs["control_settings"]["api_origin"]


def inputs_for(env: Environment, release: Release) -> dict:
    """The bootstrap inputs bootstrap_staging reads, for a permanent environment."""
    return {
        **AUTH0,
        "oidc_pilot_subjects": list(env.config.pilot_subjects),
        "run_id": env.run_id,
        "region": REGION,
        "account_id": ACCOUNT,
        "agent_sha256": release.agent_sha256,
        "cli_sha256": release.cli_sha256,
        "rds_ca_sha256": sha256(INFRA_ASSETS / "rds-ca.pem"),
        "clickhouse_sha256": sha256(INFRA_ASSETS / "clickhouse.tar"),
        "worker_app_port": 18080,
        "worker_instance_type": "t3.small",
        "worker_hourly_cost_micros": NEBIUS["price_micros"],
        "capacity": {"gateway_count": env.config.gateway_count},
        "terraform": {"central_service_logs": True},
        "admission_mode": "go",
        "nebius": {**NEBIUS, "cap": env.config.nebius_cap, "agent_url": release.agent_url},
        # A fresh bootstrap and a rolling release select the same CPU image.
        "aws_cpu_worker": {
            "image": CPU_RUNTIME_IMAGES.get(env.run_id) or env.worker_image,
            "prepared_runtime": bool(CPU_RUNTIME_IMAGES.get(env.run_id)),
            "price_micros": AWS_CPU_PRICE_MICROS, "agent_url": release.agent_url, "cap": AWS_CPU_CAP,
        },
    }


class BootRun:
    """The `run` object staging_boot.bootstrap_staging expects."""

    def __init__(self, env: Environment, release: Release):
        self.env, self.inputs, self.outputs = env, inputs_for(env, release), env.outputs
        self.binary, self.work, self.plan = release.agent, env.work, {}
        self.persistent, self.ca_days = True, CA_DAYS
        self.gateway_cert_days = GATEWAY_CERT_DAYS

    def aws(self, *args, stdin=None, timeout=600):
        return self.env.aws(*args, stdin=stdin, timeout=timeout)

    def ssm(self, instance, command, timeout=900):
        return self.env.ssm(instance, command, timeout=timeout)


# -- commands --------------------------------------------------------------------------------


def cmd_state(_args) -> None:
    state = TERRAFORM / "state"
    run(["terraform", f"-chdir={state}", "init", "-input=false"], capture=False)
    run(["terraform", f"-chdir={state}", "apply"], capture=False, timeout=1800)


def relay_ami() -> str:
    return json.loads(aws(
        "ssm", "get-parameter", "--name",
        "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64",
    ))["Parameter"]["Value"]


def cmd_infra(args) -> None:
    env = Environment(ENVS[args.env])
    env.tf("init", "-input=false", capture=False)
    ami = args.relay_ami or current_relay_ami(env) or relay_ami()
    env.tf("apply", f"-var=relay_ami={ami}", *(["-auto-approve"] if args.yes else []), capture=False)


def current_relay_ami(env: Environment) -> str | None:
    """Keep the AMI the hosts already run, so a later apply never replaces live hosts."""
    try:
        state = json.loads(env.tf("show", "-json"))
    except RuntimeError:
        return None
    for module in state.get("values", {}).get("root_module", {}).get("child_modules", []):
        for resource in module.get("resources", []):
            if resource["type"] == "aws_instance" and resource["name"] == "service":
                return resource["values"]["ami"]
    return None


def cmd_build(args) -> None:
    build(Path(args.out) if args.out else None)


def cmd_boot(args) -> None:
    import staging_boot
    import staging_nebius

    env = Environment(ENVS[args.env])
    env.load_outputs()
    if env.parameter("api-runtime") is not None:
        raise SystemExit(f"{args.env} is already booted; use `release` to update it")
    secret = os.environ.pop("SEMA_AUTH0_CLIENT_SECRET", "")
    if not secret:
        raise SystemExit("set SEMA_AUTH0_CLIENT_SECRET (the Auth0 application secret) for first boot")
    release = Release.load(Path(args.release)) if args.release else latest_release()
    publish_agent(release)
    boot = BootRun(env, release)
    for name in ROLL_ORDER:
        if name in env.nodes():
            wait_online(env, env.nodes()[name])
    state_path = env.work / "nebius-state.json"

    def save(state: dict) -> None:
        state_path.write_text(json.dumps(state, indent=2))

    log("creating the Nebius worker group and controller access key")
    fleet = staging_nebius.boot_fleet(
        staging_nebius.nebius_cli,
        inputs=boot.inputs,
        outputs=env.outputs,
        expires_at=datetime.now(UTC) + timedelta(days=365),
        service_account=NEBIUS_SERVICE_ACCOUNT.read_text(),
        save_state=save,
    )
    env.aws("s3", "cp", "--only-show-errors", str(state_path),
            f"s3://{env.outputs['artifact_bucket']}/state/nebius-state.json")
    staging_boot.bootstrap_staging(
        boot,
        cli=release.cli,
        rds_ca=INFRA_ASSETS / "rds-ca.pem",
        clickhouse=INFRA_ASSETS / "clickhouse.tar",
        worker_ami=CPU_RUNTIME_IMAGES.get(env.run_id) or env.worker_image,
        oidc_secret=secret,
        fleet=fleet,
    )
    secret = ""
    wait_targets(env)
    record(env, release)
    log(f"{args.env} is up at {env.api_origin}")


def wait_online(env: Environment, instance: str) -> None:
    deadline = time.monotonic() + HEALTH_TIMEOUT_S
    while time.monotonic() < deadline:
        nodes = json.loads(env.aws(
            "ssm", "describe-instance-information", "--filters",
            f"Key=InstanceIds,Values={instance}"))["InstanceInformationList"]
        if any(node["PingStatus"] == "Online" for node in nodes):
            return
        time.sleep(5)
    raise TimeoutError(f"{instance} never registered with SSM")


def wait_targets(env: Environment) -> None:
    """Wait until every load balancer target is healthy."""
    deadline = time.monotonic() + HEALTH_TIMEOUT_S
    pending = dict(env.outputs["target_groups"])
    while pending and time.monotonic() < deadline:
        for name, arn in list(pending.items()):
            health = json.loads(env.aws("elbv2", "describe-target-health", "--target-group-arn", arn))
            states = [t["TargetHealth"]["State"] for t in health["TargetHealthDescriptions"]]
            if states and all(state == "healthy" for state in states):
                del pending[name]
        if pending:
            time.sleep(5)
    if pending:
        raise TimeoutError(f"targets not healthy: {sorted(pending)}")


# Optional provider catalog fields this checkout's binary reads. Older binaries refuse unknown
# catalog fields, so the release record names them and a rollback to a release that does not
# list one sets it aside and restores stock CPU boot for older agents.
CATALOG_FEATURES = ("disk_type", "cuda", "prepared_runtime")
CUDA_FACTS = "cuda-facts.json"


def record(env: Environment, release: Release, **extra) -> None:
    """Remember which release the environment runs, beside its bootstrap files."""
    body = {"version": release.version, "agent_sha256": release.agent_sha256,
            "deployed_at": datetime.now(UTC).isoformat(timespec="seconds"),
            "catalog_features": list(CATALOG_FEATURES), **extra}
    release_gate.write_json(env, release_gate.RELEASE_KEY, body)


def worker_disk(config: dict, features) -> None:
    """Set the GPU worker's boot disk (ADR-150) in a Nebius profile, or, for a binary that does
    not read `disk_type`, take that field out. The size stays: every binary reads `disk_gib`."""
    if "disk_type" in features:
        config.update(disk_gib=NEBIUS["disk_gib"], disk_type=NEBIUS["disk_type"])
    else:
        config.pop("disk_type", None)


def pin_fleet(catalog: dict, nebius: dict, agent_sha256: str, agent_url: str, *,
              features, saved_cuda: dict) -> tuple[dict, dict, dict]:
    """The fleet files pointed at an agent, with each GPU profile's boot disk and CUDA fact
    handled for the optional catalog fields (`features`) the target binary reads.

    With a binary that reads `cuda`, declared facts (and any set aside by an earlier rollback)
    are checked against the profile's pinned driver; a disagreement stops the release. A Nebius
    GPU profile with no fact gets one so the image preflight stays on (ADR-145): derived from its
    pinned driver profile when this checkout holds it, else the current worker image's
    `NEBIUS_DRIVER_CUDA_MAX`. With an older binary facts are moved into `saved_cuda`, which no
    binary reads, so it can boot.
    """
    import worker_images

    catalog, nebius, saved = json.loads(json.dumps(catalog)), dict(nebius), dict(saved_cuda)
    updated = 0
    for profile in catalog["profiles"]:
        config = profile.get("config", {})
        if "agent_sha256" in config:
            config.update(agent_sha256=agent_sha256, agent_url=agent_url)
            updated += 1
        nebius_gpu = profile.get("provider") == "nebius" and config.get("preset") == NEBIUS["preset"]
        if nebius_gpu:
            # The GPU worker's boot disk (ADR-150) follows this code, like its agent.
            worker_disk(config, features)
        name = profile.get("name", "")
        if "cuda" not in features:
            if "cuda" in profile:
                saved[name] = profile.pop("cuda")
            continue
        declared = profile.get("cuda") or saved.pop(name, None)
        if declared:
            profile["cuda"] = worker_images.placement_cuda(config, declared)
        elif profile.get("provider") == "nebius" and (config.get("gpu") or {}).get("count"):
            profile["cuda"] = (worker_images.placement_cuda(config)
                               or {"driver_max": NEBIUS_DRIVER_CUDA_MAX})
    if not updated:
        raise RuntimeError("no GPU worker profile with an agent hash in the fleet catalog")
    nebius.update(agent_sha256=agent_sha256, agent_url=agent_url)
    if nebius.get("preset") == NEBIUS["preset"]:
        worker_disk(nebius, features)
    return catalog, nebius, saved


def pin_cpu_runtime(catalog: dict, runtime: str | None, stock: str, features) -> None:
    """Switch only the managed CPU placement. Older releases need its stock AMI back."""
    for profile in catalog["profiles"]:
        if profile["provider"] != "ec2" or profile["name"] != "aws-cpu":
            continue
        config = profile["config"]
        if not config.get("agent_url") or config.get("gpu", {}).get("count", 0):
            raise ValueError("expected a CPU placement with a pinned agent download")
        if runtime and "prepared_runtime" in features:
            config.update(image=runtime, prepared_runtime=True)
        elif config.pop("prepared_runtime", False):
            config["image"] = stock


def update_fleet_catalog(env: Environment, release: Release, *, features=CATALOG_FEATURES) -> None:
    """Point the GPU fleet at the new agent and re-pin the catalog digests the roles verify.
    `features` are the optional catalog fields the target release's binary reads."""
    bucket = env.outputs["artifact_bucket"]
    with tempfile.TemporaryDirectory(prefix="sema-fleet-") as directory:
        local = Path(directory)
        for name in ("providers.json", "nebius-profile.json"):
            env.aws("s3", "cp", "--only-show-errors", f"s3://{bucket}/bootstrap/{name}", str(local / name))
        catalog, nebius, saved = pin_fleet(
            json.loads((local / "providers.json").read_text()),
            json.loads((local / "nebius-profile.json").read_text()),
            release.agent_sha256, release.agent_url,
            features=features, saved_cuda=read_cuda_facts(env))
        if env.run_id in CPU_RUNTIME_IMAGES or any(
                p["config"].get("prepared_runtime") for p in catalog["profiles"]):
            pin_cpu_runtime(catalog, CPU_RUNTIME_IMAGES.get(env.run_id), env.worker_image, features)
        write_fleet(env, local, catalog, nebius, saved)


def read_cuda_facts(env: Environment) -> dict:
    return release_gate.read_json(env, "state/" + CUDA_FACTS) or {}


def write_fleet(env: Environment, local: Path, catalog: dict, nebius: dict, saved_cuda: dict) -> None:
    """Upload the fleet files and re-pin the digests the API and controller verify at boot."""
    bucket = env.outputs["artifact_bucket"]
    files = {
        "providers.json": (json.dumps(catalog, indent=2) + "\n").encode(),
        "nebius-profile.json": (json.dumps(nebius, indent=2) + "\n").encode(),
    }
    for name, data in files.items():
        (local / name).write_bytes(data)
        env.aws("s3", "cp", "--only-show-errors", str(local / name), f"s3://{bucket}/bootstrap/{name}")
    release_gate.write_json(env, "state/" + CUDA_FACTS, saved_cuda)
    catalog_sha = hashlib.sha256(files["providers.json"]).hexdigest()
    profile_sha = hashlib.sha256(files["nebius-profile.json"]).hexdigest()
    for role in ("api", "controller"):
        settings = json.loads(env.parameter(f"{role}-runtime") or "{}")
        if "fleet" not in settings:
            continue
        # The EC2 claim verifier reads the environment separately from the
        # launch catalog. Move the exact AMI with the profile on rollback too.
        for profile in catalog["profiles"]:
            if profile["provider"] == "ec2" and profile["name"] == "aws-cpu":
                if "SEMA_WORKER_EC2_AMI" in settings.get("environment", {}):
                    settings["environment"]["SEMA_WORKER_EC2_AMI"] = profile["config"]["image"]
        settings["fleet"]["catalog_sha256"] = catalog_sha
        if role == "api":
            settings["fleet"]["nebius_profile_sha256"] = profile_sha
        env.put_parameter(f"{role}-runtime", json.dumps(settings))


def switch_worker_image(catalog: dict, nebius: dict, placement: str, image: str,
                        images: dict | None = None) -> tuple[dict, dict, dict]:
    """The fleet files with one placement booting another worker image (ADR-148).

    The image ID, the pinned GPU profile digest (so the driver every new worker's preflight
    demands) and the placement's `cuda.driver_max` move together. Workers already running keep
    the VM they booted: Nebius worker identity does not include the image, so they keep serving
    until they are released, and only workers created afterwards boot the new image.
    Returns the new catalog, the new Nebius profile file and a summary of the change.
    """
    import worker_images

    catalog = json.loads(json.dumps(catalog))
    matches = [p for p in catalog["profiles"] if p["name"] == placement]
    if len(matches) != 1 or matches[0].get("provider") != "nebius":
        raise SystemExit(f"no single Nebius placement named {placement!r} in the fleet catalog")
    profile = matches[0]
    before = {k: profile["config"].get(k) for k in ("image_id", "gpu_profile_sha256")}
    before["cuda"] = profile.get("cuda")
    shared = nebius == profile["config"]  # the API verifies this placement's workers from the file
    profile["config"] = worker_images.select_image(profile["config"], image, images)
    cuda = worker_images.placement_cuda(profile["config"])
    if cuda is None:
        raise SystemExit(f"{placement}: image {image} has no recorded CUDA maximum")
    if (profile.get("cuda") or {}).get("forward_compatible_major"):
        raise SystemExit(f"{placement} declares a forward-compatible major; review it by hand before switching")
    profile["cuda"] = cuda
    if shared:
        nebius = dict(profile["config"])
    after = {k: profile["config"][k] for k in ("image_id", "gpu_profile_sha256")} | {"cuda": cuda}
    return catalog, nebius, {"placement": placement, "image": image, "before": before, "after": after,
                             "nebius_profile_file": "updated" if shared else "unchanged"}


def fleet_image_record(live: dict, placement: str, image: str) -> dict:
    """The live release record's extra fields with one placement's worker image changed.

    The release's own catalog features are kept, never this checkout's (ADR-148)."""
    extra = {k: v for k, v in live.items() if k not in ("version", "agent_sha256", "deployed_at")}
    extra["catalog_features"] = list(live.get("catalog_features", []))
    extra["worker_image"] = {**live.get("worker_image", {}), placement: image}
    return extra


def cmd_fleet_image(args) -> None:
    """Show, and with --apply make, a placement's switch to another worker image."""
    env = Environment(ENVS[args.env])
    env.load_outputs()
    live = release_gate.read_json(env, release_gate.RELEASE_KEY) or {}
    if "cuda" not in live.get("catalog_features", []):
        raise SystemExit(f"{args.env} runs {live.get('version', 'an unrecorded release')}, which does not "
                         "read catalog CUDA facts; release this checkout first")
    bucket = env.outputs["artifact_bucket"]
    with tempfile.TemporaryDirectory(prefix="sema-fleet-") as directory:
        local = Path(directory)
        for name in ("providers.json", "nebius-profile.json"):
            env.aws("s3", "cp", "--only-show-errors", f"s3://{bucket}/bootstrap/{name}", str(local / name))
        catalog, nebius, summary = switch_worker_image(
            json.loads((local / "providers.json").read_text()),
            json.loads((local / "nebius-profile.json").read_text()), args.placement, args.image)
        print(json.dumps(summary, indent=2))
        if not args.apply:
            log("dry run: nothing changed. Pass --apply to switch; new workers then boot the new image")
            return
        write_fleet(env, local, catalog, nebius, read_cuda_facts(env))
    # The API (deploy preflight) and the controller (placement) read the catalog at boot.
    with tempfile.TemporaryDirectory(prefix="sema-fleet-agent-") as directory:
        sha = live["agent_sha256"]
        agent = release_gate.download_agent(f"{DOWNLOAD_ORIGIN}/agent/{sha}/sema-linux-amd64", sha, Path(directory))
        current = Release(agent.parent, live.get("version", "live"), sha, "")
        roll(env, current, None, release_gate.load_role_scripts(
            env, sha, sorted({role_script_name(n) for n in ROLL_ORDER})), only=["api", "controller"])
    record(env, current, **fleet_image_record(live, args.placement, args.image))
    log(f"{args.placement} now boots {args.image} for new workers; running workers are unchanged")


def sync_api_settings(env: Environment) -> None:
    """Keep API settings that changed after an environment's first boot in step with this code."""
    import staging_boot

    api = json.loads(env.parameter("api-runtime"))
    wanted = {"SEMA_PUBLIC_ARTIFACT_HOSTS": staging_boot.PUBLIC_ARTIFACT_HOSTS}
    if all(api["environment"].get(k) == v for k, v in wanted.items()):
        return
    api["environment"] = {**api["environment"], **wanted}
    env.put_parameter("api-runtime", json.dumps(api))
    log("updated API settings: " + ", ".join(sorted(wanted)))


def renew_gateway_certificate(env: Environment, release: Release) -> None:
    """Issue a fresh 30-day gateway certificate from the environment's ingress CA."""
    api = json.loads(env.parameter("api-runtime"))
    gateway = json.loads(env.parameter("gateway-runtime"))
    with tempfile.TemporaryDirectory(prefix="sema-ca-") as directory:
        ca, out = Path(directory) / "ca", Path(directory) / "gateway"
        ca.mkdir(mode=0o700)
        for name in ("ca.pem", "ca-key.pem"):
            (ca / name).write_text(api["files"][name])
            os.chmod(ca / name, 0o600)
        run([str(release.cli), "ingress-ca", "gateway-cert", "--ca-dir", str(ca), "--out-dir", str(out),
             "--days", str(GATEWAY_CERT_DAYS)])
        gateway["files"] = {name: (out / name).read_text() for name in ("ca.pem", "gateway.pem", "gateway-key.pem")}
    env.put_parameter("gateway-runtime", json.dumps(gateway))


ROLE_SCRIPTS = {"relay": "turn-bootstrap.sh", "relay-b": "turn-bootstrap.sh", "analytics": "analytics-bootstrap.sh"}
SCRIPT_DELIMITER = "SEMAFORE_BOOT_SCRIPT_END"


def role_script_name(name: str) -> str:
    return ROLE_SCRIPTS.get(name, "service-bootstrap.sh")


def role_scripts() -> dict[str, str]:
    """This checkout's role scripts, by file name."""
    names = {role_script_name(name) for name in ROLL_ORDER}
    return {name: (ROOT / "infra/staging" / name).read_text() for name in sorted(names)}


def roll_command(name: str, agent_sha256: str, scripts: dict[str, str] | None = None) -> str:
    """Install the release's role script on a host, point it at the new binary and rerun it."""
    script = (scripts or role_scripts())[role_script_name(name)]
    if SCRIPT_DELIMITER in script:
        raise ValueError("bootstrap script contains the delimiter")
    return "\n".join([
        "set -eu",
        "umask 077",
        "test -f /etc/semaphore/bootstrap.env",
        f"cat >/opt/semaphore-boot/bootstrap.sh <<'{SCRIPT_DELIMITER}'",
        script.rstrip("\n"),
        SCRIPT_DELIMITER,
        f"sed -i 's/^export AGENT_SHA256=.*/export AGENT_SHA256={agent_sha256}/' "
        "/etc/semaphore/bootstrap.env",
        "systemctl start sema-bootstrap.service",
    ])


def roll(env: Environment, release: Release, updated: list[str] | None = None,
         scripts: dict[str, str] | None = None, only: list[str] | None = None) -> None:
    """Rerun each host's bootstrap with the release, one host at a time, and gate each host:
    the new binary must be installed and its service must stay up through a soak window.
    `updated` collects every host that was touched, for rollback."""
    for name, instance in env.nodes().items():
        if only is not None and name not in only:
            continue
        log(f"updating {name}")
        if updated is not None:
            updated.append(name)
        env.ssm(instance, roll_command(name, release.agent_sha256, scripts))
        wait_targets(env)
        wait_healthy(env)
        release_gate.verify_host(env, name, instance, release.agent_sha256, log=log)


def wait_healthy(env: Environment) -> None:
    deadline = time.monotonic() + HEALTH_TIMEOUT_S
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(f"{env.api_origin}/v1/auth/providers", timeout=10) as response:
                if response.status == 200:
                    return
        except OSError:
            pass
        time.sleep(5)
    raise TimeoutError(f"{env.api_origin}/v1/auth/providers did not recover")


def cmd_release(args) -> None:
    env = Environment(ENVS[args.env])
    env.load_outputs()
    if env.parameter("api-runtime") is None:
        raise SystemExit(f"{args.env} has not been booted yet; run `boot` first")
    release = Release.load(Path(args.release)) if args.release else latest_release()
    previous = release_gate.read_json(env, release_gate.RELEASE_KEY)
    log(f"releasing {release.version} to {args.env} (replacing {(previous or {}).get('version', 'nothing recorded')})")
    publish_agent(release)
    scripts = role_scripts()
    release_gate.save_role_scripts(env, release.agent_sha256, scripts)
    release_gate.save_migrations(env, release.agent_sha256, ROOT / "infra/migrations")
    updated: list[str] = []
    try:
        install_release(env, release)
        roll(env, release, updated, scripts)
        canary = release_gate.run_canary_gate(
            args.env, mode=args.canary, allow_gpu=args.canary_gpu, candidate_cli=release.cli,
            release_version=release.version, api_origin=env.api_origin, bucket=env.outputs["artifact_bucket"],
            log=log)
    except release_gate.CanaryNotRun as refusal:
        # The release itself is healthy; it stays, but it is not verified, so the release fails.
        record(env, release, previous=previous, canary={"outcome": "not_run", "reason": str(refusal)})
        raise SystemExit(f"{args.env} runs {release.version}, but the canary could not run: {refusal}. "
                         "Fix the canary and rerun it, or release again with --canary off.") from refusal
    except Exception as failure:
        log(f"release failed: {failure}")
        if args.no_rollback or not previous:
            reason = "--no-rollback" if args.no_rollback else "no previous release is recorded"
            raise SystemExit(f"{args.env}: release {release.version} failed and was NOT rolled back ({reason}); "
                             f"hosts updated: {updated or 'none'}") from failure
        rollback(env, previous, updated, failed=release, reason=str(failure))
        raise SystemExit(f"{args.env}: release {release.version} failed and was rolled back to "
                         f"{previous['version']}: {failure}") from failure
    if previous:
        release_gate.write_json(env, release_gate.PREVIOUS_KEY, previous)
    record(env, release, previous_version=(previous or {}).get("version"), canary=canary)
    log(f"{args.env} runs {release.version}")


def install_release(env: Environment, release: Release) -> None:
    """Point the environment's bootstrap files and fleet at a release (before hosts restart)."""
    bucket = env.outputs["artifact_bucket"]
    env.aws("s3", "cp", "--only-show-errors", str(release.agent), f"s3://{bucket}/bootstrap/sema-app")
    env.aws("s3", "sync", "--only-show-errors", "--delete", str(ROOT / "infra/migrations"),
            f"s3://{bucket}/bootstrap/migrations/", "--exclude", "wip/*")
    update_fleet_catalog(env, release)
    sync_api_settings(env)
    if release.cli_sha256:
        renew_gateway_certificate(env, release)


def rollback(env: Environment, previous: dict, updated: list[str], *, failed: Release, reason: str) -> None:
    """Put the previous release back: its agent (content-addressed, immutable), its fleet catalog
    pins, its migration files and, on every host the failed release touched, its own role script.
    Schema changes the failed release applied stay (migrations are additive); the old binary
    migrates from its own files again."""
    sha = previous["agent_sha256"]
    log(f"rolling back to {previous.get('version')} ({sha[:12]}) on {updated or 'no hosts'}")
    try:
        with tempfile.TemporaryDirectory(prefix="sema-rollback-") as directory:
            agent = release_gate.download_agent(f"{DOWNLOAD_ORIGIN}/agent/{sha}/sema-linux-amd64", sha, Path(directory))
            target = Release(agent.parent, previous.get("version", "previous"), sha, "")
            env.aws("s3", "cp", "--only-show-errors", str(agent),
                    f"s3://{env.outputs['artifact_bucket']}/bootstrap/sema-app")
            # A release recorded before the field existed reads none of the optional fields.
            features = tuple(previous.get("catalog_features", ()))
            update_fleet_catalog(env, target, features=features)
            if not release_gate.restore_migrations(env, sha):
                log("the previous release's migration files were not saved; the failed release's files stay")
            names = sorted({role_script_name(name) for name in ROLL_ORDER})
            scripts = release_gate.load_role_scripts(env, sha, names)
            if scripts is None:
                log("the previous release's role scripts were not saved; rerunning this checkout's scripts")
            if updated:
                roll(env, target, None, scripts, only=list(updated))
    except Exception as error:
        raise release_gate.RollbackFailed(
            f"ROLLBACK FAILED for {env.config.name}: {error}. Hosts touched: {updated}. "
            f"Release the previous version by hand: semafore_deploy.py release --env {env.config.name} "
            "--release <its directory> --canary off") from error
    # The record describes the release now running: its catalog features, not this checkout's,
    # so a later fleet-image or rollback does not hand it a field it rejects (ADR-148).
    record(env, target, rolled_back_from=failed.version, rollback_reason=reason[:500],
           rolled_back_at=release_gate.now_iso(), catalog_features=list(features),
           **({"worker_image": previous["worker_image"]} if "worker_image" in previous else {}))
    log(f"{env.config.name} is back on {previous.get('version')}")


def cmd_status(args) -> None:
    env = Environment(ENVS[args.env])
    env.load_outputs()
    current = json.loads(env.aws("s3", "cp", f"s3://{env.outputs['artifact_bucket']}/state/release.json", "-")
                         or "{}") if env.parameter("api-runtime") else {}
    print(json.dumps({"environment": args.env, "api": env.api_origin, "release": current}, indent=2))
    for name, arn in env.outputs["target_groups"].items():
        health = json.loads(env.aws("elbv2", "describe-target-health", "--target-group-arn", arn))
        print(name, [t["TargetHealth"]["State"] for t in health["TargetHealthDescriptions"]])


# Kept by `down` so an environment can be rebuilt: the artifact bucket (bootstrap files, release
# record, model bundles) and the KMS key that encrypts organization secrets in database snapshots.
KEEP_ON_DOWN = (
    "module.platform.aws_s3_bucket.artifacts",
    "module.platform.aws_s3_bucket_public_access_block.artifacts",
    "module.platform.aws_s3_bucket_versioning.artifacts",
    "module.platform.aws_kms_key.org_secrets",
)


def environment_workers(env: Environment) -> list[str]:
    """Nebius GPU instances this environment's controller launched (its apps must be deleted first)."""
    import staging_nebius

    listed = staging_nebius.nebius_cli("compute", "instance", "list", "--parent-id", NEBIUS["project"])
    prefix = f"{env.run_id}-"
    return [item["metadata"]["name"] for item in listed.get("items", [])
            if item["metadata"].get("labels", {}).get("semaphore-cluster", "").startswith(prefix)]


def cmd_down(args) -> None:
    """Destroy an environment. Keeps a final database snapshot plus KEEP_ON_DOWN, removes the
    Nebius worker group and access key it booted and its SSM runtime parameters, so `infra` and
    `boot` can rebuild it later."""
    import staging_nebius

    env = Environment(ENVS[args.env])
    workers = environment_workers(env)
    if workers:
        raise SystemExit(f"{args.env} still runs GPU workers {workers}; delete its apps first")
    if not args.yes:
        answer = input(f"Destroy {args.env} (final database snapshot is kept)? Type the environment name: ")
        if answer.strip() != args.env:
            raise SystemExit("not confirmed")
    env.tf("init", "-input=false")
    ami = current_relay_ami(env)
    database = f"{env.run_id}-db"
    if database in env.aws("rds", "describe-db-instances", "--query", "DBInstances[].DBInstanceIdentifier"):
        log(f"turning off deletion protection on {database}")
        env.aws("rds", "modify-db-instance", "--db-instance-identifier", database,
                "--no-deletion-protection", "--apply-immediately")
    managed = set(env.tf("state", "list").split())
    for address in KEEP_ON_DOWN:
        if address in managed:
            env.tf("state", "rm", address)
    if managed - set(KEEP_ON_DOWN):
        log(f"destroying {args.env}; {database} leaves a final snapshot")
        env.tf("destroy", "-input=false", "-auto-approve", f"-var=relay_ami={ami or relay_ami()}", capture=False)
    else:
        log(f"{args.env} has no AWS resources left in its Terraform state")
    state_path = env.work / "nebius-state.json"
    if state_path.exists():
        state = json.loads(state_path.read_text())
        log("deleting the Nebius worker group and controller access key")
        if state.get("group"):
            staging_nebius.delete_run_worker_group(staging_nebius.nebius_cli, state["group"])
        if state.get("access_key"):
            staging_nebius.delete_run_access_key(staging_nebius.nebius_cli, state["access_key"])
        state_path.rename(state_path.with_suffix(".deleted.json"))
    names = json.loads(env.aws("ssm", "get-parameters-by-path", "--path", f"/semaphore/{env.run_id}",
                               "--recursive", "--query", "Parameters[].Name"))
    for start in range(0, len(names), 10):
        env.aws("ssm", "delete-parameters", "--names", *names[start:start + 10])
    log(f"{args.env} is down; rebuild with `infra --env {args.env}` then `boot --env {args.env}`")


# -- operator log lookup -----------------------------------------------------------------------

# Roles whose journals reach CloudWatch (infra/terraform/staging/observability.tf). Worker hosts,
# the relay and analytics do not ship logs; see docs/operations/failure-lookup.md.
LOGGED_ROLES = ("api", "controller", "gateway")
# IDs a customer can paste: an API request ID (X-Request-ID) or a durable job ID (imp_, bld_, ...).
LOOKUP_ID = re.compile(r"^(req_[A-Z2-7]{26}|[a-z]{2,5}_[0-9a-f]{64})$")
LOOKUP_PAGE_LIMIT = 50
SINCE = re.compile(r"^([1-9][0-9]{0,3})([mhd])$")


def lookup_filter_pattern(identifier: str) -> str:
    """A CloudWatch term matching the ID anywhere in an event. Only known ID shapes are accepted,
    so the argument cannot widen the filter (quotes, wildcards, ?/- operators)."""
    if not LOOKUP_ID.match(identifier):
        raise SystemExit("--id must be a request ID (req_...) or a job ID such as imp_<64 hex>")
    return f'"{identifier}"'


def service_log_group(env_name: str, role: str) -> str:
    return f"/semaphore/staging/{env_name}/{role}"


def since_ms(since: str, now: datetime | None = None) -> int:
    match = SINCE.match(since)
    if not match:
        raise SystemExit("--since must look like 30m, 6h or 7d")
    unit = {"m": "minutes", "h": "hours", "d": "days"}[match.group(2)]
    start = (now or datetime.now(UTC)) - timedelta(**{unit: int(match.group(1))})
    return int(start.timestamp() * 1000)


def find_log_lines(aws_call, env_name: str, identifier: str, *, start_ms: int,
                   roles=LOGGED_ROLES) -> tuple[list[dict], list[str]]:
    """Events mentioning the ID in each role's log group, oldest first, and the roles whose log
    group does not exist. Any other AWS error (credentials, throttling) is raised, not hidden."""
    pattern = lookup_filter_pattern(identifier)
    lines: list[dict] = []
    missing: list[str] = []
    for role in roles:
        token = None
        for _ in range(LOOKUP_PAGE_LIMIT):
            args = ["logs", "filter-log-events", "--no-paginate", "--log-group-name", service_log_group(env_name, role),
                    "--filter-pattern", pattern, "--start-time", str(start_ms), "--limit", "1000"]
            if token:
                args += ["--next-token", token]
            try:
                page = json.loads(aws_call(*args, timeout=120) or "{}")
            except RuntimeError as error:
                if "ResourceNotFoundException" in str(error):
                    missing.append(role)
                    break
                raise
            lines += [{"timestamp": event["timestamp"], "role": role, "stream": event.get("logStreamName", ""),
                       "message": event.get("message", "")} for event in page.get("events", [])]
            token = page.get("nextToken")
            if not token:
                break
        else:
            log(f"{role}: stopped after {LOOKUP_PAGE_LIMIT} pages; narrow --since")
    return sorted(lines, key=lambda line: (line["timestamp"], line["role"])), missing


def format_log_line(line: dict) -> str:
    at = datetime.fromtimestamp(line["timestamp"] / 1000, UTC).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
    return f"{at} {line['role']} {line['stream']} {line['message'].rstrip()}"


def cmd_logs(args) -> None:
    """Print the API, controller and gateway log lines that mention a request or job ID."""
    roles = tuple(role for role in args.roles.split(",") if role)
    if not roles or set(roles) - set(LOGGED_ROLES):
        raise SystemExit(f"--roles must name some of {','.join(LOGGED_ROLES)}")
    lines, missing = find_log_lines(aws, args.env, args.id, start_ms=since_ms(args.since), roles=roles)
    for line in lines:
        print(json.dumps(line) if args.json else format_log_line(line))
    for role in missing:
        log(f"{role}: no log group {service_log_group(args.env, role)}")
    if not lines:
        log(f"no log lines mention {args.id} in the last {args.since} (try a longer --since)")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("state").set_defaults(func=cmd_state)
    p = sub.add_parser("infra")
    p.add_argument("--env", choices=ENVS, required=True)
    p.add_argument("--relay-ami")
    p.add_argument("--yes", action="store_true", help="apply without the interactive plan approval")
    p.set_defaults(func=cmd_infra)
    p = sub.add_parser("build")
    p.add_argument("--out")
    p.set_defaults(func=cmd_build)
    for name, func in (("boot", cmd_boot), ("release", cmd_release)):
        p = sub.add_parser(name)
        p.add_argument("--env", choices=ENVS, required=True)
        p.add_argument("--release", help="release directory (default: the latest build)")
        p.set_defaults(func=func)
        if name == "release":
            p.add_argument("--canary", choices=("auto", "required", "off"), default="auto",
                           help="run the release canary (ADR-145): auto when canary.json enables the env")
            p.add_argument("--canary-gpu", action="store_true",
                           help="let the canary rent a GPU for the 8B app (costs money)")
            p.add_argument("--no-rollback", action="store_true",
                           help="on a failed gate, leave the new release in place")
    p = sub.add_parser("fleet-image", help="switch a GPU placement to another worker image (ADR-148)")
    p.add_argument("--env", choices=ENVS, required=True)
    p.add_argument("--placement", required=True, help="catalog profile name, such as nebius-h100")
    p.add_argument("--image", required=True, help="worker image from infra/worker-image-nebius/images.json")
    p.add_argument("--apply", action="store_true", help="write the catalog and restart the API and controller")
    p.set_defaults(func=cmd_fleet_image)
    p = sub.add_parser("down")
    p.add_argument("--env", choices=ENVS, required=True)
    p.add_argument("--yes", action="store_true", help="destroy without typing the environment name")
    p.set_defaults(func=cmd_down)
    p = sub.add_parser("status")
    p.add_argument("--env", choices=ENVS, required=True)
    p.set_defaults(func=cmd_status)
    p = sub.add_parser("logs", help="find platform log lines for a request or job ID (read-only)")
    p.add_argument("--env", choices=ENVS, required=True)
    p.add_argument("--id", required=True, help="request ID (req_...) or job ID (imp_...) a customer reported")
    p.add_argument("--since", default="24h", help="how far back to search: 30m, 6h, 7d (logs keep 30 days)")
    p.add_argument("--roles", default=",".join(LOGGED_ROLES), help="comma-separated subset of api,controller,gateway")
    p.add_argument("--json", action="store_true", help="one JSON object per line")
    p.set_defaults(func=cmd_logs)
    return parser


def main() -> None:
    args = build_parser().parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
