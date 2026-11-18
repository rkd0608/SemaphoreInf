"""A simulated cloud for the hosted-run orchestrator's dry run and tests. No network access.

It keeps just enough state (instances, images, snapshots, the run parameter and Terraform
resources) to exercise ordering, failure handling and tag-scoped teardown verification.
"""

from __future__ import annotations

import json
from itertools import count


class SimulatedCloud:
    """Answers the orchestrator's commands from in-memory state."""

    def __init__(  # noqa: D107 - the class docstring covers construction
        self,
        plan: dict,
        *,
        fail_at: str = "",
        leak_after_teardown: bool = False,
        extra_workers: int = 0,
        egress_reached: list | None = None,
        leak_worker_child: str = "",
    ) -> None:
        self.plan, self.fail_at, self.leak = plan, fail_at, leak_after_teardown
        self.run_id = plan["inputs"]["run_id"]
        self.calls: list[list[str]] = []
        self.stdins: list[bytes] = []
        self.ids = count(1)
        self.instances: dict[str, dict] = {}
        self.images: set[str] = set()
        self.snapshots: set[str] = set()
        self.parameter = False
        self.infrastructure = False
        self.extra_workers = extra_workers
        self.egress = [] if egress_reached is None else egress_reached
        self.worker_launched = False
        # Worker volumes and interfaces; leak_worker_child is the state one is left in when its
        # instance terminates ("available" is deletable, "in-use" is stuck).
        self.children: dict[str, dict] = {}
        self.leak_child = leak_worker_child

    def _id(self, prefix: str) -> str:
        return f"{prefix}-{next(self.ids):017x}"

    def run(self, argv: list[str], *, stdin: bytes | None = None, timeout: int = 600) -> str:
        """Record the call and answer it, or raise at the injected failure point."""
        self.calls.append(list(argv))
        if stdin is not None:
            self.stdins.append(stdin)
        joined = " ".join(argv)
        if self.fail_at and self.fail_at in joined:
            raise RuntimeError(f"simulated failure at {self.fail_at}")
        if argv[0] == "terraform":
            return self._terraform(argv)
        if argv[0] == "sema-app":
            if argv[1:3] == ["app", "deploy"]:
                self.worker_launched = True  # the controller launches the warm worker after release
            return "{}"
        return self._aws(argv[argv.index("--output") + 2 :])

    def _terraform(self, argv: list[str]) -> str:
        action = argv[2]
        if action == "apply":
            self.infrastructure = True
            self.instances["i-control"] = {
                "tags": {"semaphore:run": self.run_id},
                "state": "running",
            }
        elif action == "destroy":
            self.infrastructure = False
            self.instances.pop("i-control", None)
        elif action == "output":
            return json.dumps(
                {
                    k: {"value": v}
                    for k, v in {
                        "control_instance_id": "i-control",
                        "artifact_bucket": f"{self.run_id}-artifacts-1",
                        "control_subnet_id": "subnet-control",
                        "control_security_group_id": "sg-control",
                        "control_instance_profile": (
                            "arn:aws:iam::012345678901:instance-profile/control"
                        ),
                        "worker_profile": {
                            "region": "us-east-1",
                            "account": "012345678901",
                            "subnet": "subnet-worker",
                            "vpc": "vpc-run",
                            "instance_profile": "arn:aws:iam::012345678901:instance-profile/worker",
                            "security_group": "sg-worker",
                            "ingress_port": 18443,
                        },
                    }.items()
                }
            )
        return ""

    def _aws(self, args: list[str]) -> str:
        service, op = args[0], args[1]
        if service == "ec2" and op == "run-instances":
            instance = self._id("i")
            self.instances[instance] = {"tags": {"semaphore:run": self.run_id}, "state": "running"}
            return json.dumps({"Instances": [{"InstanceId": instance}]})
        if service == "ec2" and op == "create-image":
            image, snap = self._id("ami"), self._id("snap")
            self.images.add(image)
            self.snapshots.add(snap)
            return json.dumps({"ImageId": image})
        if service == "ec2" and op == "terminate-instances":
            for instance in args[args.index("--instance-ids") + 1 :]:
                if instance in self.instances:
                    self.instances[instance]["state"] = "terminated"
                    for ref, child in list(self.children.items()):
                        if child["instance"] != instance:
                            continue
                        if self.leak_child and child["kind"] == "volume":
                            child["state"] = self.leak_child
                        else:
                            del self.children[ref]
            return "{}"
        if service == "ec2" and op == "describe-volumes":
            volumes = [
                {"VolumeId": ref, "State": c["state"]}
                for ref, c in self.children.items()
                if c["kind"] == "volume"
            ]
            return json.dumps({"Volumes": volumes})
        if service == "ec2" and op == "describe-network-interfaces":
            interfaces = [
                {"NetworkInterfaceId": ref, "Status": c["state"]}
                for ref, c in self.children.items()
                if c["kind"] == "network-interface"
            ]
            return json.dumps({"NetworkInterfaces": interfaces})
        if service == "ec2" and op in ("delete-volume", "delete-network-interface"):
            ref = args[3]
            if self.children.get(ref, {}).get("state") != "available":
                raise RuntimeError("resource in use")
            del self.children[ref]
            return "{}"
        if service == "ec2" and op == "describe-instances":
            if self.worker_launched and not any(
                "semaphore:cluster" in i["tags"] for i in self.instances.values()
            ):
                for n in range(1 + self.extra_workers):
                    instance = self._id("i")
                    self.instances[instance] = {
                        "tags": {
                            "semaphore:cluster": self.run_id,
                            "semaphore:allocation": f"{self.run_id}-alloc{n}",
                        },
                        "state": "running",
                    }
                    for kind, prefix in (("volume", "vol"), ("network-interface", "eni")):
                        child = {"kind": kind, "instance": instance, "state": "in-use"}
                        self.children[self._id(prefix)] = child
            key = (
                "semaphore:cluster"
                if "tag:semaphore:cluster" in " ".join(args)
                else "semaphore:run"
            )
            live = [
                {
                    "InstanceId": i,
                    "State": {"Name": v["state"]},
                    "Tags": [{"Key": k, "Value": t} for k, t in v["tags"].items()],
                }
                for i, v in self.instances.items()
                if key in v["tags"] and v["state"] != "terminated"
            ]
            return json.dumps({"Reservations": [{"Instances": live}] if live else []})
        if service == "ec2" and op == "describe-images":
            return json.dumps({"Images": [{"ImageId": i} for i in sorted(self.images)]})
        if service == "ec2" and op == "deregister-image":
            self.images.discard(args[args.index("--image-id") + 1])
            return "{}"
        if service == "ec2" and op == "describe-snapshots":
            return json.dumps({"Snapshots": [{"SnapshotId": s} for s in sorted(self.snapshots)]})
        if service == "ec2" and op == "delete-snapshot":
            self.snapshots.discard(args[args.index("--snapshot-id") + 1])
            return "{}"
        if service == "ssm" and op == "put-parameter":
            self.parameter = True
            return "{}"
        if service == "ssm" and op == "delete-parameter":
            if not self.parameter:
                raise RuntimeError("ParameterNotFound")
            self.parameter = False
            return "{}"
        if service == "ssm" and op == "send-command":
            command = json.loads(args[args.index("--parameters") + 1])["commands"][0]
            self.last_command = command
            return json.dumps({"Command": {"CommandId": "cmd-1"}})
        if service == "ssm" and op == "get-command-invocation":
            command = self.last_command
            out = ""
            if "control-boot.sh" in command:
                out = "control-plane-started\n"
            elif "control-admin.sh prepare" in command:
                out = "prepared\n"
            elif "control-admin.sh status" in command:
                out = json.dumps(
                    {"ok": True, "data": {"credential_expires_at": "2026-11-18T00:00:00Z"}}
                )
            elif "docker exec" in command:
                out = json.dumps(self.egress) + "\n"
            return json.dumps({"Status": "Success", "StandardOutputContent": out})
        if service == "resourcegroupstaggingapi":
            leftovers = (
                [{"ResourceARN": "arn:aws:ec2:::vpc/vpc-run"}]
                if self.infrastructure or self.leak
                else []
            )
            return json.dumps({"ResourceTagMappingList": leftovers})
        return "{}"
