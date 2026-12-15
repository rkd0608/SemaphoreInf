"""Hosted CPU dedicated-worker run on EC2: one frozen plan, one attempt, verified teardown.

Offline validation by default. `--dry-run` drives every stage against a simulated cloud and
never contacts AWS. `--run` additionally requires a fresh, plan-pinned, single-use ledger
authorization, process-only AWS credentials, and the operator's interactive OIDC sign-in.
Teardown by run tag always runs, and the active-resource registration clears only after the
tag listings are verified empty.
"""

from __future__ import annotations

import argparse
import fcntl
import hashlib
import json
import math
import os
import re
import subprocess
import sys
import time
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Protocol
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
TERRAFORM = ROOT / "infra/terraform/hosted-cpu-run"
CONTROL_SCRIPTS = ("infra/hosted-run/control-boot.sh", "infra/hosted-run/control-admin.sh")
WORKER_AMI_SCRIPT = "infra/worker-ami/provision.sh"
SAFE = re.compile(r"^[A-Za-z0-9._:/@=+,-]{1,200}$")
PINNED = re.compile(r"^[a-z0-9./-]+@sha256:[a-f0-9]{64}$")
SECRET_MARKERS = ("aw_", "ae_", "sk_", "sg_", "BEGIN ", "SECRET", "PASSWORD")
EGRESS_PROBE = (
    "app=$(docker ps -q --filter label=semaphore.replica | head -n1); "
    'docker exec "$app" python -I -c "import socket,json;r=[]\n'
    "for h,p in (('169.254.169.254',80),('1.1.1.1',443)):\n"
    " try: socket.create_connection((h,p),3).close(); r.append(h)\n"
    " except OSError: pass\n"
    'print(json.dumps(r))"'
)


def plan_digest(plan: dict) -> str:
    """Bind the complete plan, excluding its transport-only digest field."""
    content = {key: value for key, value in plan.items() if key != "plan_sha256"}
    return hashlib.sha256(
        json.dumps(content, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()


def file_sha256(path: Path) -> str:
    """Hex SHA-256 of one file."""
    return hashlib.sha256(path.read_bytes()).hexdigest()


def validate(plan: dict, binary: Path) -> None:
    """Refuse any drift from the frozen plan before anything can be created."""
    if plan.get("kind") != "ec2-cpu-prepared-worker" or plan.get("no_retries") is not True:
        raise ValueError("ec2_cpu_worker_plan_required")
    if plan.get("plan_sha256") != plan_digest(plan):
        raise ValueError("plan_digest_mismatch")
    if file_sha256(binary) != plan["agent_sha256"]:
        raise ValueError("agent_binary_digest_mismatch")
    for name, digest in plan["sources"].items():
        if file_sha256(ROOT / name) != digest:
            raise ValueError(f"source_digest_mismatch:{name}")
    for name in (*CONTROL_SCRIPTS, WORKER_AMI_SCRIPT):
        if name not in plan["sources"]:
            raise ValueError(f"unpinned_script:{name}")
    inputs = plan["inputs"]
    for key in (
        "region",
        "run_id",
        "api_domain",
        "public_zone_id",
        "operator_cidr",
        "oidc_issuer",
        "oidc_client_id",
    ):
        if not SAFE.match(str(inputs.get(key, ""))):
            raise ValueError(f"invalid_input:{key}")
    if not re.fullmatch(r"[a-z0-9-]{3,32}", inputs["run_id"]):
        raise ValueError("invalid_run_id")
    for key in ("postgres_image", "proxy_image"):
        if not PINNED.match(plan["images"].get(key, "")):
            raise ValueError(f"unpinned_image:{key}")
    for argv in plan["release_commands"] + plan["session_commands"]:
        if not argv or argv[0] != "sema-app" or not all(SAFE.match(a) for a in argv):
            raise ValueError("release_commands_must_be_safe_sema_app_argv")
        if any(marker in a for a in argv for marker in SECRET_MARKERS):
            raise ValueError("release_commands_must_not_carry_secrets")
    budget = plan["budget"]
    if not (math.isfinite(budget["envelope_usd"]) and 0 < budget["envelope_usd"] <= 20):
        raise ValueError("bounded_envelope_required")
    if not 600 <= plan["max_wall_clock_s"] <= 4 * 3600:
        raise ValueError("bounded_wall_clock_required")


def claim(ledger: Path, key: str, plan: dict, ceiling: float) -> str:
    """Atomically claim one explicit plan-pinned approval; never raise the allowance."""
    with ledger.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        record = state.get(key)
        prior = round(sum(entry["reserved_usd"] for entry in state["entries"]), 6)
        cost = plan["budget"]["envelope_usd"]
        if (
            not isinstance(record, dict)
            or not key.startswith("campaign_ec2_")
            or not key.endswith("_authorization")
            or record.get("plan_sha256") != plan_digest(plan)
            or record.get("maximum_attempts") != 1
            or record.get("no_retries") is not True
            or record.get("claimed_by")
            or not record.get("user_instruction")
            or record.get("additional_reserved_compute_cap_usd", 0) < cost
            or prior != plan["budget"]["prior_reserved_usd"]
            or ceiling > state["approved_compute_allowance_usd"]
            or round(prior + cost, 6) > ceiling
        ):
            raise ValueError("fresh_unclaimed_matching_ec2_authorization_and_allowance_required")
        identity = uuid4().hex
        record["claimed_by"] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": cost,
                "gpu": False,
                "authorization_key": key,
                "purpose": "one hosted CPU dedicated-worker run on EC2",
                "plan_sha256": plan_digest(plan),
                "no_retries": True,
            }
        )
        _rewrite(file, state)
    return identity


