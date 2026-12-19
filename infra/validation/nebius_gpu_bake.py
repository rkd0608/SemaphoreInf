"""Single-claim, frozen one-GPU image bake with independent run-labelled cleanup."""

from __future__ import annotations

import argparse
import ipaddress
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

import engine_prepull as ep
import staging_nebius as sn
import worker_images as wi
from ec2_run import ROOT, blocking_resources, plan_digest
from r7_authorization import claim
from staging_boot import digest
from staging_w0 import shielded_from_interrupts

sys.path.insert(0, str(ROOT))
from tools import agent_harness as harness

BASE_DISK_GIB = 60
# A bake that pre-pulls runtimes (the catalog's vLLM engine images ~11.5 GB compressed each,
# the Speaches fixture ~2.9 GB) needs room for the unpacked layers beside the driver stack.
PREPULL_DISK_GIB = 120
BASE_PROVISION_TIMEOUT_S = 2400
PREPULL_TIMEOUT_S = 1800
MAX_PREPULL_IMAGES = ep.MAX_PREPULL_IMAGES
MODELS_PATH = "apps/fixtures/r7-models.json"
PINNED_IMAGE = ep.PINNED_IMAGE
GPU_TYPES = {"nebius-r7-l40s-image": "L40S", "nebius-r7-h100-image": "H100"}


CATALOG_PATH = ep.ENGINE_CATALOG_PATH
BAKE_GPUS = GPU_TYPES


def catalog_bases(plan):
    """Only a frozen catalog can extend the public fixture allowlist."""
    path = ROOT / CATALOG_PATH
    if plan.get("files", {}).get(CATALOG_PATH) != digest(path):
        raise ValueError("prepull requires the pinned public engine catalog")
    gpu = BAKE_GPUS.get(plan.get("kind"))
    return {
        entry["upstream"]["image"]
        for entry in json.loads(path.read_text())["engines"]
        if gpu in entry["gpu_types"]
    }


def prepull_images(plan, models, engines=()):
    """Return the plan's pre-pull refs: unique, digest-pinned approved runtime images.

    Without a ``prepull_images`` key the plan takes ``engines``, the catalog engine images for
    its GPU type and driver (ADR-150 item 3), so an app built on a catalog engine finds its base
    layers already in the image. An explicit list (``[]`` included) is used as given; besides
    fixture and catalog engine images it may name the frozen catalog's public upstream bases.
    """
    images = plan.get("prepull_images")
    if images is None:
        images = list(engines)
    allowed = {model["image"] for model in models.values() if model.get("image")} | set(engines)
    if (
        not isinstance(images, list)
        or len(images) > MAX_PREPULL_IMAGES
        or not all(isinstance(i, str) and PINNED_IMAGE.fullmatch(i) for i in images)
        or len(set(images)) != len(images)
        or (not set(images) <= allowed and not set(images) <= allowed | catalog_bases(plan))
    ):
        raise ValueError(
            "prepull images must be unique digest-pinned approved runtime or catalog engine images"
        )
    return list(images)


def plan_engine_images(plan):
    """The catalog engine images for the plan's GPU type under its profile's pinned driver."""
    if plan.get("kind") not in GPU_TYPES or not plan.get("profile"):
        return []
    return ep.profile_engine_images(ROOT / plan["profile"])


def plan_prepull_images(plan):
    """The refs a plan bakes in; catalog engine images require the catalog to be pinned."""
    engines = plan_engine_images(plan)
    images = prepull_images(plan, json.loads((ROOT / MODELS_PATH).read_text()), engines)
    require_catalog_pin(plan, images, engines)
    return images


def require_catalog_pin(plan, images, engines):
    """A plan that bakes catalog engine images pins the catalog file it read them from."""
    if set(images) & set(engines) and ep.ENGINE_CATALOG_PATH not in plan.get("files", {}):
        raise ValueError(f"unpinned bake input: {ep.ENGINE_CATALOG_PATH}")


def bake_disk_gib(images):
    """The one accepted builder disk size for a plan with or without pre-pulled runtimes."""
    return PREPULL_DISK_GIB if images else BASE_DISK_GIB


def provision_timeout_s(images):
    """The remote provisioning bound, extended by one pull window per pre-pulled runtime."""
    return BASE_PROVISION_TIMEOUT_S + PREPULL_TIMEOUT_S * len(images)


