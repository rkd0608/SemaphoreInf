"""Frozen raw same-GPU container for the plan-23 direct-arm baseline (Q-014).

Provisions one bare Nebius GPU instance of GPU_TYPE (the platform worker's preset) and
runs the weights-free echo server (apps/echo/server.py) directly on it - no admission,
no pinning, no gateway - so the Phase 1 client can dial the raw endpoint for the
"no platform" baseline. Modeled on dist/bench-probe-20261125/run_probe.py.

Validate by default. --authorize --approve-costs records the operator's explicit
single-use reservation (envelope is informational; never a gate). --run claims once
and executes the frozen provisioning, recording the wss:// endpoint then tearing down.
"""

from __future__ import annotations

import argparse
import fcntl
import hashlib
import ipaddress
import json
import os
import re
import signal
import subprocess
import sys
import time
import urllib.request
from datetime import UTC, datetime, timedelta
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "infra/validation"))
sys.path.insert(0, str(ROOT))

import multi_gpu_campaign as mg  # noqa: E402
import raw_vllm  # noqa: E402
import staging_nebius as sn  # noqa: E402
from ec2_run import ROOT as REPO_ROOT  # noqa: E402
from ec2_run import plan_digest  # noqa: E402
from r7_authorization import budget, claim  # noqa: E402
from staging_w0 import shielded_from_interrupts  # noqa: E402

from tools import agent_harness as harness  # noqa: E402

RUN_ID_PATTERN = r"benchraw-[a-z0-9-]{3,40}"
GPU_PROJECT = "project-e00grpdppr00rfn67esey8"
GPU_NETWORK = "vpcnetwork-e00kskh1g1q5y9qfpq"
GPU_SUBNET = "vpcsubnet-e00brjgpz749kg4r52"
# The probe's generic Ubuntu source image - the exact base the L40S and H100 bakes used.
SOURCE_IMAGE = "computeimage-e00xp676xfsp3nnn62"
# Same GPU as the benchmark's platform worker (fairness rule). User 2026-11-27: back to L40S.
GPU_TYPE = "L40S"
PRESET = sn.R7_GPU_PRESETS[GPU_TYPE]

RAW_GPU_PRESETS = {kind: sn.R7_GPU_PRESETS[kind] for kind in ("L40S", "H100")}
# Plan 38 M6: the raw baseline for a GPU set runs on the same whole machine as the platform's set.
RAW_SET_PRESETS = {("H100", 8): sn.SET_GPU_PRESETS[("H100", 8)]}
RAW_GPU_COUNTS = (1, 8)


def raw_shape(plan):
    """The (GPU type, GPU count) of the plan's exact Stockholm preset."""
    placement = plan.get("platform"), plan.get("preset")
    for kind, preset in RAW_GPU_PRESETS.items():
        if placement == preset:
            return kind, 1
    for (kind, count), preset in RAW_SET_PRESETS.items():
        if placement == preset:
            return kind, count
    raise ValueError("raw container requires a supported Stockholm GPU preset")


def raw_gpu_type(plan):
    return raw_shape(plan)[0]


def raw_label(plan):
    kind, count = raw_shape(plan)
    return kind if count == 1 else f"{count}x {kind}"


def tensor_parallel(plan) -> int:
    """The vLLM tensor-parallel size; a plan without one is the pinned 1-GPU command."""
    return plan.get("tensor_parallel", 1)


def validate_shape(plan: dict) -> None:
    """The GPU count is the preset's; echo is one GPU; vLLM shards over at most the whole set."""
    kind, count = raw_shape(plan)
    tp = tensor_parallel(plan)
    if (
        plan.get("gpu_count") != count
        or type(tp) is not int
        or tp not in mg.GPU_SET_SIZES
        or tp > count
        or ("tensor_parallel" in plan and tp == 1)
        or (plan.get("mode", MODE_ECHO) == MODE_ECHO and (count != 1 or "tensor_parallel" in plan))
        # A vLLM run on a whole set names its sharding: no silent 1-GPU run on an 8-GPU bill.
        or (plan.get("mode", MODE_ECHO) == MODE_VLLM and count > 1 and "tensor_parallel" not in plan)
    ):
        raise ValueError(f"the plan's GPU count and tensor parallelism must fit one {kind} preset")

