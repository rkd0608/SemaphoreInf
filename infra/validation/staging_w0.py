"""Run the frozen W0 AWS rehearsal once, from staging creation to verified teardown."""

import argparse
import contextlib
import getpass
import hashlib
import json
import os
import re
import secrets
import shlex
import shutil
import signal
import subprocess
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path
from urllib.parse import urlencode, urlsplit

import staging_nebius
from ec2_run import ROOT, Run, Shell, blocking_resources, plan_digest, register
from staging_boot import bootstrap_staging, digest
from staging_capacity import resolve
from staging_database import validate_database
from staging_evidence import join_w0_observations

TRANSPORTS = ("websocket", "webrtc")
PARAMETERS = (
    "api-runtime",
    "gateway-runtime",
    "controller-runtime",
    "turn-control-token",
    "analytics-runtime",
    "nebius-runtime",
)
# The controller's Nebius service-account key (user-held; read into memory only for a fleet run).
NEBIUS_SERVICE_ACCOUNT = Path.home() / ".config/semaphore/nebius/controller-sa.json"


def temporary_aws_session() -> bool:
    """Check the session without printing or storing its credential values."""
    if os.environ.get("AWS_SESSION_TOKEN"):
        return True
    profile = os.environ.get("AWS_PROFILE")
    if not profile:
        return False
    result = subprocess.run(
        ["aws", "configure", "export-credentials", "--profile", profile, "--format", "process"],
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    return result.returncode == 0 and bool(json.loads(result.stdout).get("SessionToken"))


# A W0 packet runs its two fixtures on one worker; a suite packet runs the load harness's
# workloads on several (Plan 20 phase 5). Each kind has its own run prefix and window.
KINDS = {"aws-staging-w0": ("w0", "w0"), "aws-staging-suite": ("s5", "w1")}
RUNNER_CODE = ("infra/localstack/", "infra/validation/")
HARNESS_SOURCES = {"infra/localstack/target.py", "infra/localstack/staging_target.py"}


def worker_cluster_of_run(instance: dict, run_id: str) -> bool:
    """True when the instance's semaphore:cluster tag is the run or one of its placements."""
    tags = {t.get("Key"): t.get("Value") for t in instance.get("Tags") or []}
    cluster = tags.get("semaphore:cluster") or ""
    return cluster == run_id or cluster.startswith(run_id + "-")


def copy_staging_terraform(destination: Path) -> None:
    """Copy the pinned staging configuration without any prior state or provider installation."""
    for source in ("staging", "modules/staging-turn"):
        shutil.copytree(
            ROOT / "infra/terraform" / source,
            destination / source,
            ignore=shutil.ignore_patterns(".terraform", "*.tfstate*"),
        )


# An H100 suite invocation is bounded to two hours. A Plan 31 M0 packet gets the W0 suite's four
# (user 2026-12-06), so the two-hour platform soak (pl-12-soak) runs at full length; the stack is
# kept between M0 rows either way, so this bounds one invocation, not the H100's time up.
H100_WALL_CLOCK_S = 2 * 3600
M0_H100_WALL_CLOCK_S = 4 * 3600


def h100_wall_clock_s(plan):
    """The longest one H100 suite invocation may run: four hours for an M0 packet, else two."""
    return M0_H100_WALL_CLOCK_S if plan.get("plan31_m0") is True else H100_WALL_CLOCK_S


def validate(
    plan: dict,
    inputs: Path,
    *,
    harness_may_drift: bool = False,
    teardown_only: bool = False,
    retained_pilot: bool = False,
    retained_domain: bool = False,
) -> None:
    """Refuse drift before obtaining credentials or creating resources.

    Attach permits changes to the runner. Teardown and a retained pilot attachment may use
    the frozen binaries after local build inputs change. A pilot append records the bootstrap
    source drift and reads back the live binaries. Terraform and artifacts stay pinned.
    """
    if plan.get("kind") not in KINDS or plan.get("plan_sha256") != plan_digest(plan):
        raise ValueError("a frozen W0 or suite packet is required")
    suite = plan["kind"] == "aws-staging-suite"
    if "plan31_m0" in plan and type(plan["plan31_m0"]) is not bool:
        raise ValueError("plan31_m0 must be boolean")
    if plan.get("plan31_m0") is True and not suite:
        raise ValueError("Plan 31 M0 requires a suite packet")
    if not teardown_only:
        validate_database(plan)
    if "plan28_dispatch" in plan:
        sys.path.insert(0, str(ROOT / "infra/localstack"))
        from plan28_dispatch import validate_dispatch

        validate_dispatch(plan)
    prefix, window = KINDS[plan["kind"]]
    config = plan["inputs"]
    if not re.fullmatch(rf"{prefix}-[a-z0-9-]{{2,27}}", config["run_id"]):
        raise ValueError("use a unique run identifier for the packet kind")
    if not 600 <= plan["max_wall_clock_s"] <= 4 * 3600:
        raise ValueError("set a W0 deadline from 10 minutes to four hours")
    if config["terraform"]["run_id"] != config["run_id"] or any(
        config["terraform"][key] != config[key] for key in ("account_id", "region")
    ):
        raise ValueError("Terraform identity and window must match the packet")
    tf = config["terraform"]
    if config.get("admission_mode", "go") not in ("go", "function"):
        raise ValueError("admission_mode must be go or function")
    if "capacity_wakeups" in config and type(config["capacity_wakeups"]) is not bool:
        raise ValueError("capacity_wakeups must be boolean")
    private_workers = (config.get("nebius") or {}).get("private", False)
    if bool(tf.get("worker_links")) != bool(private_workers):
        raise ValueError("Terraform gateway links must match the private worker profile")
    capacity = config["capacity"]
    if bool(capacity.get("nebius_gpu")) != bool((config.get("nebius") or {}).get("gpu")):
        raise ValueError("Nebius GPU profile and capacity mode must agree")
    nebius_listener = capacity.get("nebius_gpu") or (
        plan.get("r8_observation") and config.get("nebius")
    )
    if not harness_may_drift and bool(tf.get("nebius_worker_ingress")) != bool(nebius_listener):
        raise ValueError("the dedicated worker listener must match Nebius GPU staging mode")
    if capacity.get("nebius_gpu"):
        receipt = config.get("r7_preflight") or {}
        nebius = config["nebius"]
        staging_nebius.gpu_runtime(nebius)
        if nebius["cap"] != capacity["peak_worker_count"]:
            raise ValueError("Nebius profile cap must match the explicit GPU worker count")
        if nebius["gpu"]["type"] == "H100" and plan["max_wall_clock_s"] > h100_wall_clock_s(plan):
            raise ValueError(
                "the R7 H100 suite is bounded to two hours"
                + (" (four for a Plan 31 M0 packet)" if plan.get("plan31_m0") is True else "")
            )
        if (
            plan.get("maximum_attempts") != 1
            or plan.get("no_retries") is not True
            or receipt.get("environment") != "real GPU"
            or receipt.get("passed") is not True
            or receipt.get("cleanup_verified") is not True
            or not receipt.get("gpu_uuid")
            or receipt.get("gpu_uuid") != receipt.get("cdi_uuid")
            or receipt.get("image_id") != nebius["image_id"]
            or receipt.get("profile_sha256") != nebius["gpu_profile_sha256"]
            or receipt.get("agent_sha256") != config["agent_sha256"]
            or receipt.get("gpu_type", "L40S") != nebius["gpu"]["type"]
        ):
            raise ValueError(
                "R7 requires the matching real-device bake/cleanup receipt and one attempt"
            )
    if capacity.get("window") != window:
        raise ValueError("frozen capacity window does not match the packet kind")
    expected_capacity = resolve(
        window=window,
        worker_count=capacity["peak_worker_count"] if suite else None,
        standard_vcpus=capacity["standard_vcpu_budget"],
        gateway_count=tf["gateway_count"],
        service_type=tf["service_instance_type"],
        relay_type=tf["relay_instance_type"],
        builder_type=tf["builder_instance_type"],
        worker_type=config["worker_instance_type"],
        nebius_gpu=capacity.get("nebius_gpu", False),
        nebius_gpu_type=(config.get("nebius", {}).get("gpu") or {}).get("type", "L40S"),
        nebius_gpu_count=capacity["peak_worker_count"] if capacity.get("nebius_gpu") else 1,
        build_worker_ami=tf.get("build_worker_ami", True),
    )
    if capacity != expected_capacity or (
        config["applied_standard_vcpu_quota"] < capacity["required_standard_vcpus"]
    ):
        raise ValueError("frozen W0 capacity does not match the topology and quota")
    if capacity.get("nebius_gpu"):
        if "r7_probe" not in plan["files"] or "gpu-profile.json" not in plan["artifacts"]:
            raise ValueError("R7 needs its frozen fixture client and GPU runtime profile")
        if plan["artifacts"]["gpu-profile.json"] != config["nebius"]["gpu_profile_sha256"]:
            raise ValueError("R7 runtime profile differs from its frozen artifact")
        gpu_type = config["nebius"]["gpu"]["type"].lower()
        profile = ROOT / f"infra/worker-ami/gpu/{gpu_type}.json"
        if plan["artifacts"]["gpu-profile.json"] != digest(profile):
            raise ValueError("R7 runtime profile differs from the selected GPU profile")
    expected_fixtures = set(TRANSPORTS) | (
        {"gpu_echo", "speaches", "http_llm"} if capacity.get("nebius_gpu") else set()
    )
    if "plan28_capacity" in plan:
        sys.path.insert(0, str(ROOT / "infra/localstack"))
        from capacity_execution import validate_template

        cfg = plan["plan28_capacity"]
        expected_fixture = "gpu_echo" if capacity.get("nebius_gpu") else "websocket"
        if not suite or not isinstance(cfg, dict) or cfg.get("fixture") != expected_fixture:
            raise ValueError("Capacity fixture must match the frozen suite placement")
        # A combined capacity cohort must fit its selected phase, not merely the
        # larger suite window, before any infrastructure is created.
        capacity_window = (
            validate_dispatch(plan)["bench-capacity"]
            if "plan28_dispatch" in plan
            else plan["max_wall_clock_s"]
        )
        validate_template(cfg, inputs, capacity["peak_worker_count"], capacity_window)
    if set(plan["fixtures"]) - {"http_stream"} != expected_fixtures:
        raise ValueError("W0 requires both fixtures")
    if not re.fullmatch(r"ami-[a-f0-9]{17}", config["terraform"]["relay_ami"]):
        raise ValueError("a pinned Amazon Linux base AMI is required")
    required = set(plan["files"].values())
    for fixture in plan["fixtures"].values():
        required.update(fixture[key] for key in ("spec", "workload"))
        if fixture.get("remote_image"):
            if not suite or not capacity.get("nebius_gpu") or "image_archive" in fixture:
                raise ValueError(
                    "remote GPU fixture needs an R7 suite packet, without a local archive"
                )
            required.add(fixture["image_descriptor"])
            descriptor = json.loads((inputs / fixture["image_descriptor"]).read_text())
            spec = json.loads((inputs / fixture["spec"]).read_text())
            if (
                descriptor != {"image": fixture["remote_image"]}
                or spec.get("image") != fixture["remote_image"]
                or not re.fullmatch(r"[a-z0-9./_-]+@sha256:[0-9a-f]{64}", fixture["remote_image"])
                or spec.get("gpu") != config["nebius"]["gpu"]
                or spec.get("placement")
                != {"providers": ["nebius"], "gpu_types": [config["nebius"]["gpu"]["type"]]}
            ):
                raise ValueError(
                    "remote image/spec/descriptor must name the same pinned GPU fixture"
                )
        else:
            required.add(fixture["image_archive"])
        source = (inputs / fixture["artifact_source"]).resolve()
        if not source.is_relative_to(inputs.resolve()) or not source.is_dir():
            raise ValueError("fixture artifact source must be in the frozen packet")
        required.update(
            str(path.relative_to(inputs)) for path in source.rglob("*") if path.is_file()
        )
    if not required <= plan["artifacts"].keys():
        raise ValueError("each fixture and bootstrap artifact requires a digest")
    for name in ("agent", "cli", "rds_ca", "clickhouse"):
        if config[f"{name}_sha256"] != plan["artifacts"][plan["files"][name]]:
            raise ValueError(f"bootstrap pin does not match the artifact manifest: {name}")
    for root, pinned in ((inputs, plan["artifacts"]), (ROOT, plan["sources"])):
        for name, expected in pinned.items():
            path = (root / name).resolve()
            if not path.is_relative_to(root.resolve()):
                raise ValueError(f"W0 source or artifact drift: {name}")
            permitted_source_drift = root is ROOT and (
                (harness_may_drift and name.startswith(RUNNER_CODE))
                or (retained_pilot and name == "infra/staging/service-bootstrap.sh")
                or (
                    (teardown_only or retained_pilot)
                    and name in plan.get("source_provenance", {})
                    and not name.startswith("infra/")
                )
            )
            if retained_domain and root is ROOT and name == "infra/terraform/staging/edge.tf":
                edge = path.read_bytes()
                lifecycle = b"\n  lifecycle {\n    create_before_destroy = true\n  }\n"
                permitted_source_drift = (
                    harness_may_drift
                    and edge.count(lifecycle) == 1
                    and hashlib.sha256(edge.replace(lifecycle, b"", 1)).hexdigest() == expected
                )
            if not permitted_source_drift and digest(path) != expected:
                raise ValueError(f"W0 source or artifact drift: {name}")
    names = set()
    for transport, fixture in plan["fixtures"].items():
        if suite:
            break  # the suite's workloads write their own specs and load profiles
        workload = json.loads((inputs / fixture["workload"]).read_text())
        if workload["sessions"] != 1 or workload["concurrency"] != 1:
            raise ValueError("W0 accepts one client session per fixture")
        spec = json.loads((inputs / fixture["spec"]).read_text())
        name = spec["name"]
        if (
            name in names
            or spec["gpu"]["count"] != 0
            or spec["scaling"] != {"min_warm": 1, "max_replicas": 1}
            or spec["recycle"] != "restart_after_session"
            or bool(spec.get("webrtc")) != (transport == "webrtc")
        ):
            raise ValueError("each W0 app needs its own name and one recyclable CPU replica")
        names.add(name)
    for directory in (
        "infra/terraform/staging",
        "infra/terraform/modules/staging-turn",
        "infra/staging",
        "infra/worker-ami",
        "infra/migrations",
    ):
        for path in (ROOT / directory).iterdir():
            if (
                path.is_file()
                and (path.suffix in (".tf", ".sql", ".sh") or path.name == ".terraform.lock.hcl")
                and str(path.relative_to(ROOT)) not in plan["sources"]
            ):
                raise ValueError(f"unpinned deployed source: {path.name}")
    if (
        not {
            "infra/validation/staging_w0.py",
            "infra/validation/staging_boot.py",
            "infra/validation/staging_capacity.py",
            "infra/validation/staging_evidence.py",
            "infra/validation/ec2_run.py",
        }
        <= plan["sources"].keys()
    ) or (suite and not HARNESS_SOURCES <= plan["sources"].keys()):
        raise ValueError("the runner sources must be pinned")
    if "nebius" in config:
        # A fleet run (R6): its Nebius inputs and the code that acts on them are frozen too.
        staging_nebius.validate_inputs(config["nebius"])
        if "infra/validation/staging_nebius.py" not in plan["sources"]:
            raise ValueError("the Nebius runner source must be pinned")
    if config.get("database") and "infra/validation/staging_database.py" not in plan["sources"]:
        raise ValueError("the D6 database runner source must be pinned")


def cli_utc(moment: datetime) -> str:
    """Format an aware time as the CLI's RFC 3339 UTC form ending in Z."""
    if moment.utcoffset() is None:
        raise ValueError("CLI timestamps must be timezone-aware")
    return moment.astimezone(UTC).isoformat().replace("+00:00", "Z")


GONE_STATES = ("shutting-down", "terminated", "stopping", "stopped")
SHIELDED_SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)