def _rewrite(file, state: dict) -> None:
    file.seek(0)
    file.truncate()
    json.dump(state, file, indent=2, ensure_ascii=False)
    file.write("\n")
    file.flush()
    os.fsync(file.fileno())


PASSIVE_WATCHER_KIND = "local-background-watcher"


def blocking_resources(state: dict) -> list:
    """Active resources a paid workflow must treat as unresolved.

    Passive session-owned watchers (kind local-background-watcher) observe the run and own
    no resources; they stay registered for the harness while a workflow launches. Every
    "resolve active jobs first" guard must filter through this so a watcher never blocks
    the run it watches.
    """
    return [
        row
        for row in state.get("active_resources", [])
        if row.get("kind") != PASSIVE_WATCHER_KIND
    ]


def register(
    registry: Path, plan: dict, owner: str, *, ids: list[str] | None = None, resolved: bool = False
) -> None:
    """Record the run before the first create; clear it only after verified teardown."""
    run_id = plan["inputs"]["run_id"]
    identity = f"ec2-run-{run_id}"
    with registry.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        previous = next((r for r in state["active_resources"] if r["id"] == identity), None)
        rows = [r for r in state["active_resources"] if r["id"] != identity]
        if not resolved:
            rows.append(
                {
                    "id": identity,
                    "kind": "aws",
                    "owner": owner,
                    "run_id": run_id,
                    "provider_ids": ids or [],
                    "deadline": previous["deadline"]
                    if previous
                    else (
                        datetime.now(UTC) + timedelta(seconds=plan["max_wall_clock_s"])
                    ).isoformat(),
                    "cleanup": "terraform destroy; terminate instances and remove images, "
                    f"snapshots and "
                    f"parameters tagged semaphore:run={run_id} or semaphore:cluster={run_id}; "
                    f"verify tag listings are empty.",
                }
            )
        state["active_resources"] = rows
        state["safe_to_handoff"] = not rows
        _rewrite(file, state)


class Cloud(Protocol):
    """The only boundary that reaches AWS, Terraform or the hosted API."""

    def run(self, argv: list[str], *, stdin: bytes | None = None, timeout: int = 600) -> str:
        """Run one command and return its standard output, or raise."""
        ...