IMAGE_ID = re.compile(r"sha256:[0-9a-f]{64}")
# One line per ref: the local image ID, then every repo digest docker holds for it.
PREPULLED_FORMAT = "{{.Id}}{{range .RepoDigests}} {{.}}{{end}}"


def prepulled_record(images, output):
    """Pair each pre-pulled ref with its image ID and the repo digest carrying its manifest.

    The worker's mirror pull carries the same manifest digest (pkg/appspec/image_proof.go),
    so the repo digest, not the local ID, is the value to compare later.
    """
    lines = output.splitlines()
    if len(lines) != len(images):
        raise RuntimeError("prepulled image inspection does not cover every ref")
    record = {}
    for ref, line in zip(images, lines, strict=True):
        image_id, *digests = line.split()
        manifest = "@" + ref.split("@", 1)[1]
        matching = [d for d in digests if d.endswith(manifest)]
        if not IMAGE_ID.fullmatch(image_id) or not matching:
            raise RuntimeError(f"prepulled image {ref} is not present with its manifest digest")
        record[ref] = {"id": image_id, "repo_digest": matching[0]}
    return record


def provision_command(verification, images):
    """The remote provisioning line; refs are validated, then shell-quoted as one variable."""
    script = "bash /tmp/r7-build/provision-r7-gpu.sh"
    if not images:
        return f"{verification} && sudo {script}"
    # `sudo env` sets the variable without relying on sudoers allowing VAR=value.
    images_arg = shlex.quote(" ".join(images))
    return f"{verification} && sudo env R7_PREPULL_IMAGES={images_arg} {script}"


def validate(plan):
    """Reject unpinned artifacts or a widened topology before any cloud operation."""
    gpu_type = GPU_TYPES.get(plan.get("kind"))
    images = plan_prepull_images(plan)
    if (
        gpu_type is None
        or plan.get("plan_sha256") != plan_digest(plan)
        or plan.get("max_instances") != 1
        or plan.get("max_wall_clock_s") != 7200
        or (plan.get("platform"), plan.get("preset")) != sn.R7_GPU_PRESETS[gpu_type]
        or plan.get("disk_gib") != bake_disk_gib(images)
        or plan.get("region") != "eu-north1"
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
    ):
        raise ValueError("a frozen bounded single-GPU image plan is required")
    network = ipaddress.ip_network(plan["operator_cidr"])
    if network.version != 4 or network.prefixlen != 32:
        raise ValueError("builder SSH must be restricted to the operator IPv4 /32")
    if not re.fullmatch(r"r7img-[a-z0-9-]{3,40}", plan["run_id"]):
        raise ValueError("invalid bake run ID")
    for relative, sha256 in plan["files"].items():
        path = (ROOT / relative).resolve()
        if not path.is_relative_to(ROOT.resolve()) or digest(path) != sha256:
            raise ValueError(f"bake file drift: {relative}")
    for key in ("agent", "profile", "provision", "artifact_manifest", "runner"):
        if plan[key] not in plan["files"]:
            raise ValueError(f"unpinned bake input: {key}")
    if plan["runner"] != str(Path(__file__).resolve().relative_to(ROOT.resolve())):
        raise ValueError("the executing bake runner must be pinned")
    profile = json.loads((ROOT / plan["profile"]).read_text())
    artifacts = json.loads((ROOT / plan["artifact_manifest"]).read_text())
    variant = plan.get("worker_image")
    if variant is None:
        # Legacy plans bake the GPU type's original profile.
        accepted = ROOT / f"infra/worker-ami/gpu/{gpu_type.lower()}.json"
        if profile != json.loads(accepted.read_text()):
            raise ValueError("bake profile differs from the accepted GPU runtime profile")
    else:
        check_worker_image(plan, gpu_type, profile, artifacts)
    directory = Path(plan["artifact_manifest"]).parent
    for artifact in artifacts.values():
        path = str(directory / artifact["file"])
        if (
            plan["files"].get(path) != artifact["sha256"]
            or (ROOT / path).stat().st_size != artifact["size"]
        ):
            raise ValueError("bake runtime artifact is not frozen")