@contextlib.contextmanager
def shielded_from_interrupts():
    """Let teardown finish through repeated Ctrl-C, SIGTERM or a closed terminal."""

    def ignore(number, _frame):
        name = signal.Signals(number).name
        with contextlib.suppress(OSError):
            print(f"W0 teardown in progress; ignoring {name}", file=sys.stderr, flush=True)

    previous = {number: signal.signal(number, ignore) for number in SHIELDED_SIGNALS}
    try:
        yield
    finally:
        for number, handler in previous.items():
            signal.signal(number, handler)


# An automatic RDS snapshot is re-checked SNAPSHOT_CHECKS times, 30 s apart (10 minutes).
SNAPSHOT_CHECKS = 20


def replacement_addresses(changes):
    """Identify actions that may remove or replace a retained resource."""
    return {
        address
        for address, row in changes.items()
        if not set(row["change"]["actions"]) <= {"no-op", "read", "create", "update"}
    }


def turn_association_drift(changes, disallowed):
    """Recognize the existing relay's EIP causing EC2 to report public-IP association."""
    relay, association = "module.turn.aws_instance.relay", "module.turn.aws_eip_association.relay"
    if disallowed != {relay, association}:
        return False
    instance = changes[relay]["change"]
    eip = changes[association]["change"]
    if instance.get("replace_paths") != [["associate_public_ip_address"]]:
        return False
    before = instance["before"]
    return (
        before.get("associate_public_ip_address") is True
        and instance["after"].get("associate_public_ip_address") is False
        and before.get("instance_state") == "running"
        and eip.get("replace_paths") == [["instance_id"]]
        and eip["before"].get("instance_id") == before["id"]
    )