ECHO_SOURCE = ROOT / "apps/echo/server.py"
ECHO_PORT = 8765
RAW_CA_FILE = "raw-ca.pem"
MODE_ECHO, MODE_VLLM = "echo", "vllm"
ECHO_DISK_GIB = 60
MODELS_PATH = ROOT / "apps/fixtures/r7-models.json"
# The frozen R7 model manifest: per-file sizes and SHA-256 of the LLM weights both arms use.
MODEL_MANIFEST = ROOT / "dist/r7-assets-20261122-c/model-manifest.json"
VLLM_SOURCES = (
    ROOT / "infra/validation/raw_vllm.py",
    ROOT / "infra/validation/llm_fixture.py",
    MODELS_PATH,
    MODEL_MANIFEST,
)
# A GPU set's raw commands are derived from the pinned 1-GPU ones (Plan 38 M7).
SET_SOURCES = (ROOT / "infra/validation/multi_gpu_campaign.py",)
assert raw_vllm.RAW_PORT == ECHO_PORT, "the bench client admits one raw port"


def tls_start_command(host: str) -> str:
    """Make a one-week certificate for exactly host's IP, then start the echo server on wss."""
    address = ipaddress.ip_address(host)
    return (
        "set -eu; umask 077; "
        "openssl version >&2; "
        "python3 -c 'import ssl' || { echo 'python3 has no ssl module' >&2; exit 1; }; "
        "openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 7 "
        f"-subj /CN={address} -addext subjectAltName=IP:{address} "
        "-keyout key.pem -out cert.pem; chmod 644 cert.pem; "
        "TLS_CERT=cert.pem TLS_KEY=key.pem nohup python3 server.py > echo.log 2>&1 & "
        "sleep 2; kill -0 $! && echo started"
    )


SWEEP_KINDS = ("instance", "disk", "security-group")


def digest(path: Path) -> str:
    """Hex SHA-256 of one file."""
    return hashlib.sha256(path.read_bytes()).hexdigest()


def validate(plan: dict, *, teardown_only: bool = False) -> None:
    """Reject any widened topology, moved pin or drifted file before the cloud.

    Teardown never runs the echo source, so a later edit to it must not strand a live
    container: only the echo pin is waived for --teardown-only; every other pin still holds.
    """
    runner = str(Path(__file__).resolve().relative_to(REPO_ROOT))
    if (
        plan.get("kind") != "bench-raw-container"
        or plan.get("plan_sha256") != plan_digest(plan)
        or not re.fullmatch(RUN_ID_PATTERN, plan.get("run_id", ""))
        or plan.get("project") != GPU_PROJECT
        or plan.get("region") != "eu-north1"
        or plan.get("network") != GPU_NETWORK
        or plan.get("subnet") != GPU_SUBNET
        or plan.get("gpu_count") not in RAW_GPU_COUNTS
        or plan.get("echo_port") != ECHO_PORT
        or plan.get("max_instances") != 1
        or plan.get("max_wall_clock_s") != 3600
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
        or plan.get("runner") != runner
        or plan.get("mode", MODE_ECHO) not in (MODE_ECHO, MODE_VLLM)
    ):
        raise ValueError("a frozen bounded single-machine raw container plan is required")
    validate_shape(plan)
    gpu_type = raw_gpu_type(plan)
    if plan.get("mode", MODE_ECHO) == MODE_ECHO:
        if (
            plan.get("source_image") != SOURCE_IMAGE
            or plan.get("source_image_resource_version") != "1"
            or plan.get("disk_gib", ECHO_DISK_GIB) != ECHO_DISK_GIB
            or (not teardown_only and plan.get("echo_sha256") != digest(ECHO_SOURCE))
        ):
            raise ValueError(f"a frozen single-{gpu_type} raw echo container plan is required")
    elif not teardown_only:
        validate_vllm(plan)
    if "operator_cidr" not in plan or "files" not in plan:
        raise ValueError("plan is missing operator_cidr or files")
    network = ipaddress.ip_network(plan["operator_cidr"])
    if network.version != 4 or network.prefixlen != 32:
        raise ValueError("raw-container SSH must be restricted to the operator IPv4 /32")
    for relative, sha256 in plan["files"].items():
        path = (REPO_ROOT / relative).resolve()
        if not path.is_relative_to(REPO_ROOT.resolve()):
            raise ValueError(f"raw-container file outside the repository: {relative}")
        # Like staging's attach/teardown: cleanup must work after the code moved on.
        if not teardown_only and digest(path) != sha256:
            raise ValueError(f"raw-container file drift: {relative}")
    if runner not in plan["files"]:
        raise ValueError("the executing runner must be pinned")