def check_worker_image(plan, gpu_type, profile, artifacts):
    """A named image variant (ADR-148): its profile, its manifest and its driver table agree.

    The image's driver (manifest installer = profile driver_version, which the worker preflight
    enforces at boot) must have a recorded CUDA maximum equal to the variant's declared one, so
    the catalog's cuda.driver_max can never disagree with what the image actually runs.
    """
    images = wi.load_images()
    name = plan["worker_image"]
    image = images.get(name)
    if image is None or image["gpu_type"] != gpu_type or image["status"] != "pending_bake":
        raise ValueError(f"worker image {name!r} is not a pending {gpu_type} variant")
    if plan["profile"] != image["gpu_profile"] or plan["files"][plan["profile"]] != image["gpu_profile_sha256"]:
        raise ValueError("bake profile differs from the worker image's pinned profile")
    if plan["artifact_manifest"] != image["artifact_manifest"]:
        raise ValueError("bake manifest is not the worker image's manifest")
    if artifacts != json.loads((ROOT / image["manifest_source"]).read_text()):
        raise ValueError("bake manifest differs from the reviewed manifest in the repository")
    if artifacts["driver"]["file"] != f"NVIDIA-Linux-x86_64-{profile['driver_version']}.run":
        raise ValueError("manifest driver differs from the profile's driver")
    if wi.driver_cuda_max(profile["driver_version"]) != image["cuda_driver_max"]:
        raise ValueError("the driver's CUDA maximum differs from the image's declared one")
    if (profile.get("gpu_count") or 1) > 1 and not {"fabricmanager", "nscq"} <= set(artifacts):
        raise ValueError("a multi-GPU image needs the pinned fabric manager and NSCQ")
    if plan.get("driver_cuda") != str(wi.DRIVER_CUDA_PATH.relative_to(wi.ROOT)) or plan["driver_cuda"] not in plan["files"]:
        raise ValueError("a worker image bake pins the driver CUDA table it checks against")


CUDA_LINE = re.compile(r"CUDA Version:\s*([0-9]{1,3}\.[0-9]{1,3})")


def reported_cuda(nvidia_smi_output):
    """The driver's CUDA maximum from nvidia-smi's banner."""
    match = CUDA_LINE.search(nvidia_smi_output)
    if not match:
        raise RuntimeError("nvidia-smi did not report a CUDA version")
    return match.group(1)


def inventory(cli, project, run_id, kind):
    """Every page, restricted to the bake's own label."""
    service = "compute" if kind in ("instance", "disk", "image") else "vpc"
    reply = cli(service, kind, "list", "--parent-id", project, "--all")
    if reply.get("next_page_token"):
        raise RuntimeError("Nebius --all left an unconsumed page")
    return [
        r["metadata"]["id"]
        for r in reply.get("items", [])
        if (r["metadata"].get("labels") or {}).get("run") == run_id
    ]


def cleanup(cli, plan, *, keep_image=None):
    """Delete only labelled resources, then independently list again; errors remain errors."""
    errors, groups_seen = [], set()
    for kind in ("instance", "disk", "image", "security-group"):
        try:
            for identity in inventory(cli, plan["project"], plan["run_id"], kind):
                if kind == "image" and identity == keep_image:
                    continue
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
    remaining = {}
    remaining["security-rule"] = []
    for group in groups_seen:
        try:
            answer = cli("vpc", "security-rule", "list", "--parent-id", group, "--all")
            if answer.get("next_page_token"):
                raise RuntimeError("security-rule verification left an unconsumed page")
            remaining["security-rule"].extend(r["metadata"]["id"] for r in answer.get("items", []))
        except sn.NebiusNotFound:
            pass
        except Exception as error:
            errors.append(f"verify rules: {str(error)[-400:]}")
    for kind in ("instance", "disk", "image", "security-group"):
        try:
            remaining[kind] = [
                i
                for i in inventory(cli, plan["project"], plan["run_id"], kind)
                if not (kind == "image" and i == keep_image)
            ]
        except Exception as error:
            errors.append(f"verify {kind}: {str(error)[-400:]}")
    return {
        "verified_empty": not errors and not any(remaining.values()),
        "remaining": remaining,
        "errors": errors,
        "retained_image": keep_image,
    }