# Systems Manager returns at most 24,000 characters of a command's output inline. An operator
# reply such as a kept stack's allocation ledger outgrows that after a day of rows, and the cut
# JSON failed M0's controller-restart. The host compresses the reply; JSON compresses about ten
# times, and a reply still past the cap is refused by name instead of parsed half.
SSM_INLINE_OUTPUT_CAP = 24_000


def packed_command(command):
    """Wrap one host command so its stdout comes back gzip-compressed in one base64 line."""
    return shlex.join(
        ["bash", "-o", "pipefail", "-c", f"{command} | gzip -9 | base64 | tr -d '\\n'"]
    )


def decode_packed(output):
    """Undo packed_command; refuse output the inline cap may have cut."""
    import base64
    import binascii
    import gzip

    text = output.strip()
    if len(output) >= SSM_INLINE_OUTPUT_CAP:
        raise RuntimeError(
            f"operator reply reached the {SSM_INLINE_OUTPUT_CAP}-character SSM output cap "
            "even compressed; narrow the request"
        )
    try:
        return gzip.decompress(base64.b64decode(text, validate=True)).decode()
    except (binascii.Error, OSError, EOFError) as error:
        raise RuntimeError(f"operator reply is not a complete packed payload: {error}") from error


class StagingRun(Run):
    """Reuse AWS/SSM polling and strictly observe the W0 release and transport path."""

    def __init__(self, plan, artifacts, work, cloud, *, oidc_secret, sign_in, poll_s=5):
        """Initialize one isolated W0 attempt."""
        self.artifacts, self.work = artifacts, work
        self.cli = artifacts / plan["files"]["cli"]
        self.oidc_secret = oidc_secret
        tf = plan["inputs"]["terraform"]
        self.origin = f"https://{tf['api_hostname']}"
        # Browser pages live on the console host when the plan names one (console.semafore.app).
        self.console_origin = f"https://{tf.get('console_hostname') or tf['api_hostname']}"
        self.workers, self.reports = [], {}
        self.remote_image_proofs = {}
        self.terminal_workers = {}
        self.docker = work / "docker"
        self.terraform = work / "terraform/staging"
        self.apply_started = False
        self.snapshot_poll_s = 30
        super().__init__(
            plan, artifacts / plan["files"]["agent"], cloud, sign_in=sign_in, poll_s=poll_s
        )

    def process(self, *argv, env=None, stdin=None, timeout=600, check=True):
        """Run a local CLI with process-only credentials and bounded diagnostics."""
        self.check_clock()
        left = max(1, int(self.deadline - time.monotonic()))
        base = {
            k: v
            for k, v in os.environ.items()
            if not (k.startswith(("SEMA_", "TF_VAR_")) or k == "DOCKER_CONFIG")
        }
        result = subprocess.run(
            argv,
            env={**base, "DOCKER_CONFIG": str(self.docker), **(env or {})},
            input=stdin,
            capture_output=True,
            timeout=min(timeout, left),
            check=False,
        )
        if check and result.returncode:
            # Image publication emits safe diagnostics; other commands may return credentials.
            if argv[1:3] == ("image", "publish"):
                detail = result.stderr.decode(errors="replace").strip()[-800:]
                raise RuntimeError(
                    f"{Path(argv[0]).name} image publish exited {result.returncode}: {detail}"
                )
            raise RuntimeError(f"{Path(argv[0]).name} {argv[1]} exited {result.returncode}")
        return result.stdout.decode()

    def client(self, *args, env=None):
        """Call the frozen local CLI against the staged origin."""
        return self.process(str(self.cli), *args, env={"SEMA_API_URL": self.origin, **(env or {})})

    def api(self, *args):
        """Decode the normal API response envelope."""
        return json.loads(self.client(*args, "--output", "json"))["data"]

    def tf(self, *args, timeout=None):
        """Use isolated local state and frozen Terraform variables."""
        if args[0] == "destroy":
            args += ("-input=false", "-auto-approve", "-var-file=w0.tfvars.json")
        remaining = max(1, int(self.deadline - time.monotonic()))
        limit = 3600 if args[0] in ("destroy", "state") else min(3600, remaining)
        return self.cloud.run(
            ["terraform", f"-chdir={self.terraform}", *args],
            timeout=limit if timeout is None else min(limit, timeout),
        )

    def infrastructure(self):
        """Plan and apply the frozen staging topology."""
        copy_staging_terraform(self.work / "terraform")
        self.docker.mkdir(mode=0o700)
        (self.terraform / "w0.tfvars.json").write_text(json.dumps(self.inputs["terraform"]))
        self.tf("init", "-input=false", "-lockfile=readonly")
        self.check_clock()
        self.tf("plan", "-input=false", "-var-file=w0.tfvars.json", "-out=w0.tfplan")
        self.check_clock()
        self.apply_started = True
        self.tf("apply", "-input=false", "w0.tfplan")
        self.outputs = {k: v["value"] for k, v in json.loads(self.tf("output", "-json")).items()}
        return "AWS staging resources applied"

    def resume_infrastructure(self):
        """Reconcile a partial apply on its original state without replacing resources."""
        variables = self.terraform / "w0.tfvars.json"
        if (
            json.loads(variables.read_text()) != self.inputs["terraform"]
            or not (self.terraform / "terraform.tfstate").is_file()
        ):
            raise RuntimeError("the retained Terraform state or variables are missing or changed")
        prefix = "infra/terraform/"
        workspace_sources = (prefix + "staging/", prefix + "modules/staging-turn/")
        for name, expected in self.plan["sources"].items():
            if name.startswith(workspace_sources):
                local = self.work / "terraform" / name.removeprefix(prefix)
                if digest(local) != expected:
                    raise RuntimeError(f"retained Terraform source drift: {name}")
        self.apply_started = True
        plan = "w0-recovery.tfplan"
        changes = self.recovery_plan(plan)
        disallowed = replacement_addresses(changes)
        if disallowed and turn_association_drift(changes, disallowed):
            # EC2 observed a public address after the managed EIP attached. The exact
            # retained relay needs no change; target the pending resources and recheck.
            targets = {
                name
                for name, row in changes.items()
                if set(row["change"]["actions"]) & {"create", "update"} and name not in disallowed
            }
            plan = "w0-recovery-preserve-relay.tfplan"
            changes = self.recovery_plan(plan, targets)
            disallowed = replacement_addresses(changes)
            if not targets <= changes.keys():
                raise RuntimeError("the retained plan omitted required targets")
        if disallowed:
            raise RuntimeError(
                "retained apply would remove or replace " + ", ".join(sorted(disallowed))
            )
        self.check_clock()
        self.tf("apply", "-input=false", plan)
        self.outputs = {k: v["value"] for k, v in json.loads(self.tf("output", "-json")).items()}
        return "staging infrastructure reconciled without replacements"

    def recovery_plan(self, plan, targets=()):
        """Read the exact managed-resource actions in a saved provisioning plan."""
        self.tf(
            "plan",
            "-input=false",
            "-var-file=w0.tfvars.json",
            f"-out={plan}",
            *(f"-target={name}" for name in sorted(targets)),
        )
        report = json.loads(self.tf("show", "-json", plan))
        return {change["address"]: change for change in report.get("resource_changes", [])}

    def refresh_infrastructure_outputs(self):
        """Restore outputs after a targeted apply using a state-only Terraform plan."""
        plan = "w0-recovery-outputs.tfplan"
        self.tf(
            "plan",
            "-refresh-only",
            "-input=false",
            "-var-file=w0.tfvars.json",
            f"-out={plan}",
        )
        report = json.loads(self.tf("show", "-json", plan))
        if any(
            set(row["change"]["actions"]) - {"read", "no-op"}
            for row in report.get("resource_changes", [])
        ) or any("delete" in row["change"]["actions"] for row in report.get("resource_drift", [])):
            raise RuntimeError("retained output refresh found a resource mutation or missing owner")
        self.check_clock()
        self.tf("apply", "-input=false", plan)
        self.outputs = {k: v["value"] for k, v in json.loads(self.tf("output", "-json")).items()}
        if not {"control_settings", "turn_instance_id", "services"} <= self.outputs.keys():
            raise RuntimeError("the retained staging infrastructure outputs are still incomplete")
        return "staging outputs refreshed without provider resource changes"

    def wait_online(self, instance):
        """Wait for Systems Manager to register the exact instance, while it still exists."""
        while True:
            self.check_clock()
            nodes = json.loads(
                self.aws(
                    "ssm",
                    "describe-instance-information",
                    "--filters",
                    f"Key=InstanceIds,Values={instance}",
                )
            )["InstanceInformationList"]
            if any(node["PingStatus"] == "Online" for node in nodes):
                return
            # A worker the platform or EC2 stopped never comes online. Fail now, not at the
            # run's deadline (2026-11-17 W0 polled a terminated worker for over 45 minutes).
            state = self.instance_state(instance)
            if state in GONE_STATES:
                raise RuntimeError(f"worker {instance} is {state} before it came online")
            time.sleep(self.poll_s)

    def instance_state(self, instance):
        """Return the instance's EC2 state, or None when the lookup fails transiently."""
        try:
            listed = json.loads(self.aws("ec2", "describe-instances", "--instance-ids", instance))
        except (RuntimeError, subprocess.TimeoutExpired):
            return None
        states = [
            item["State"]["Name"]
            for reservation in listed["Reservations"]
            for item in reservation["Instances"]
        ]
        return states[0] if states else None

    def boot(self):
        """Start the pinned relay and control-plane roles in order."""
        for instance in [
            self.outputs["turn_instance_id"],
            *(node["instance_id"] for node in self.outputs["services"].values()),
        ]:
            self.wait_online(instance)
        fleet = self.boot_fleet() if self.inputs.get("nebius") else None
        bootstrap_staging(
            self,
            cli=self.cli,
            rds_ca=self.artifacts / self.plan["files"]["rds_ca"],
            clickhouse=self.artifacts / self.plan["files"]["clickhouse"],
            worker_ami=self.outputs.get("worker_ami"),
            oidc_secret=self.oidc_secret,
            fleet=fleet,
        )
        self.oidc_secret = ""
        pending = dict(self.outputs["target_groups"])
        while pending:
            self.check_clock()
            for name, arn in list(pending.items()):
                observations = json.loads(
                    self.aws("elbv2", "describe-target-health", "--target-group-arn", arn)
                )["TargetHealthDescriptions"]
                expected = (
                    self.inputs["capacity"]["gateway_count"] if name == "public-gateway" else 1
                )
                if len(observations) == expected and all(
                    item["TargetHealth"]["State"] == "healthy" for item in observations
                ):
                    del pending[name]
            if pending:
                time.sleep(self.poll_s)
        return "TURN, API, gateway and controller boot scripts completed"

    @property
    def nebius_state_path(self):
        """The run's Nebius resource IDs (not secrets), kept for a later teardown."""
        return self.work / "nebius-run.json"

    def capture_worker_evidence(self):
        """Write the Nebius worker's provider-side evidence into the run directory (R7).

        Capture after a GPU workload fails and before suite teardown. The private file
        contains provider states, asynchronous operation outcomes and best-effort logs.
        Worker logs can contain enrollment material.
        """
        state = {}
        if self.nebius_state_path.exists():
            state = json.loads(self.nebius_state_path.read_text())
        evidence = staging_nebius.worker_evidence(
            staging_nebius.nebius_cli,
            nebius=self.inputs["nebius"],
            run_id=self.run_id,
            state=state,
        )
        evidence["warning"] = (
            "serial console output may contain enrollment material; do not share this file"
        )
        # 0o600: console tails can hold enrollment material; match the run dir's privacy.
        fd = os.open(
            self.work / "worker-evidence.json", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600
        )
        with os.fdopen(fd, "w") as file:
            json.dump(evidence, file, indent=2)

    def boot_fleet(self):
        """Create the run's Nebius worker group and access key; return the hosts' fleet (R6).

        The access key expires at the run's wall-clock deadline, so it dies even without
        teardown. The service-account key is read into memory and travels only in the run's
        SecureString.
        """
        # A kept stack (suite --keep) outlives the run window for operator reruns, so its key
        # gets the kept lifetime; teardown still deletes it and verifies it gone.
        lifetime = getattr(self, "kept_key_lifetime_s", None) or max(
            60, self.deadline - time.monotonic()
        )
        expires_at = datetime.now(UTC) + timedelta(seconds=lifetime)

        def save(state):
            self.nebius_state_path.write_text(json.dumps(state))

        return staging_nebius.boot_fleet(
            staging_nebius.nebius_cli,
            inputs=self.inputs,
            outputs=self.outputs,
            expires_at=expires_at,
            service_account=NEBIUS_SERVICE_ACCOUNT.read_text(),
            save_state=save,
        )

    def teardown_nebius(self, result):
        """Delete what the run left on Nebius and add the proof to the teardown result."""
        state = {}
        if self.nebius_state_path.exists():
            state = json.loads(self.nebius_state_path.read_text())
        cleanup = staging_nebius.cleanup_run(
            staging_nebius.nebius_cli,
            nebius=self.inputs["nebius"],
            run_id=self.run_id,
            state=state,
        )
        result["listings"].update(cleanup["listings"])
        result["errors"].extend(cleanup["errors"])

    def ami(self):
        """Bake the exact pinned worker binary and Docker recipe on the build host."""
        builder = self.outputs["builder_instance_id"]
        bucket = self.outputs["artifact_bucket"]
        registry = self.outputs["fixture_repository"].split("/", 1)[0]
        self.aws(
            "s3", "cp", "--only-show-errors", str(self.binary), f"s3://{bucket}/bootstrap/sema-app"
        )
        self.wait_online(builder)
        env = {
            "AGENT_SOURCE": "/tmp/sema-w0-build",
            "AGENT_SHA256": self.inputs["agent_sha256"],
            "ECR_REGISTRY": registry,
        }
        command = "\n".join(
            [
                "set -eu",
                "umask 077",
                shlex.join(
                    [
                        "aws",
                        "s3",
                        "cp",
                        "--only-show-errors",
                        f"s3://{bucket}/bootstrap/sema-app",
                        env["AGENT_SOURCE"],
                    ]
                ),
                *(f"export {k}={shlex.quote(v)}" for k, v in env.items()),
                (ROOT / "infra/worker-ami/provision.sh").read_text(),
            ]
        )
        self.ssm(builder, command, timeout=1200)
        tags = [
            {"Key": "semaphore:run", "Value": self.run_id},
            {"Key": "semaphore:environment", "Value": "staging"},
        ]
        specification = json.dumps(
            [{"ResourceType": kind, "Tags": tags} for kind in ("image", "snapshot")]
        )
        image = json.loads(
            self.aws(
                "ec2",
                "create-image",
                "--instance-id",
                builder,
                "--name",
                f"{self.run_id}-worker",
                "--tag-specifications",
                specification,
            )
        )["ImageId"]
        self.outputs["worker_ami"] = image
        self.aws("ec2", "wait", "image-available", "--image-ids", image, timeout=1200)
        self.aws("ec2", "terminate-instances", "--instance-ids", builder)
        self.aws("ec2", "wait", "instance-terminated", "--instance-ids", builder)
        return f"prepared worker AMI {image} built and builder terminated"

    def operator(self, *args):
        """Run one scoped operator command on the API host."""
        script = (ROOT / "infra/staging/operator.sh").read_text()
        command = shlex.join(
            [
                "systemd-run",
                "--pipe",
                "--wait",
                "--collect",
                "--quiet",
                "--property=EnvironmentFile=/run/semaphore-service/service.env",
                "/bin/sh",
                "-c",
                script,
                "operator",
                *args,
            ]
        )
        return decode_packed(
            self.ssm(self.outputs["services"]["api"]["instance_id"], packed_command(command))
        )

    def relay_status(self, session):
        """Read the closed relay receipt without exporting its control token."""
        if not re.fullmatch(r"[a-f0-9]{32}", session):
            raise ValueError("invalid WebRTC session identity")
        origin = self.outputs["relay_settings"]["control_url"]
        command = shlex.join(
            [
                "systemd-run",
                "--pipe",
                "--wait",
                "--collect",
                "--quiet",
                "--property=EnvironmentFile=/run/semaphore-turn/service.env",
                "/bin/sh",
                "-c",
                'printf "Authorization: Bearer %s\\n" "$SEMA_TURN_CONTROL_TOKEN" | '
                'curl -fsS --max-time 15 -H @- "$1"',
                "relay-status",
                f"{origin}/v1/relays/{session}",
            ]
        )
        return json.loads(self.ssm(self.outputs["turn_instance_id"], command))

    def sign_in_and_create_org(self):
        """Use hosted OIDC for the disposable organization."""
        query = urlencode(
            {
                "code_challenge": secrets.token_urlsafe(32),
                "code_challenge_method": "S256",
                "redirect_uri": "http://127.0.0.1:49152/callback",
                "state": secrets.token_urlsafe(32),
            }
        )
        try:
            response = self.process(
                "curl",
                "--silent",
                "--show-error",
                "--max-time",
                "15",
                "--output",
                "/dev/null",
                "--write-out",
                "%{exitcode}\n%{http_code}\n%{redirect_url}",
                f"{self.origin}/v1/auth/cli/login?{query}",
                timeout=20,
                check=False,
            )
        except (RuntimeError, subprocess.TimeoutExpired) as error:
            raise RuntimeError(
                "public CLI sign-in endpoint unreachable from the launcher"
            ) from error
        exit_code, _, remainder = response.partition("\n")
        status, _, redirect = remainder.partition("\n")
        target = urlsplit(redirect.strip())
        transport_failure = {
            "5": "proxy DNS resolution failed",
            "6": "staging hostname DNS resolution failed",
            "7": "TCP connection failed",
            "28": "connection or response timed out",
            "35": "TLS handshake failed",
            "60": "TLS certificate verification failed",
        }.get(exit_code)
        (self.work / "auth-preflight.json").write_text(
            json.dumps(
                {
                    "http_status": status,
                    "redirect_host": target.hostname,
                    "curl_exit_code": exit_code,
                    "transport_failure": transport_failure,
                }
            )
        )
        if exit_code != "0":
            raise RuntimeError(
                f"public CLI sign-in endpoint unreachable from the launcher "
                f"(curl {exit_code}: {transport_failure or 'request failed'})"
            )
        if status != "302" or target.scheme != "https" or not target.hostname:
            raise RuntimeError(
                f"public CLI sign-in did not return an HTTPS redirect (HTTP {status})"
            )
        print(
            "W0 sign-in ready. Complete Auth0 sign-in in the browser on this Mac.",
            file=sys.stderr,
            flush=True,
        )
        self.sign_in(self.origin)
        org = self.api("org", "create", "--name", self.run_id)
        self.organization = org["id"]
        return "signed into the staged API and created the isolated test organization"

    def preflight_images(self):
        """Exercise remote fixture specs and image import before any infrastructure is created."""
        for kind, fixture in self.plan["fixtures"].items():
            if fixture.get("remote_image"):
                self.client("validate", "--spec", str(self.artifacts / fixture["spec"]))
                self.publish(fixture, f"preflight-{kind}")
        return "remote fixture specs and registry image proofs verified by the frozen CLI"

    def publish(self, fixture, tag, *, proof_directory=None):
        """Push the pinned fixture archive and collect image proof."""
        proof_path = (proof_directory or self.work) / f"{tag}-proof.json"
        if fixture.get("remote_image"):
            image = fixture["remote_image"]
            if image in self.remote_image_proofs:
                return self.remote_image_proofs[image]
            published = json.loads(
                self.client(
                    "image",
                    "publish",
                    "--image",
                    fixture["remote_image"],
                    "--proof-out",
                    str(proof_path),
                )
            )
            self.remote_image_proofs[image] = (proof_path, published["image"])
            return self.remote_image_proofs[image]
        repository = self.outputs["fixture_repository"]
        hostname = repository.split("/", 1)[0]
        password = self.process("aws", "--region", self.region, "ecr", "get-login-password")
        self.process(
            "docker", "login", "-u", "AWS", "--password-stdin", hostname, stdin=password.encode()
        )
        archive = self.artifacts / fixture["image_archive"]
        result = self.process("docker", "image", "load", "--input", str(archive))
        loaded = re.findall(r"^Loaded image: (.+)$", result, re.M)
        if loaded != [fixture["local_image"]]:
            raise ValueError("fixture archive must load exactly its frozen image tag")
        target = f"{repository}:{tag}"
        self.process("docker", "image", "tag", loaded[0], target)
        published = json.loads(
            self.client("image", "publish", "--tag", target, "--proof-out", str(proof_path))
        )
        return proof_path, published["image"]

    def worker_instance(self, allocation):
        """Resolve the allocation to its unique running instance.

        A fleet names each placement's cluster "<run>-<placement>" (aws-cpu, ...), so the
        cluster is matched as this run or one of its placements, never an exact run id alone
        (M0 run s5-20261214-0317-8d36: worker-kill found nothing).
        """
        found = json.loads(
            self.aws(
                "ec2",
                "describe-instances",
                "--filters",
                f"Name=tag:semaphore:allocation,Values={allocation}",
                "Name=instance-state-name,Values=running",
            )
        )["Reservations"]
        instances = [
            node["InstanceId"]
            for reservation in found
            for node in reservation["Instances"]
            if worker_cluster_of_run(node, self.run_id)
        ]
        if len(instances) > 1:
            raise RuntimeError("more than one instance owns the fixture allocation")
        return instances[0] if instances else ""

    def inspect_worker(self, allocation, instance):
        """Confirm the listed worker by direct instance ID before enrollment."""
        reservations = json.loads(
            self.aws("ec2", "describe-instances", "--instance-ids", instance)
        )["Reservations"]
        if (
            len(reservations) != 1
            or reservations[0]["OwnerId"] != self.inputs["account_id"]
            or len(reservations[0]["Instances"]) != 1
        ):
            raise ValueError("direct EC2 inspection did not confirm the worker account")
        worker = reservations[0]["Instances"][0]
        tags = {tag["Key"]: tag["Value"] for tag in worker.get("Tags", [])}
        if (
            worker["InstanceId"] != instance
            or worker["State"]["Name"] != "running"
            or tags.get("semaphore:allocation") != allocation
            or tags.get("semaphore:cluster") != self.run_id
        ):
            raise ValueError("direct EC2 inspection did not confirm the listed worker")
        return {
            "allocation_id": allocation,
            "instance_id": instance,
            "running_inspected_at": datetime.now(UTC).isoformat(),
        }

    def run_fixture(self, transport):
        """Deploy and observe one fixture session, including recycle."""
        fixture = self.plan["fixtures"][transport]
        tag = f"w0-{transport}"
        proof, image = self.publish(fixture, tag)
        spec = json.loads((self.artifacts / fixture["spec"]).read_text())
        spec["image"] = image
        app = spec["name"]
        spec_path = self.work / f"{tag}-spec.json"
        spec_path.write_text(json.dumps(spec))
        org = self.organization
        uploaded = json.loads(
            self.client(
                "artifact",
                "upload",
                "--org",
                org,
                "--spec",
                str(spec_path),
                "--source",
                str(self.artifacts / fixture["artifact_source"]),
            )
        )
        deployment = self.api(
            "app",
            "deploy",
            "--org",
            org,
            "--spec",
            str(spec_path),
            "--image-proof",
            str(proof),
            "--artifact",
            uploaded["artifact_id"],
        )
        revision = deployment["active_revision_id"]
        self.operator("prepare", org, app, revision)
        allocation, machine = "", None
        while True:
            self.check_clock()
            status = self.api("app", "status", "--org", org, "--name", app)
            runtime = status["runtime"]
            if runtime["recent_failures"]:
                raise RuntimeError(f"{transport} worker reported a failure")
            ids = [
                row["allocation_id"]
                for row in runtime["allocations"] or []
                if row["revision_id"] == revision and row["phase"] == "running"
            ]
            if len(ids) > 1:
                raise RuntimeError(f"{transport} exceeded its one-worker envelope")
            if ids and machine is None and (instance := self.worker_instance(ids[0])):
                allocation = ids[0]
                machine = self.inspect_worker(allocation, instance)
                (self.work / f"{tag}-machine.json").write_text(json.dumps(machine, indent=2))
                # The worker enrolls itself with its instance identity (ADR-091).
            if machine is not None and status["available_slots"] == 1:
                break
            time.sleep(self.poll_s)
        generation = next(
            item["generation"]
            for item in runtime["replicas"]
            if item["allocation_id"] == allocation and item["available_slots"] == 1
        )
        mint = self.api(
            "org-key",
            "create",
            "--org",
            org,
            "--app",
            app,
            "--name",
            tag,
            "--scopes",
            "sessions:mint",
        )["token"]
        read = self.api(
            "org-key",
            "create",
            "--org",
            org,
            "--app",
            app,
            "--name",
            f"{tag}-usage",
            "--scopes",
            "usage:read",
        )["token"]
        workload = json.loads((self.artifacts / fixture["workload"]).read_text())
        workload.update(
            {
                "app": app,
                "org": org,
                "transport": transport,
                "gateway_url": self.origin
                if transport == "webrtc"
                else f"wss://{self.origin.removeprefix('https://')}/v1/apps/{app}/sessions",
            }
        )
        workload_file, report = (
            self.work / f"{tag}-{name}.json" for name in ("workload", "report")
        )
        workload_file.write_text(json.dumps(workload))
        args = ["load", "--workload", str(workload_file), "--out", str(report), "--settle", "45s"]
        if transport == "webrtc":
            args += ["--browser", self.inputs["browser_executable"]]
        self.client(*args, env={"SEMA_API_KEY": read, "SEMA_LOAD_SESSION_KEY": mint})
        observed = json.loads(report.read_text())
        attempt = observed["sessions"][0]
        if attempt["outcome"] != "ok":
            raise RuntimeError(f"{transport} session failed; see its client report")
        if workload["probe"].get("echo_timing") and (
            attempt.get("timing", {}).get("matched_echo_ms") is None
        ):
            raise RuntimeError("WebSocket fixture did not return the exact tagged echo")
        while True:
            self.check_clock()
            worker = json.loads(self.operator("status", allocation))["data"]
            if any(
                item["generation"] > generation
                and item["state"] == "ready"
                and item["gateway_path_healthy"]
                and item["held"] == 0
                for item in worker["replicas"]
            ):
                break
            time.sleep(self.poll_s)
        (self.work / f"{tag}-worker.json").write_text(json.dumps(worker, indent=2))
        if transport == "webrtc":
            relay = self.relay_status(observed["sessions"][0]["session_id"])
            (self.work / f"{tag}-relay.json").write_text(
                json.dumps(
                    {
                        field: relay[field]
                        for field in ("closed", "peer_bytes_in", "peer_bytes_out")
                    },
                    indent=2,
                )
            )
            if not relay["closed"] or min(relay["peer_bytes_in"], relay["peer_bytes_out"]) <= 0:
                raise RuntimeError("WebRTC relay did not confirm bidirectional media and closure")
        self.workers.append(worker)
        self.reports[transport] = observed
        # Preserve the recycle snapshot, then settle this allocation before the
        # next fixture or the evidence join. Never keep both workers warm.
        print(f"W0 releasing {transport} worker", file=sys.stderr, flush=True)
        self.api("app", "suspend", "--org", org, "--name", app)
        self.aws("ec2", "wait", "instance-terminated", "--instance-ids", instance)
        machine["terminated_confirmed_at"] = datetime.now(UTC).isoformat()
        (self.work / f"{tag}-machine.json").write_text(json.dumps(machine, indent=2))
        while True:
            self.check_clock()
            terminal = json.loads(self.operator("status", allocation))["data"]
            if terminal["allocation_state"] in ("terminated", "absent"):
                break
            time.sleep(self.poll_s)
        self.terminal_workers[allocation] = terminal
        (self.work / f"{tag}-terminal.json").write_text(json.dumps(terminal, indent=2))
        return f"{transport} session settled and worker recycled"

    def evidence(self):
        """Join the two client reports and the scoped usage export."""
        now = datetime.now(UTC)
        usage = self.api(
            "app",
            "usage",
            "--org",
            self.organization,
            "--from",
            cli_utc(self.start),
            "--to",
            cli_utc(now),
        )
        (self.work / "usage.json").write_text(json.dumps(usage, indent=2))
        joined = join_w0_observations(
            self.reports,
            usage,
            self.workers,
            organization=self.organization,
            run_hourly_cost_micros=self.inputs["worker_hourly_cost_micros"],
            terminal_workers=self.terminal_workers,
        )
        (self.work / "evidence.json").write_text(json.dumps(joined, indent=2))
        observations = [
            {
                "session_id": row["session_id"],
                "organization": self.organization,
                "app": row["app"],
                "revision_id": row["revision_id"],
                "measurement": {
                    "schema_version": 1,
                    "transport": row["transport"],
                    "workload_sha256": row["workload_sha256"],
                    "first_useful_ms": row["first_useful_ms"],
                    "max_receive_gap_ms": row["max_receive_gap_ms"],
                    **row.get("client_timing", {}),
                },
            }
            for row in joined["sessions"]
        ]
        stored = json.loads(self.operator("observe", json.dumps({"sessions": observations})))
        if not stored["ok"] or stored["data"]["observations"] != len(observations):
            raise RuntimeError("operator did not confirm all W0 session timing observations")
        (self.work / "session-timing-receipt.json").write_text(json.dumps(stored, indent=2))
        return "exact session, usage, worker, phase cost and tenant timing joins recorded"

    def teardown(self):
        """Remove owned AWS resources and verify cleanup."""
        if not self.apply_started:
            return {"verified_empty": True, "errors": [], "listings": {}}
        # Terminate out-of-Terraform workers and check cluster-tagged children.
        parameters = [f"/semaphore/{self.run_id}/{name}" for name in PARAMETERS]
        errors = []
        # The plan-23 load client is its own Terraform root inside this VPC: remove it first,
        # or its security group blocks the staging destroy.
        import bench_client

        errors.extend(bench_client.down(self.work))
        try:
            self.aws("ssm", "delete-parameters", "--names", *parameters)
        except Exception:
            errors.append("staging runtime parameter delete failed")
        result = super().teardown()
        result["errors"].extend(errors)
        try:
            filters = json.dumps(
                [{"Key": "Path", "Option": "Recursive", "Values": [f"/semaphore/{self.run_id}"]}]
            )
            matches = json.loads(
                self.aws("ssm", "describe-parameters", "--parameter-filters", filters)
            )
            result["listings"]["parameters"] = [item["Name"] for item in matches["Parameters"]]
            result["listings"]["terraform_state"] = self.tf("state", "list").splitlines()
            snapshots = json.loads(
                self.aws(
                    "ec2",
                    "describe-snapshots",
                    "--owner-ids",
                    "self",
                    "--filters",
                    f"Name=tag:semaphore:run,Values={self.run_id}",
                )
            )
            result["listings"]["snapshots"] = [
                item["SnapshotId"] for item in snapshots["Snapshots"]
            ]
            if result["listings"]["tagged"]:
                self.verify_tagged_ec2(result["listings"])
                self.verify_tagged_backups(result["listings"])
                result["pending_key_deletions"] = self.verify_pending_key_deletions(
                    result["listings"]
                )
        except Exception:
            result["errors"].append("staging parameter or Terraform state verification failed")
        if self.inputs.get("nebius"):
            # After the AWS side is gone, so no controller can start another Nebius VM.
            self.teardown_nebius(result)
        result["verified_empty"] = not result["errors"] and not any(result["listings"].values())
        # Scheduled keys still exist until AWS deletes them. Preserve that distinction
        # without reporting a confirmed pending deletion as an active cleanup leak.
        result["verified_cleanup"] = result["verified_empty"]
        result["verified_empty"] = result["verified_empty"] and not result.get(
            "pending_key_deletions"
        )
        return result

    def verify_pending_key_deletions(self, listings):
        """Classify scheduled keys only from owning-service state, retaining the receipt."""
        pending, remaining = [], []
        for entry in listings["tagged"]:
            arn = entry["ResourceARN"]
            if ":kms:" in arn and ":key/" in arn:
                metadata = json.loads(self.aws("kms", "describe-key", "--key-id", arn))[
                    "KeyMetadata"
                ]
                if metadata.get("KeyState") == "PendingDeletion" and metadata.get("DeletionDate"):
                    pending.append(
                        {
                            "arn": arn,
                            "state": metadata["KeyState"],
                            "deletion_date": metadata["DeletionDate"],
                        }
                    )
                    continue
            remaining.append(entry)
        listings["tagged"] = remaining
        return pending

    def verify_tagged_backups(self, listings):
        """Discard snapshot index records only after checking their owning APIs."""
        remaining = []
        for entry in listings["tagged"]:
            arn = entry["ResourceARN"]
            if ":ec2:" in arn and ":snapshot/" in arn:
                snapshot = arn.split(":snapshot/", 1)[1]
                if snapshot not in listings["snapshots"]:
                    continue
            prefix = f":snapshot:rds:{self.run_id}-db-"
            if ":rds:" in arn and prefix in arn:
                if self.automated_snapshot_gone(arn.split(":snapshot:", 1)[1]):
                    continue
            remaining.append(entry)
        listings["tagged"] = remaining

    def automated_snapshot_gone(self, snapshot):
        """Wait, bounded, for RDS to remove the deleted database's automatic snapshot.

        RDS deletes it asynchronously minutes after the instance; a single early check reported
        clean runs as leaks (2026-11-21). Still present after the wait means it is reported.
        """
        for check in range(SNAPSHOT_CHECKS):
            try:
                result = json.loads(
                    self.aws(
                        "rds",
                        "describe-db-snapshots",
                        "--db-snapshot-identifier",
                        snapshot,
                        "--snapshot-type",
                        "automated",
                    )
                )
            except RuntimeError as error:
                if "DBSnapshotNotFound" not in str(error):
                    raise
                return True
            if not result["DBSnapshots"]:
                return True
            if check + 1 < SNAPSHOT_CHECKS:
                time.sleep(self.snapshot_poll_s)
        return False

    def verify_tagged_ec2(self, listings):
        """Confirm stale tagging-index entries against the owning EC2 APIs."""
        tag = f"Name=tag:semaphore:run,Values={self.run_id}"
        queries = {
            "instance": ("describe-instances", "Reservations", "--filters"),
            "volume": ("describe-volumes", "Volumes", "--filters"),
            "security-group-rule": (
                "describe-security-group-rules",
                "SecurityGroupRules",
                "--filters",
            ),
            "vpc-endpoint": ("describe-vpc-endpoints", "VpcEndpoints", "--filters"),
            "subnet": ("describe-subnets", "Subnets", "--filters"),
            "natgateway": ("describe-nat-gateways", "NatGateways", "--filter"),
        }
        entries = listings["tagged"]
        observed = {
            entry["ResourceARN"].split(":", 5)[-1].split("/", 1)[0]
            for entry in entries
            if entry["ResourceARN"].startswith("arn:aws:ec2:")
        }
        for kind in sorted(observed & queries.keys()):
            action, key, flag = queries[kind]
            filters = [tag]
            if kind == "instance":
                filters.append(
                    "Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down"
                )
            items = json.loads(self.aws("ec2", action, flag, *filters))[key]
            if kind in ("natgateway", "vpc-endpoint"):
                items = [item for item in items if item["State"].lower() != "deleted"]
            listings[f"live_{kind}"] = items
            if not items:
                prefix = f"arn:aws:ec2:{self.inputs['region']}:{self.inputs['account_id']}:{kind}/"
                entries = [
                    entry for entry in entries if not entry["ResourceARN"].startswith(prefix)
                ]
        listings["tagged"] = entries

    def execute(self):
        """Preserve the first failing step and always attempt teardown."""
        self.start = datetime.now(UTC)
        failure = ""
        try:
            for name, step in (
                ("infrastructure", self.infrastructure),
                ("worker_ami", self.ami),
                ("role_startup", self.boot),
                ("organization", self.sign_in_and_create_org),
                ("websocket", lambda: self.run_fixture("websocket")),
                ("webrtc", lambda: self.run_fixture("webrtc")),
                ("evidence", self.evidence),
            ):
                print(f"W0 starting {name.replace('_', ' ')}", file=sys.stderr, flush=True)
                self.stage(name, step)
        except (Exception, KeyboardInterrupt) as error:
            failure = f"{name}: {type(error).__name__}: {str(error)[-400:]}"
            print(f"W0 stopped during {name.replace('_', ' ')}", file=sys.stderr, flush=True)
        finally:
            print("W0 cleaning up AWS resources", file=sys.stderr, flush=True)
            try:
                with shielded_from_interrupts():
                    teardown = self.teardown()
            finally:
                if self.docker.is_dir():
                    shutil.rmtree(self.docker)
        return {
            "plan_sha256": plan_digest(self.plan),
            "run_id": self.inputs["run_id"],
            "configuration": {
                **self.inputs["capacity"],
                "region": self.inputs["region"],
                "applied_standard_vcpu_quota": self.inputs["applied_standard_vcpu_quota"],
                "worker_hourly_cost_micros": self.inputs["worker_hourly_cost_micros"],
                "worker_ami": getattr(self, "outputs", {}).get("worker_ami"),
                **{
                    key: self.inputs["terraform"][key]
                    for key in (
                        "availability_zones",
                        "relay_ami",
                        "postgres_instance_class",
                        "postgres_version",
                    )
                },
            },
            "started_at": self.start.isoformat(),
            "status": "fail"
            if failure or not teardown.get("verified_cleanup", teardown["verified_empty"])
            else "pass",
            "failure": failure,
            "stages": self.stages,
            "teardown": teardown,
        }