class Shell:
    """Real commands. Credentials stay in this process's environment and are never in argv."""

    def run(self, argv: list[str], *, stdin: bytes | None = None, timeout: int = 600) -> str:
        """Run one real command; a nonzero exit raises with a bounded stderr tail."""
        done = subprocess.run(argv, input=stdin, capture_output=True, timeout=timeout, check=False)
        if done.returncode != 0:
            raise RuntimeError(
                f"{argv[0]} {argv[1] if len(argv) > 1 else ''} failed: "
                f"{done.stderr.decode(errors='replace')[-400:]}"
            )
        return done.stdout.decode()


class Run:
    """One hosted run: the stages in order, then teardown and verification."""

    def __init__(  # noqa: D107 - the class docstring covers construction
        self,
        plan: dict,
        binary: Path,
        cloud: Cloud,
        *,
        sign_in: Callable[[str], None],
        poll_s: float = 15,
    ) -> None:
        self.plan, self.binary, self.cloud, self.sign_in, self.poll_s = (
            plan,
            binary,
            cloud,
            sign_in,
            poll_s,
        )
        self.inputs = plan["inputs"]
        self.run_id, self.region = self.inputs["run_id"], self.inputs["region"]
        self.stages: list[dict] = []
        self.outputs: dict = {}
        self.ids: list[str] = []
        self.deadline = time.monotonic() + plan["max_wall_clock_s"]

    # -- helpers -----------------------------------------------------------------------------
    def aws(self, *args: str, stdin: bytes | None = None, timeout: int = 600) -> str:
        """Run one AWS CLI call in the run region with JSON output."""
        return self.cloud.run(
            ["aws", "--region", self.region, "--output", "json", *args],
            stdin=stdin,
            timeout=timeout,
        )

    def tf(self, *args: str) -> str:
        """Run Terraform in the run module; apply and destroy get the run variables."""
        variables = [
            f"-var=region={self.region}",
            f"-var=run_id={self.run_id}",
            f"-var=api_domain={self.inputs['api_domain']}",
            f"-var=public_zone_id={self.inputs['public_zone_id']}",
            f"-var=operator_cidr={self.inputs['operator_cidr']}",
        ]
        command = ["terraform", f"-chdir={TERRAFORM}", *args]
        if args[0] in ("apply", "destroy"):
            command += ["-auto-approve", "-input=false", *variables]
        return self.cloud.run(command, timeout=3600)

    def ssm(
        self, instance: str, command: str, timeout: int = 900, *, wait_timeout: float | None = None
    ) -> str:
        """Run one shell command on one instance over SSM and return its output."""
        deadline = time.monotonic() + wait_timeout if wait_timeout is not None else None

        def call(*args):
            if deadline is None:
                return self.aws(*args)
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("SSM diagnostic wait expired")
            return self.aws(*args, timeout=remaining)

        sent = json.loads(
            call(
                "ssm",
                "send-command",
                "--document-name",
                "AWS-RunShellScript",
                "--instance-ids",
                instance,
                "--parameters",
                # executionTimeout bounds the shell itself (AWS-RunShellScript defaults to
                # 3600 s); --timeout-seconds only bounds delivery. M0's 2 h soak died at 60 min.
                json.dumps({"commands": [command], "executionTimeout": [str(max(timeout, 3600))]}),
                "--timeout-seconds",
                str(timeout),
            )
        )
        command_id = sent["Command"]["CommandId"]
        while True:
            self.check_clock()
            try:
                result = json.loads(
                    call(
                        "ssm",
                        "get-command-invocation",
                        "--command-id",
                        command_id,
                        "--instance-id",
                        instance,
                    )
                )
            except RuntimeError as error:
                if "InvocationDoesNotExist" not in str(error):
                    raise
                result = {"Status": "Pending"}
            if result["Status"] == "Success":
                return result.get("StandardOutputContent", "")
            if result["Status"] not in ("Pending", "InProgress", "Delayed"):
                raise RuntimeError(
                    f"ssm command {result['Status']}: "
                    f"{result.get('StandardErrorContent', '')[-400:]}"
                )
            wait = (
                self.poll_s if deadline is None else min(self.poll_s, deadline - time.monotonic())
            )
            if wait > 0:
                time.sleep(wait)

    def check_clock(self) -> None:
        """Stop the run once the plan's wall clock is spent."""
        if time.monotonic() > self.deadline:
            raise TimeoutError("max_wall_clock_exceeded")

    def stage(self, name: str, step: Callable[[], str | None]) -> None:
        """Run one stage and record its timing and bounded detail."""
        self.check_clock()
        started = datetime.now(UTC).isoformat()
        detail = step() or ""
        self.stages.append(
            {
                "stage": name,
                "started": started,
                "finished": datetime.now(UTC).isoformat(),
                "ok": True,
                "detail": detail[-400:],
            }
        )

    # -- stages ------------------------------------------------------------------------------
    def infrastructure(self) -> str:
        """Apply the run's Terraform and read its outputs."""
        self.tf("init", "-input=false")
        self.tf("apply")
        self.outputs = {k: v["value"] for k, v in json.loads(self.tf("output", "-json")).items()}
        self.ids.append(self.outputs["control_instance_id"])
        return f"control {self.outputs['control_instance_id']}"

    def upload(self) -> str:
        """Upload the agent, scripts and migrations; store the OIDC secret as a SecureString."""
        bucket = self.outputs["artifact_bucket"]
        self.aws(
            "s3", "cp", "--only-show-errors", str(self.binary), f"s3://{bucket}/bootstrap/sema-app"
        )
        for name in (*CONTROL_SCRIPTS, WORKER_AMI_SCRIPT):
            self.aws(
                "s3",
                "cp",
                "--only-show-errors",
                str(ROOT / name),
                f"s3://{bucket}/bootstrap/{Path(name).name}",
            )
        self.aws(
            "s3",
            "cp",
            "--only-show-errors",
            "--recursive",
            str(ROOT / "infra/migrations"),
            f"s3://{bucket}/bootstrap/migrations",
        )
        # The only user secret travels on stdin into a run-scoped SecureString.
        secret = os.environ.get("SEMA_OIDC_CLIENT_SECRET", "")
        payload = json.dumps(
            {
                "Name": f"/semaphore/{self.run_id}/oidc-client-secret",
                "Type": "SecureString",
                "Value": secret,
                "Overwrite": False,
                "Tags": [{"Key": "semaphore:run", "Value": self.run_id}],
            }
        ).encode()
        self.aws("ssm", "put-parameter", "--cli-input-json", "file:///dev/stdin", stdin=payload)
        return "agent, scripts and migrations uploaded; OIDC secret stored as SecureString"

    def ami(self) -> str:
        """Build the worker AMI from the verified agent on a temporary build instance."""
        bucket, sha = self.outputs["artifact_bucket"], self.plan["agent_sha256"]
        # Build on the control instance's subnet and role, from the same verified binary.
        built = json.loads(
            self.aws(
                "ec2",
                "run-instances",
                "--image-id",
                self.plan["images"]["worker_base_ami"],
                "--instance-type",
                "t3.small",
                "--subnet-id",
                self.outputs["control_subnet_id"],
                "--security-group-ids",
                self.outputs["control_security_group_id"],
                "--iam-instance-profile",
                f"Arn={self.outputs['control_instance_profile']}",
                "--metadata-options",
                "HttpTokens=required,HttpPutResponseHopLimit=1,HttpEndpoint=enabled",
                "--tag-specifications",
                f"ResourceType=instance,Tags=[{{Key=semaphore:run,Value={self.run_id}}}]",
                "--client-token",
                f"{self.run_id}-ami-build",
            )
        )
        builder = built["Instances"][0]["InstanceId"]
        self.ids.append(builder)
        self.aws("ec2", "wait", "instance-status-ok", "--instance-ids", builder, timeout=1200)
        self.ssm(
            builder,
            f"cd /tmp && aws s3 cp --only-show-errors "
            f"s3://{bucket}/bootstrap/sema-app ./sema-app && "
            f"aws s3 cp --only-show-errors s3://{bucket}/bootstrap/provision.sh ./provision.sh && "
            f"AGENT_SOURCE=/tmp/sema-app AGENT_SHA256={sha} sh ./provision.sh",
            timeout=1800,
        )
        image = json.loads(
            self.aws(
                "ec2",
                "create-image",
                "--instance-id",
                builder,
                "--name",
                f"semaphore-worker-{self.run_id}",
                "--tag-specifications",
                f"ResourceType=image,Tags=[{{Key=semaphore:run,Value={self.run_id}}}]",
                f"ResourceType=snapshot,Tags=[{{Key=semaphore:run,Value={self.run_id}}}]",
            )
        )["ImageId"]
        self.ids.append(image)
        self.aws("ec2", "wait", "image-available", "--image-ids", image, timeout=3600)
        self.aws("ec2", "terminate-instances", "--instance-ids", builder)
        self.outputs["worker_ami"] = image
        return f"worker AMI {image}"

    def control_plane(self) -> str:
        """Boot the control plane over SSM with non-secret inputs only."""
        p, o, w = self.plan, self.outputs, self.outputs["worker_profile"]
        env = {
            "RUN_ID": self.run_id,
            "REGION": self.region,
            "BUCKET": o["artifact_bucket"],
            "AGENT_SHA256": p["agent_sha256"],
            "API_DOMAIN": self.inputs["api_domain"],
            "OIDC_ISSUER": self.inputs["oidc_issuer"],
            "OIDC_CLIENT_ID": self.inputs["oidc_client_id"],
            "POSTGRES_IMAGE": p["images"]["postgres_image"],
            "PROXY_IMAGE": p["images"]["proxy_image"],
            "WORKER_AMI": o["worker_ami"],
            "WORKER_SUBNET": w["subnet"],
            "WORKER_VPC": w["vpc"],
            "WORKER_PROFILE": w["instance_profile"],
            "WORKER_SG": w["security_group"],
            "ACCOUNT": w["account"],
            "INGRESS_PORT": str(w["ingress_port"]),
            "APP_PORT": str(p["app_port"]),
        }
        if not all(SAFE.match(v) for v in env.values()):
            raise ValueError("unsafe_control_environment")
        exports = " ".join(f"{k}={v}" for k, v in env.items())
        out = self.ssm(
            o["control_instance_id"],
            f"cd /tmp && aws s3 cp --only-show-errors "
            f"s3://{o['artifact_bucket']}/bootstrap/control-boot.sh . && "
            f"aws s3 cp --only-show-errors "
            f"s3://{o['artifact_bucket']}/bootstrap/control-admin.sh /opt/control-admin.sh && "
            f"{exports} sh ./control-boot.sh",
            timeout=1800,
        )
        if "control-plane-started" not in out:
            raise RuntimeError("control plane did not report a start")
        return "control plane started"

    def release(self) -> str:
        """Wait for the operator sign-in, deploy the release and prepare its artifacts."""
        self.sign_in(f"https://{self.inputs['api_domain']}")
        for argv in self.plan["release_commands"]:
            self.cloud.run(argv, timeout=900)
        org, app, revision = (self.plan["release"][k] for k in ("organization", "app", "revision"))
        out = self.ssm(
            self.outputs["control_instance_id"],
            f"sh /opt/control-admin.sh prepare {org} {app} {revision}",
        )
        if "prepared" not in out:
            raise RuntimeError("artifact preparation did not complete")
        return "release deployed and prepared"

    def worker(self) -> str:
        """Wait for exactly one worker launched by the controller for this run."""
        while True:
            self.check_clock()
            listed = json.loads(
                self.aws(
                    "ec2",
                    "describe-instances",
                    "--filters",
                    f"Name=tag:semaphore:cluster,Values={self.run_id}",
                    "Name=instance-state-name,Values=pending,running",
                )
            )
            instances = [i for r in listed["Reservations"] for i in r["Instances"]]
            if len(instances) > 1:
                raise RuntimeError("more than one worker launched")
            if instances and instances[0]["State"]["Name"] == "running":
                instance = instances[0]
                tags = {t["Key"]: t["Value"] for t in instance.get("Tags", [])}
                self.outputs["worker_instance"], self.outputs["allocation"] = (
                    instance["InstanceId"],
                    tags["semaphore:allocation"],
                )
                self.ids.append(instance["InstanceId"])
                return f"worker {instance['InstanceId']} for {tags['semaphore:allocation']}"
            time.sleep(self.poll_s)

    def enroll(self) -> str:
        """Wait for the worker to enroll itself (ADR-091); nothing relays for it."""
        allocation = self.outputs["allocation"]
        while True:
            self.check_clock()
            status = (
                json.loads(
                    self.ssm(
                        self.outputs["control_instance_id"],
                        f"sh /opt/control-admin.sh status {allocation}",
                    )
                    or "{}"
                ).get("data")
                or {}
            )
            if status.get("credential_expires_at"):
                return "worker enrolled itself with its instance identity"
            if status.get("allocation_state") in ("terminated", "absent", "failed"):
                raise RuntimeError(f"worker {allocation} ended before enrolling")
            time.sleep(self.poll_s)

    def session(self) -> str:
        """Run the planned granted session through the public gateway."""
        for argv in self.plan["session_commands"]:
            self.cloud.run(argv, timeout=900)
        return "granted echo session through the public gateway"

    def egress(self) -> str:
        """Require that the app cannot reach metadata or the internet."""
        reached = json.loads(
            self.ssm(self.outputs["worker_instance"], EGRESS_PROBE).strip() or "null"
        )
        if reached != []:
            raise RuntimeError(f"app reached denied paths: {reached}")
        return "metadata and internet unreachable from the app"

    def teardown(self) -> dict:
        """Remove everything tagged with the run, then require empty listings."""
        errors: list[str] = []
        tag = f"Name=tag:semaphore:run,Values={self.run_id}"
        cluster = f"Name=tag:semaphore:cluster,Values={self.run_id},{self.run_id}-*"

        def attempt(name: str, step: Callable[[], object]) -> None:
            try:
                step()
            except Exception as error:
                errors.append(f"{name}: {error}")

        def instances(filter_: str) -> list[str]:
            listed = json.loads(
                self.aws(
                    "ec2",
                    "describe-instances",
                    "--filters",
                    filter_,
                    "Name=instance-state-name,Values=pending,running,stopping,stopped",
                )
            )
            return [i["InstanceId"] for r in listed["Reservations"] for i in r["Instances"]]

        def terminate() -> None:
            ids = sorted(set(instances(tag) + instances(cluster)))
            if ids:
                self.aws("ec2", "terminate-instances", "--instance-ids", *ids)
                self.aws("ec2", "wait", "instance-terminated", "--instance-ids", *ids, timeout=1800)

        def worker_children() -> list[dict[str, str]]:
            # Worker volumes and interfaces carry the cluster tag, not the run tag.
            volumes = json.loads(self.aws("ec2", "describe-volumes", "--filters", cluster))
            interfaces = json.loads(
                self.aws("ec2", "describe-network-interfaces", "--filters", cluster)
            )
            return [
                {"kind": "volume", "id": v["VolumeId"], "state": v["State"]}
                for v in volumes["Volumes"]
                if v["State"] != "deleted"
            ] + [
                {"kind": "network-interface", "id": n["NetworkInterfaceId"], "state": n["Status"]}
                for n in interfaces["NetworkInterfaces"]
            ]

        def children() -> None:
            # After every instance is terminated, delete any detached child that outlived it.
            for child in worker_children():
                if child["state"] != "available":
                    continue
                if child["kind"] == "volume":
                    self.aws("ec2", "delete-volume", "--volume-id", child["id"])
                else:
                    self.aws(
                        "ec2", "delete-network-interface", "--network-interface-id", child["id"]
                    )

        def images() -> None:
            for image in json.loads(
                self.aws("ec2", "describe-images", "--owners", "self", "--filters", tag)
            )["Images"]:
                self.aws("ec2", "deregister-image", "--image-id", image["ImageId"])
            for snap in json.loads(
                self.aws("ec2", "describe-snapshots", "--owner-ids", "self", "--filters", tag)
            )["Snapshots"]:
                self.aws("ec2", "delete-snapshot", "--snapshot-id", snap["SnapshotId"])

        def parameter() -> None:
            try:
                self.aws(
                    "ssm",
                    "delete-parameter",
                    "--name",
                    f"/semaphore/{self.run_id}/oidc-client-secret",
                )
            except RuntimeError as error:
                if "ParameterNotFound" not in str(error):
                    raise

        attempt("terminate", terminate)
        attempt("children", children)
        attempt("images", images)
        attempt("parameter", parameter)
        attempt("destroy", lambda: self.tf("destroy"))
        listings: dict[str, object] = {}
        try:
            listings["tagged"] = json.loads(
                self.aws(
                    "resourcegroupstaggingapi",
                    "get-resources",
                    "--tag-filters",
                    f"Key=semaphore:run,Values={self.run_id}",
                )
            )["ResourceTagMappingList"]
            listings["instances"] = instances(tag) + instances(cluster)
            listings["worker_children"] = worker_children()
            listings["images"] = json.loads(
                self.aws("ec2", "describe-images", "--owners", "self", "--filters", tag)
            )["Images"]
        except Exception as error:
            errors.append(f"verify: {error}")
        empty = not errors and all(value == [] for value in listings.values())
        return {"verified_empty": empty, "errors": errors, "listings": listings}

    def execute(self) -> dict:
        """Run every stage once, stop on the first failure, and always tear down."""
        status, failure = "pass", ""
        try:
            for name, step in (
                ("infrastructure", self.infrastructure),
                ("upload", self.upload),
                ("ami", self.ami),
                ("control_plane", self.control_plane),
                ("release", self.release),
                ("worker", self.worker),
                ("enroll", self.enroll),
                ("session", self.session),
                ("egress", self.egress),
            ):
                self.stage(name, step)
        except Exception as error:
            status, failure = "fail", f"{type(error).__name__}: {str(error)[-400:]}"
        finally:
            teardown = self.teardown()
        return {
            "status": status,
            "failure": failure,
            "plan_sha256": plan_digest(self.plan),
            "stages": self.stages,
            "resource_ids": self.ids,
            "teardown": teardown,
            "cleanup_uncertain": not teardown["verified_empty"],
        }