def validate_vllm(plan: dict) -> None:
    """Bind the raw vLLM arm to the pre-pull bake and the fixture's exact image and weights."""
    pinned = plan.get("files", {})
    sets = SET_SOURCES if plan.get("gpu_count") != 1 else ()
    for source in (*VLLM_SOURCES, *sets, REPO_ROOT / plan.get("bake_result", "")):
        if str(source.relative_to(REPO_ROOT)) not in pinned:
            raise ValueError(f"raw vLLM input is not pinned: {source}")
    models = json.loads(MODELS_PATH.read_text())
    manifest = json.loads(MODEL_MANIFEST.read_text())
    if manifest["models"]["http_llm"] != models["http_llm"]:
        raise ValueError("raw vLLM model manifest and fixture pins disagree")
    raw_vllm.model_files(manifest)
    receipt = json.loads((REPO_ROOT / plan["bake_result"]).read_text())
    raw_vllm.validate_plan(plan, models, receipt)
    if receipt["preflight"].get("gpu_type", "L40S") != raw_gpu_type(plan):
        raise ValueError("raw vLLM bake GPU must match the exact raw GPU preset")
    # A whole-machine set needs a bake proven on that machine (fabric manager, every GPU).
    if receipt["preflight"].get("gpu_count", 1) != plan["gpu_count"]:
        raise ValueError("raw vLLM bake must have run on a machine with the plan's GPU count")


def authorize(plan: dict) -> None:
    """Record the operator's explicit single-use reservation (envelope is informational)."""
    fingerprint = plan["plan_sha256"]
    with (REPO_ROOT / "docs/verification/gpu-budget.json").open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        if fingerprint in state.setdefault("r7_authorizations", {}):
            raise ValueError("this frozen raw-container plan already has an authorization entry")
        state["r7_authorizations"][fingerprint] = {
            "source_chat": os.environ.get("SEMA_RAW_CHAT", "operator-terminal"),
            "user_instruction": (
                "Operator explicitly approved the raw same-GPU container with "
                f"--approve-costs on {datetime.now(UTC).isoformat(timespec='seconds')}"
            ),
            "scope": (
                f"One eu-north1 {raw_label(plan)} raw {plan.get('mode', MODE_ECHO)} container including verified-empty cleanup."
            ),
            "maximum_attempts": 1,
            "envelope_usd": 0,
        }
        file.seek(0)
        file.truncate()
        json.dump(state, file, indent=2)
        file.write("\n")


def inventory(cli, project: str, run_id: str, kind: str) -> list:
    """Every page, restricted to the run's own label (bake pattern)."""
    service = "compute" if kind in ("instance", "disk") else "vpc"
    reply = cli(service, kind, "list", "--parent-id", project, "--all")
    if reply.get("next_page_token"):
        raise RuntimeError("Nebius --all left an unconsumed page")
    return [
        r["metadata"]["id"]
        for r in reply.get("items", [])
        if (r["metadata"].get("labels") or {}).get("run") == run_id
    ]