def wait_state(read, ready, deadline, *, clock=time.monotonic, sleep=time.sleep):
    """Wait for asynchronous provider completion, bounded by the bake's remaining time."""
    while clock() < deadline:
        row = read()
        state = row.get("status", {}).get("state")
        if state == ready:
            return row
        if state in ("ERROR", "FAILED", "DELETED"):
            raise RuntimeError(f"provider resource entered {state}")
        sleep(min(3, max(0, deadline - clock())))
    raise TimeoutError(f"provider resource did not reach {ready} before bake deadline")


class Bake:
    """Own one builder and memory-only SSH key until cleanup is verified."""

    def __init__(self, plan, work, owner):
        """Bind immutable inputs, deadline and memory-only SSH-agent environment."""
        self.plan, self.work, self.owner = plan, work, owner
        self.deadline = time.monotonic() + plan["max_wall_clock_s"] - 900
        self.environment = dict(os.environ)
        self.ssh_agent = None
        self.result = {
            "run_id": plan["run_id"],
            "plan_sha256": plan["plan_sha256"],
            "status": "running",
            "resources": {},
            "environment": "real GPU",
        }

    def save(self):
        """Keep resource IDs and the first failure before any next mutation."""
        harness.atomic(self.work / "result.json", json.dumps(self.result, indent=2) + "\n")

    def cli(self, *args, cleanup_only=False):
        """No automatic API retry, especially after an ambiguous create."""
        if not cleanup_only and time.monotonic() >= self.deadline:
            raise TimeoutError("bake deadline reached; time reserved for cleanup")
        # A GPU instance create can queue on capacity far past 180s; 900s bounds it while
        # still leaving the bake's wall clock room for cleanup.
        return sn.nebius_cli(*args, "--retries", "1", timeout=900)

    def command(self, *args, input=None, timeout=120, check=True, log=None):
        """Run one bounded local/SSH process; captured output never contains private keys."""
        remaining = int(self.deadline - time.monotonic())
        if remaining <= 0:
            raise TimeoutError("bake command deadline reached")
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
                f"{args[0]} failed: "
                + reply.stderr.decode(errors="replace")[-2000:]
                + (f" (full log: {self.work / log})" if log else "")
            )
        return reply

    def register(self):
        """Register before the first cloud create under the bookkeeping lock."""
        with harness.locked(ROOT):
            state = json.loads((ROOT / harness.STATE).read_text())
            if blocking_resources(state):
                raise RuntimeError("resolve active jobs before the bake")
            state["active_resources"].append(
                {
                    "id": self.plan["run_id"],
                    "kind": "nebius-image-build",
                    "owner": self.owner,
                    "deadline": (datetime.now(UTC) + timedelta(seconds=7200)).isoformat(),
                    "cleanup": (
                        f"Inspect {self.work}/result.json; delete only run={self.plan['run_id']} "
                        f"instances/disks/images/groups in {self.plan['project']}; retain "
                        "only a successful qualified image; verify all-page listings."
                    ),
                }
            )
            state["safe_to_handoff"] = False
            harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")

    def run(self):
        """Create once, attest the real device, snapshot, and always reconcile cleanup."""
        from cryptography.hazmat.primitives import serialization
        from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

        self.register()
        p, resources = self.plan, self.result["resources"]
        self.save()
        try:
            image = self.cli("compute", "image", "get", "--id", p["source_image"])
            if (
                image["metadata"]["resource_version"] != p["source_image_resource_version"]
                or image["status"]["state"] != "READY"
                or int(image["status"]["min_disk_size_bytes"]) > p["disk_gib"] * 1024**3
            ):
                raise ValueError("source image changed or cannot fit")
            key = Ed25519PrivateKey.generate()
            private = key.private_bytes(
                serialization.Encoding.PEM,
                serialization.PrivateFormat.OpenSSH,
                serialization.NoEncryption(),
            )
            public = (
                key.public_key()
                .public_bytes(serialization.Encoding.OpenSSH, serialization.PublicFormat.OpenSSH)
                .decode()
            )
            agent = subprocess.run(["ssh-agent", "-s"], capture_output=True, text=True, check=True)
            for name in ("SSH_AUTH_SOCK", "SSH_AGENT_PID"):
                self.environment[name] = re.search(name + r"=([^;]+)", agent.stdout).group(1)
            self.ssh_agent = int(self.environment["SSH_AGENT_PID"])
            self.command("ssh-add", "-", input=private)
            del private, key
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
                "builder-egress",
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
                str(p["disk_gib"]),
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
                raise RuntimeError("builder has no running public interface")
            opts = [
                "-o",
                "BatchMode=yes",
                "-o",
                "ConnectTimeout=10",
                "-o",
                "StrictHostKeyChecking=accept-new",
                "-o",
                f"UserKnownHostsFile={self.work}/known_hosts",
            ]
            target = "ubuntu@" + host
            for _ in range(60):
                if (
                    self.command("ssh", *opts, target, "true", timeout=15, check=False).returncode
                    == 0
                ):
                    break
                time.sleep(3)
            else:
                raise RuntimeError("builder SSH never became ready")
            self.command(
                "ssh",
                *opts,
                target,
                "cloud-init status --wait && mkdir -p /tmp/r7-build",
                timeout=300,
            )
            uploads = [ROOT / p[key] for key in ("artifact_manifest", "agent", "provision")]
            if p.get("driver_cuda"):
                uploads.append(ROOT / p["driver_cuda"])
            self.command("scp", *opts, *map(str, uploads), target + ":/tmp/r7-build/", timeout=600)
            self.command(
                "scp", *opts, str(ROOT / p["profile"]),
                target + ":/tmp/r7-build/gpu-profile.json", timeout=600,
            )
            agent_sha, profile_sha = p["files"][p["agent"]], p["files"][p["profile"]]
            verification = (
                f"echo '{agent_sha}  /tmp/r7-build/sema-linux' | sha256sum -c - && "
                f"echo '{profile_sha}  /tmp/r7-build/gpu-profile.json' | sha256sum -c -"
            )
            images = plan_prepull_images(p)
            self.command(
                "ssh",
                *opts,
                target,
                provision_command(verification, images),
                timeout=provision_timeout_s(images),
                log="provision.log",
            )
            if images:
                # Record what the image now carries; the worker's mirror pull must match these.
                present = self.command(
                    "ssh",
                    *opts,
                    target,
                    "sudo docker image inspect --format "
                    + shlex.quote(PREPULLED_FORMAT)
                    + " "
                    + " ".join(images),
                    timeout=60,
                )
                self.result["prepulled_images"] = prepulled_record(
                    images, present.stdout.decode()
                )
                self.save()
            packages = self.command(
                "ssh", *opts, target, "dpkg-query -W -f='${Package}=${Version}\\n'", timeout=60
            )
            (self.work / "os-packages.txt").write_bytes(packages.stdout)
            # Independently record the same UUID from host and inside a container through the
            # platform GPU contract (--gpus device=<uuid>) after the shipped gate passed.
            query = (
                "--query-gpu=uuid,name,memory.total,driver_version --format=csv,noheader,nounits"
            )
            host_gpu = (
                self.command("ssh", *opts, target, "nvidia-smi " + query).stdout.decode().strip()
            )
            gpu_uuid = host_gpu.split(",")[0].strip()
            # The driver must report exactly the CUDA maximum the catalog will declare for it.
            cuda = reported_cuda(self.command("ssh", *opts, target, "nvidia-smi").stdout.decode())
            profile_driver = json.loads((ROOT / p["profile"]).read_text())["driver_version"]
            if cuda != wi.driver_cuda_max(profile_driver):
                raise RuntimeError(f"driver {profile_driver} reports CUDA {cuda}, not its recorded maximum")
            if not re.fullmatch(r"GPU-[0-9a-fA-F-]{36}", gpu_uuid):
                raise RuntimeError("invalid host GPU UUID")
            helper = (
                "python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3"
            )
            inside = (
                self.command(
                    "ssh",
                    *opts,
                    target,
                    "sudo docker run --rm --network none --gpus device="
                    + gpu_uuid
                    + " --entrypoint nvidia-smi "
                    + helper
                    + " "
                    + query,
                )
                .stdout.decode()
                .strip()
            )
            if host_gpu != inside:
                raise RuntimeError("CDI GPU differs from the host GPU")
            # Key name is historical: cdi_uuid holds the device UUID as seen inside the
            # container through the platform GPU contract (--gpus), verified above.
            self.result["preflight"] = {
                "passed": True,
                "environment": "real GPU",
                "gpu_uuid": gpu_uuid,
                "cdi_uuid": inside.split(",")[0].strip(),
                "host_inventory": host_gpu,
                "profile_sha256": profile_sha,
                "agent_sha256": agent_sha,
                "gpu_type": json.loads((ROOT / p["profile"]).read_text())["gpu_type"],
                "driver_version": profile_driver,
                "cuda_driver_max": cuda,
                **({"worker_image": p["worker_image"]} if p.get("worker_image") else {}),
            }
            self.save()
            self.command(
                "ssh",
                *opts,
                target,
                "sudo sh -c 'rm -rf /tmp/r7-build; rm -f /root/.ssh/authorized_keys "
                "/home/*/.ssh/authorized_keys /etc/ssh/ssh_host_*; cloud-init clean --logs'",
                timeout=60,
            )
            self.cli("compute", "instance", "stop", "--id", vm)
            wait_state(
                lambda: self.cli("compute", "instance", "get", "--id", vm), "STOPPED", self.deadline
            )
            image = self.cli(
                "compute",
                "image",
                "create",
                "--parent-id",
                p["project"],
                "--name",
                p["run_id"],
                "--labels",
                "run=" + p["run_id"],
                "--source-disk-id",
                disk,
                "--cpu-architecture",
                "AMD64",
                "--description",
                "R7 " + self.result["preflight"]["gpu_type"] + " agent sha256:" + agent_sha
                + " profile sha256:" + profile_sha,
            )["metadata"]["id"]
            resources["image"] = image
            self.save()
            row = wait_state(
                lambda: self.cli("compute", "image", "get", "--id", image), "READY", self.deadline
            )
            self.result["preflight"]["image_id"] = image
            self.result["image_min_disk_size_bytes"] = int(row["status"]["min_disk_size_bytes"])
            self.result["status"] = "pass"
        except BaseException as error:
            self.result.update(status="fail", error=f"{type(error).__name__}: {error}")
        finally:
            with shielded_from_interrupts():
                self.finish()
        return self.result

    def finish(self):
        """Reconcile temporary resources and retire the registration only after proof."""
        p, resources = self.plan, self.result["resources"]
        self.save()
        keep = resources.get("image") if self.result["status"] == "pass" else None
        self.result["cleanup"] = cleanup(
            lambda *args: self.cli(*args, cleanup_only=True), p, keep_image=keep
        )
        if self.ssh_agent:
            try:
                stopped = subprocess.run(
                    ["ssh-agent", "-k"], env=self.environment, capture_output=True, timeout=10
                )
                if stopped.returncode:
                    raise RuntimeError("ssh-agent stop failed")
            except Exception:
                self.result["cleanup"]["verified_empty"] = False
                self.result["cleanup"]["errors"].append("could not stop the ephemeral SSH agent")
        self.save()
        if self.result["cleanup"]["verified_empty"]:
            if self.result["status"] == "pass" and self.result.get("preflight"):
                self.result["preflight"]["cleanup_verified"] = True
                harness.atomic(
                    self.work / "preflight.json",
                    json.dumps(self.result["preflight"], indent=2) + "\n",
                )
            with harness.locked(ROOT):
                state = json.loads((ROOT / harness.STATE).read_text())
                state["active_resources"] = [
                    r for r in state["active_resources"] if r.get("id") != p["run_id"] or r.get("owner") != self.owner
                ]
                state["safe_to_handoff"] = not state["active_resources"]
                harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")
        self.save()


def main():
    """Validate by default; --run claims once and executes the user's approved frozen bake."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--work", type=Path)
    parser.add_argument("--run", action="store_true")
    args = parser.parse_args()
    plan = json.loads(args.plan.read_text())
    validate(plan)
    if not args.run:
        print(json.dumps({"valid": True, "plan_sha256": plan["plan_sha256"]}))
        return
    if args.work is None:
        parser.error("--run requires a new work directory")
    work = args.work.resolve()
    work.mkdir(mode=0o700)
    claim(plan, work)

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("R7 bake interrupted; reconciling cleanup")

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)
    outcome = Bake(plan, work, os.environ["CODEX_THREAD_ID"]).run()
    print(
        json.dumps(
            {
                "status": outcome["status"],
                "cleanup": outcome["cleanup"],
                "result": str(work / "result.json"),
            }
        )
    )
    raise SystemExit(
        0 if outcome["status"] == "pass" and outcome["cleanup"]["verified_empty"] else 1
    )


if __name__ == "__main__":
    main()