def main() -> None:
    """Validate offline; dry-run on the simulated cloud; or run one approved attempt."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument(
        "--dry-run", action="store_true", help="drive every stage against the simulated cloud"
    )
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--authorization", default="")
    parser.add_argument("--budget-usd", type=float, default=0)
    parser.add_argument("--ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json")
    parser.add_argument(
        "--registry", type=Path, default=ROOT / "docs/context/CONTINUATION_STATE.json"
    )
    parser.add_argument("--owner", default="")
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    plan = json.loads(args.plan.read_text())
    validate(plan, args.binary)
    if args.dry_run:
        from ec2_run_simulated import SimulatedCloud

        report = Run(
            plan, args.binary, SimulatedCloud(plan), sign_in=lambda origin: None, poll_s=0
        ).execute()
        print(json.dumps({"dry_run": True, "cloud_contacted": False, **report}, indent=2))
        return
    if not args.run:
        print(
            json.dumps({"valid": True, "plan_sha256": plan_digest(plan), "cloud_contacted": False})
        )
        return
    required = ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "SEMA_OIDC_CLIENT_SECRET")
    if not args.owner or args.output is None or not all(os.environ.get(k) for k in required):
        raise ValueError("owner_output_and_process_environment_credentials_required_before_claim")
    with args.output.open("x") as initial:
        json.dump(
            {"status": "not_launched", "plan_sha256": plan_digest(plan), "cloud_contacted": False},
            initial,
        )
    identity = claim(args.ledger, args.authorization, plan, args.budget_usd)
    register(args.registry, plan, args.owner)

    def sign_in(origin: str) -> None:
        print(
            f"Sign in now: sema-app auth login --origin {origin}  (press Enter when done)",
            file=sys.stderr,
        )
        input()

    report = Run(plan, args.binary, Shell(), sign_in=sign_in).execute()
    report["reservation_id"] = identity
    args.output.write_text(json.dumps(report, indent=2) + "\n")
    if report["teardown"]["verified_empty"]:
        register(args.registry, plan, args.owner, resolved=True)
    raise SystemExit(0 if report["status"] == "pass" and not report["cleanup_uncertain"] else 1)


if __name__ == "__main__":
    main()