class RawContainer:
    """Own one raw GPU echo container and a memory-only SSH key until cleanup is verified."""

    def __init__(self, plan: dict, work: Path, owner: str, *, keep=False, keep_hours=6):
        """Bind one raw container run to its frozen plan, work dir and writer."""
        self.plan, self.work, self.owner = plan, work, owner
        self.keep, self.keep_hours = keep, keep_hours
        self.deadline = time.monotonic() + plan["max_wall_clock_s"] - 300
        self.environment = dict(os.environ)
        self.ssh_agent = None
        self.ssh_opts: list = []
        self.target = ""
        self.result = {
            "run_id": plan["run_id"],
            "plan_sha256": plan["plan_sha256"],
            "status": "running",
            "resources": {},
            "endpoint": None,
            "environment": f"real cloud GPU (Nebius eu-north1 {raw_label(plan)}, operator raw container)",
        }

    def save(self) -> None:
        """Atomically persist the current result."""
        harness.atomic(self.work / "result.json", json.dumps(self.result, indent=2) + "\n")

    def cli(self, *args, cleanup_only: bool = False):
        """Run one bounded Nebius CLI call; no automatic retry after an ambiguous create."""
        if not cleanup_only and time.monotonic() >= self.deadline:
            raise TimeoutError("raw-container deadline reached; time reserved for cleanup")
        return sn.nebius_cli(*args, "--retries", "1", timeout=900)

    def command(self, *args, input=None, timeout=120, check=True, log=None):
        """Run one bounded local/SSH process; captured output never holds keys."""
        remaining = int(self.deadline - time.monotonic())
        if remaining <= 0:
            raise TimeoutError("raw-container command deadline reached")
        reply = subprocess.run(
            args,
            input=input,
            capture_output=True,
            env=self.environment,
            timeout=min(timeout, remaining),
        )
        if log:
            (self.work / log).write_bytes(reply.stdout + reply.stderr)
        if check and reply.returncode:
            raise RuntimeError(
                f"{args[0]} failed: " + reply.stderr.decode(errors="replace")[-2000:]
            )
        return reply

    def register(self) -> None:
        """Register before the first cloud create under the checkout writer lock."""
        lifetime = self.plan["max_wall_clock_s"] if not self.keep else self.keep_hours * 3600
        with harness.locked(ROOT):
            state = json.loads((ROOT / harness.STATE).read_text())
            # Other registered jobs no longer block this one (user 2026-11-27): a kept stack and
            # its raw container coexist; this run still registers itself before any create.
            state["active_resources"] = [
                *state.get("active_resources", []),
                {
                    "id": self.plan["run_id"],
                    "kind": "benchmark-raw-container",
                    "owner": self.owner,
                    "deadline": (datetime.now(UTC) + timedelta(seconds=lifetime)).isoformat(),
                    "cleanup": (
                        f"Delete run={self.plan['run_id']} instance/disk/security-group in "
                        f"{self.plan['project']} and verify all-page listings are empty."
                    ),
                },
            ]
            state["safe_to_handoff"] = False
            harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")

    def retire_registration(self) -> None:
        """Remove only this run's registration; handoff stays unsafe if anything else remains."""
        with harness.locked(ROOT):
            state = json.loads((ROOT / harness.STATE).read_text())
            state["active_resources"] = [
                r for r in state.get("active_resources", []) if r.get("id") != self.plan["run_id"]
            ]
            state["safe_to_handoff"] = not state["active_resources"]
            harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")

    def cleanup(self) -> dict:
        """Delete only labelled resources, then independently list again; errors stay errors."""
        p = self.plan
        cli = lambda *args: self.cli(*args, cleanup_only=True)  # noqa: E731
        errors, groups_seen = [], set()
        for kind in SWEEP_KINDS:
            try:
                for identity in inventory(cli, p["project"], p["run_id"], kind):
                    try:
                        if kind == "security-group":
                            groups_seen.add(identity)
                            sn.delete_run_worker_group(cli, identity)
                        else:
                            cli("compute", kind, "delete", "--id", identity)
                    except sn.NebiusNotFound:
                        pass
            except Exception as error:
                errors.append(f"{kind}: {str(error)[-400:]}")
        remaining = {"security-rule": []}
        for group in groups_seen:
            try:
                answer = cli("vpc", "security-rule", "list", "--parent-id", group, "--all")
                if answer.get("next_page_token"):
                    raise RuntimeError("security-rule verification left an unconsumed page")
                remaining["security-rule"].extend(
                    r["metadata"]["id"] for r in answer.get("items", [])
                )
            except sn.NebiusNotFound:
                pass
            except Exception as error:
                errors.append(f"verify rules: {str(error)[-400:]}")
        for kind in SWEEP_KINDS:
            try:
                remaining[kind] = inventory(cli, p["project"], p["run_id"], kind)
            except Exception as error:
                errors.append(f"verify {kind}: {str(error)[-400:]}")
        return {
            "verified_empty": not errors and not any(remaining.values()),
            "remaining": remaining,
            "errors": errors,
        }

    def run(self) -> dict:
        """Provision once, run the echo server, record the endpoint, and always reconcile."""
        try:
            self.register()
            p, resources = self.plan, self.result["resources"]
            self.save()
            key_path = self.work / "raw-key"
            self.command(
                "ssh-keygen", "-t", "ed25519", "-N", "", "-C", p["run_id"], "-f", str(key_path)
            )
            public = key_path.with_suffix(".pub").read_text().strip()
            agent = subprocess.run(["ssh-agent", "-s"], capture_output=True, text=True, check=True)
            for name in ("SSH_AUTH_SOCK", "SSH_AGENT_PID"):
                self.environment[name] = re.search(name + r"=([^;]+)", agent.stdout).group(1)
            self.ssh_agent = int(self.environment["SSH_AGENT_PID"])
            self.command("ssh-add", str(key_path))
            key_path.unlink(missing_ok=True)
            key_path.with_suffix(".pub").unlink(missing_ok=True)

            group = self.cli(
                "vpc",
                "security-group",
                "create",
                "--parent-id",
                p["project"],
                "--network-id",
                p["network"],
                "--name",
                p["run_id"],
                "--labels",
                "run=" + p["run_id"],
            )["metadata"]["id"]
            resources["group"] = group
            self.save()
            self.cli(
                "vpc",
                "security-rule",
                "create",
                "--parent-id",
                group,
                "--name",
                "operator-ssh",
                "--access",
                "ALLOW",
                "--protocol",
                "TCP",
                "--ingress-source-cidrs",
                p["operator_cidr"],
                "--ingress-destination-ports",
                "22",
            )
            self.cli(
                "vpc",
                "security-rule",
                "create",
                "--parent-id",
                group,
                "--name",
                "echo-ingress",
                "--access",
                "ALLOW",
                "--protocol",
                "TCP",
                "--ingress-source-cidrs",
                p["operator_cidr"],
                "--ingress-destination-ports",
                str(p["echo_port"]),
            )
            self.cli(
                "vpc",
                "security-rule",
                "create",
                "--parent-id",
                group,
                "--name",
                "echo-egress",
                "--access",
                "ALLOW",
                "--protocol",
                "ANY",
                "--egress-destination-cidrs",
                "0.0.0.0/0",
            )
            disk = self.cli(
                "compute",
                "disk",
                "create",
                "--parent-id",
                p["project"],
                "--name",
                p["run_id"] + "-boot",
                "--labels",
                "run=" + p["run_id"],
                "--type",
                "NETWORK_SSD",
                "--size-gibibytes",
                str(p.get("disk_gib", ECHO_DISK_GIB)),
                "--source-image-id",
                p["source_image"],
            )["metadata"]["id"]
            resources["disk"] = disk
            self.save()
            nic = [
                {
                    "name": "eth0",
                    "subnet_id": p["subnet"],
                    "ip_address": {},
                    "public_ip_address": {},
                    "security_groups": [{"id": group}],
                }
            ]
            vm = self.cli(
                "compute",
                "instance",
                "create",
                "--parent-id",
                p["project"],
                "--name",
                p["run_id"],
                "--labels",
                "run=" + p["run_id"],
                "--resources-platform",
                p["platform"],
                "--resources-preset",
                p["preset"],
                "--boot-disk-attach-mode",
                "READ_WRITE",
                "--boot-disk-existing-disk-id",
                disk,
                "--network-interfaces",
                json.dumps(nic),
                "--cloud-init-user-data",
                "#cloud-config\nssh_pwauth: false\nssh_authorized_keys:\n  - " + public + "\n",
            )["metadata"]["id"]
            resources["instance"] = vm
            self.save()

            host = None
            for _ in range(90):
                row = self.cli("compute", "instance", "get", "--id", vm)
                nics = row.get("status", {}).get("network_interfaces", [])
                if row.get("status", {}).get("state") == "RUNNING" and nics:
                    host = nics[0].get("public_ip_address", {}).get("address", "").split("/")[0]
                    if host:
                        break
                time.sleep(3)
            if not host:
                raise RuntimeError("raw container has no running public interface")
            self.ssh_opts = [
                "-o",
                "BatchMode=yes",
                "-o",
                "ConnectTimeout=10",
                "-o",
                "StrictHostKeyChecking=accept-new",
                "-o",
                f"UserKnownHostsFile={self.work}/known_hosts",
            ]
            self.target = "ubuntu@" + host
            for _ in range(60):
                if (
                    self.command(
                        "ssh", *self.ssh_opts, self.target, "true", timeout=15, check=False
                    ).returncode
                    == 0
                ):
                    break
                time.sleep(3)
            else:
                raise RuntimeError("raw container SSH never became ready")
            if p.get("mode", MODE_ECHO) == MODE_VLLM:
                endpoint = self.start_vllm(host)
            else:
                endpoint = self.start_echo(host)
            self.command(
                "scp",
                *self.ssh_opts,
                f"{self.target}:cert.pem",
                str(self.work / RAW_CA_FILE),
                timeout=60,
                log="scp.log",
            )
            self.result["ca_file"] = RAW_CA_FILE
            self.result["endpoint"] = endpoint
            self.result["status"] = "pass"
            self.save()
            harness.atomic(
                self.work / "raw-endpoint.json",
                json.dumps(
                    {
                        "endpoint": endpoint,
                        "run_id": p["run_id"],
                        "ca_file": RAW_CA_FILE,
                        "mode": p.get("mode", MODE_ECHO),
                    },
                    indent=2,
                )
                + "\n",
            )
        except BaseException as error:
            self.result.update(status="fail", error=f"{type(error).__name__}: {error}")
        finally:
            with shielded_from_interrupts():
                self.finish()
        return self.result

    def start_echo(self, host: str) -> str:
        """Copy and start the echo server on wss; return its endpoint."""
        self.command(
            "scp",
            "-o",
            "BatchMode=yes",
            "-o",
            "StrictHostKeyChecking=accept-new",
            str(ECHO_SOURCE),
            f"{self.target}:server.py",
            timeout=120,
            log="scp.log",
        )
        # wss with a certificate for this exact address: the load client refuses plain ws to
        # a non-loopback host, and the proxied arm pays client TLS at the edge (plan 23).
        self.command(
            "ssh",
            *self.ssh_opts,
            self.target,
            tls_start_command(host),
            timeout=60,
            log="run-echo.log",
        )
        return f"wss://{host}:{self.plan['echo_port']}/echo"

    def start_vllm(self, host: str) -> str:
        """Fetch the pinned weights, start the platform's LLM command with TLS, await health."""
        p = self.plan
        files = raw_vllm.model_files(json.loads(MODEL_MANIFEST.read_text()))
        listing = self.work / raw_vllm.MODEL_FILES
        listing.write_text(json.dumps(files))
        self.command(
            "scp",
            *self.ssh_opts,
            str(listing),
            f"{self.target}:{raw_vllm.MODEL_FILES}",
            timeout=120,
            log="scp.log",
        )
        self.command(
            "ssh",
            *self.ssh_opts,
            self.target,
            raw_vllm.fetch_weights_command(p["model"], p["revision"]),
            timeout=raw_vllm.FETCH_TIMEOUT_S + 120,
            log="fetch-weights.log",
        )
        self.command(
            "ssh",
            *self.ssh_opts,
            self.target,
            (
                raw_vllm.start_command(host, p["vllm_image"])
                if tensor_parallel(p) == 1
                else mg.raw_set_start_command(host, p["vllm_image"], tensor_parallel(p))
            ),
            timeout=raw_vllm.HEALTH_ATTEMPTS * 6 + 120,
            log="run-vllm.log",
        )
        return raw_vllm.endpoint(host)

    def finish(self) -> None:
        """Reconcile temporary resources and retire the registration only after proof."""
        self.save()
        if self.keep:
            # The benchmark dials this container live; the registration stays until
            # --teardown-only reclaims it with the same verified-empty proof.
            self.result["kept_alive"] = True
            self.save()
            return
        self.result["cleanup"] = self.cleanup()
        if self.ssh_agent:
            try:
                subprocess.run(
                    ["ssh-agent", "-k"], env=self.environment, capture_output=True, timeout=10
                )
            except Exception:
                self.result["cleanup"]["verified_empty"] = False
                self.result["cleanup"]["errors"].append("could not stop the ephemeral SSH agent")
        if not self.result["cleanup"]["verified_empty"]:
            if self.result["status"] == "pass":
                self.result["status"] = "fail"
            self.result.setdefault("error", "cleanup could not be verified empty")
        else:
            self.retire_registration()
        self.save()