def main():
    """Validate the packet offline by default. Apply only on an authorized run."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--artifacts", type=Path, required=True)
    parser.add_argument("--work", type=Path)
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--owner")
    args = parser.parse_args()
    plan = json.loads(args.plan.read_text())
    assets = args.artifacts.resolve()
    validate(plan, assets)
    if not args.run:
        print(json.dumps({"valid": True, "plan_sha256": plan_digest(plan)}))
        return
    if not args.owner or not args.work or not temporary_aws_session():
        parser.error(
            "live W0 requires the active writer, a new report directory and temporary AWS access"
        )
    registered = json.loads(
        subprocess.check_output(
            [sys.executable, str(ROOT / "tools/agent_harness.py"), "status"], cwd=ROOT
        )
    )
    if registered["owner"] != args.owner or blocking_resources(registered):
        parser.error("the workspace writer must own W0 and have no unresolved jobs")
    cloud = Shell()
    caller = json.loads(cloud.run(["aws", "sts", "get-caller-identity", "--output", "json"]))
    if caller["Account"] != plan["inputs"]["account_id"]:
        parser.error("temporary AWS access points to the wrong account")
    if not sys.stdin.isatty():
        parser.error("use a local terminal for masked Auth0 input and browser sign-in")
    # From the Keychain via the environment when set (read once and removed, so no child process
    # inherits it); otherwise the masked prompt.
    oidc = os.environ.pop("SEMA_AUTH0_CLIENT_SECRET", "") or getpass.getpass(
        "Auth0 client secret: "
    )
    if not oidc:
        parser.error("the Auth0 client secret is required")
    work = args.work.resolve()
    work.mkdir(mode=0o700)
    registry = ROOT / "docs/context/CONTINUATION_STATE.json"

    def sign_in(origin):
        subprocess.run(
            [str(assets / plan["files"]["cli"]), "auth", "login", "--origin", origin],
            check=True,
            timeout=320,
        )

    register(registry, plan, args.owner)
    runner = StagingRun(plan, assets, work, cloud, oidc_secret=oidc, sign_in=sign_in)

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("W0 process interrupted")

    signal.signal(signal.SIGTERM, interrupt)
    # Closing the terminal must still tear down, not kill the runner outright.
    signal.signal(signal.SIGHUP, interrupt)
    report = runner.execute()
    (work / "result.json").write_text(json.dumps(report, indent=2))
    if report["teardown"].get("verified_cleanup", report["teardown"]["verified_empty"]):
        register(registry, plan, args.owner, resolved=True)
    print(f"W0 {report['status']}. Evidence: {work}")
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