def freeze(
    out: Path,
    *,
    mode: str = MODE_ECHO,
    bake: Path | None = None,
    gpu_type: str = GPU_TYPE,
    gpu_count: int = 1,
) -> dict:
    """Build and pin the raw-container plan offline (only the operator /32 is fetched).

    Mode vllm boots from the pre-pull bake's retained image (bake is its work directory) and
    serves the HTTP LLM fixture; mode echo keeps the Phase 1 echo server on generic Ubuntu.
    """
    with urllib.request.urlopen("https://api.ipify.org", timeout=15) as response:
        cidr = f"{ipaddress.IPv4Address(response.read(64).decode().strip())}/32"
    runner = Path(__file__).resolve()
    platform, preset = RAW_GPU_PRESETS[gpu_type] if gpu_count == 1 else RAW_SET_PRESETS[(gpu_type, gpu_count)]
    plan = {
        "kind": "bench-raw-container",
        "run_id": f"benchraw-{datetime.now(UTC):%Y%m%d-%H%M%S}",
        "project": GPU_PROJECT,
        "region": "eu-north1",
        "network": GPU_NETWORK,
        "subnet": GPU_SUBNET,
        "source_image": SOURCE_IMAGE,
        "source_image_resource_version": "1",
        "platform": platform,
        "preset": preset,
        "gpu_count": gpu_count,
        "echo_port": ECHO_PORT,
        "echo_sha256": digest(ECHO_SOURCE),
        "max_instances": 1,
        "max_wall_clock_s": 3600,
        "maximum_attempts": 1,
        "no_retries": True,
        "runner": str(runner.relative_to(REPO_ROOT)),
        "operator_cidr": cidr,
        "budget": budget(0),
        "files": {
            str(runner.relative_to(REPO_ROOT)): digest(runner),
            str(ECHO_SOURCE.relative_to(REPO_ROOT)): digest(ECHO_SOURCE),
        },
    }
    if mode == MODE_VLLM:
        if bake is None:
            raise ValueError("a raw vLLM plan needs the pre-pull bake's work directory")
        receipt_path = (bake / "result.json").resolve()
        receipt = json.loads(receipt_path.read_text())
        llm = json.loads(MODELS_PATH.read_text())["http_llm"]
        plan.update(
            mode=MODE_VLLM,
            source_image=receipt["preflight"]["image_id"],
            source_image_resource_version=None,
            disk_gib=raw_vllm.DISK_GIB,
            vllm_image=llm["image"],
            model=llm["model"],
            revision=llm["revision"],
            bake_result=str(receipt_path.relative_to(REPO_ROOT)),
        )
        plan.pop("echo_sha256")
        if gpu_count > 1:
            plan["tensor_parallel"] = gpu_count
        for source in (*VLLM_SOURCES, *(SET_SOURCES if gpu_count > 1 else ()), receipt_path):
            plan["files"][str(source.relative_to(REPO_ROOT))] = digest(source)
    elif mode != MODE_ECHO:
        raise ValueError(f"unknown raw container mode {mode!r}")
    plan["plan_sha256"] = plan_digest(plan)
    validate(plan)
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open("x") as output:
        json.dump(plan, output, indent=2)
        output.write("\n")
    return plan


def main() -> None:
    """Validate by default; freeze a plan, authorize it, or run one approved attempt."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path)
    parser.add_argument("--out", type=Path, help="freeze the plan to this path")
    parser.add_argument("--work", type=Path)
    parser.add_argument("--authorize", action="store_true")
    parser.add_argument("--approve-costs", action="store_true")
    parser.add_argument("--run", action="store_true")
    parser.add_argument(
        "--keep",
        action="store_true",
        help="leave the container live for the benchmark; tear down later with --teardown-only",
    )
    parser.add_argument("--keep-hours", type=int, default=6)
    parser.add_argument("--mode", choices=(MODE_ECHO, MODE_VLLM), default=MODE_ECHO)
    parser.add_argument("--gpu-type", choices=RAW_GPU_PRESETS, default=GPU_TYPE, help="GPU preset for a new freeze")
    parser.add_argument(
        "--gpu-count",
        type=int,
        choices=RAW_GPU_COUNTS,
        default=1,
        help="GPUs on the machine for a new vLLM freeze; 8 is the whole H100 machine at TP=8",
    )
    parser.add_argument("--bake", type=Path, help="the pre-pull bake work directory (vllm)")
    parser.add_argument(
        "--teardown-only",
        action="store_true",
        help="tear down a kept container (--plan and its --work) and verify empty",
    )
    args = parser.parse_args()
    if args.out:
        plan = freeze(args.out, mode=args.mode, bake=args.bake, gpu_type=args.gpu_type, gpu_count=args.gpu_count)
        print(json.dumps({"plan_sha256": plan["plan_sha256"], "out": str(args.out)}))
        return
    if args.plan is None:
        parser.error("--plan is required unless --out (freeze) is given")
    plan = json.loads(args.plan.read_text())
    validate(plan, teardown_only=args.teardown_only)
    if args.authorize:
        if not args.approve_costs:
            parser.error("--authorize requires --approve-costs (the operator's explicit approval)")
        authorize(plan)
        print(json.dumps({"authorized": plan["plan_sha256"]}))
        return
    if args.teardown_only:
        if args.work is None:
            parser.error("--teardown-only requires the kept run's --work directory")
        work = args.work.resolve()
        container = RawContainer(plan, work, "teardown-only")
        container.result = json.loads((work / "result.json").read_text())
        with shielded_from_interrupts():
            container.finish()
        print(
            json.dumps(
                {"status": container.result["status"], "cleanup": container.result["cleanup"]}
            )
        )
        raise SystemExit(0 if container.result["cleanup"]["verified_empty"] else 1)
    if not args.run:
        print(json.dumps({"valid": True, "plan_sha256": plan["plan_sha256"]}))
        return
    if args.work is None:
        parser.error("--run requires a new work directory")
    work = args.work.resolve()
    work.mkdir(mode=0o700)
    claim(plan, work)

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("raw container interrupted; reconciling cleanup")

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)
    owner = (
        os.environ.get("CODEX_THREAD_ID") or os.environ.get("HARNESS_OWNER") or "operator-launch"
    )
    outcome = RawContainer(plan, work, owner, keep=args.keep, keep_hours=args.keep_hours).run()
    print(
        json.dumps(
            {
                "status": outcome["status"],
                "endpoint": outcome["endpoint"],
                "kept_alive": outcome.get("kept_alive", False),
                "cleanup": outcome.get("cleanup"),
                "result": str(work / "result.json"),
            }
        )
    )
    raise SystemExit(0 if outcome["status"] == "pass" and outcome.get("kept_alive") else 1)


if __name__ == "__main__":
    main()
