"""R6 staging pieces for the Nebius placement, without AWS or Nebius (Plan 22, run matrix R6).

The staging controller runs as a fleet over an AWS and a Nebius placement. Nebius credentials are
per run (user decision 2026-11-22): an object-store access key for the controller's service
account, created at boot with an expiry and deleted at teardown, and registry access with the
service account's own IAM tokens; no long-lived Nebius secret is stored anywhere.
"""

import json
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import staging_nebius as sn  # noqa: E402

FIXTURE = HERE / "testdata" / "staging-fleet-catalog.json"

AWS = {
    "region": "us-east-1",
    "zone": "us-east-1a",
    "account": "014498623375",
    "image": "ami-0123456789abcdef0",
    "instance_type": "t2.small",
    "subnet": "subnet-0123456789abcdef0",
    "vpc": "vpc-0123456789abcdef0",
    "instance_profile": "arn:aws:iam::014498623375:instance-profile/s5-test-worker",
    "security_group": "sg-0123456789abcdef0",
    "price_micros": 23000,
    "cap": 2,
}
NEBIUS = {
    "project": "project-e00grpdppr00rfn67esey8",
    "region": "eu-north1",
    "subnet": "vpcsubnet-e00brjgpz749kg4r52",
    "security_group": "vpcsecuritygroup-e00ddc5a11j8qbt36f",
    "platform": "cpu-d3",
    "preset": "2vcpu-8gb",
    "image_id": "computeimage-e00fixtureimage0000",
    "disk_gib": 20,
    "worker_service_account": "serviceaccount-e00cr8zx214mm31x8b",
    "controller_service_account": "serviceaccount-e00txs1ygf4hhjpqxr",
    "bucket": "nebius-controller-artifacts",
    "registry": "registry-e00pte19fe1b9448k3",
    "network": "vpcnetwork-e00kskh1g1q5y9qfpq",
    "price_micros": 30000,
    "cap": 2,
}
WORKER = {
    "control_url": "https://api.staging.example.test",
    "agent_sha256": "a" * 64,
    "app_port": 18080,
    "ingress_port": 18443,
    "ice_udp_port": 19302,
}


def catalog():
    return sn.fleet_catalog(aws=AWS, nebius=NEBIUS, **WORKER)


def test_the_catalog_matches_the_fixture_go_reads():
    # cmd/sema-app's TestStagingFleetCatalogFixture loads the same file through the controller.
    assert catalog() == json.loads(FIXTURE.read_text())


def test_the_catalog_places_aws_and_nebius_with_their_own_artifacts():
    profiles = {p["name"]: p for p in catalog()["profiles"]}
    assert set(profiles) == {sn.AWS_PROFILE, sn.NEBIUS_PROFILE}
    aws, nebius = profiles[sn.AWS_PROFILE], profiles[sn.NEBIUS_PROFILE]
    assert aws["provider"] == "ec2" and "artifacts" not in aws
    assert nebius["provider"] == "nebius"
    store = nebius["artifacts"]
    assert store["credentials_env"] == sn.NEBIUS_STORE_ENV
    assert store["endpoint"] == "https://storage.eu-north1.nebius.cloud"
    assert store["registry"] == {
        "repository": "cr.eu-north1.nebius.cloud/e00pte19fe1b9448k3/apps",
        "auth": "nebius-service-account",
    }
    assert nebius["config"]["service_account_id"] == NEBIUS["worker_service_account"]
    assert (
        aws["pricing"]["instance_micros_per_hour"] < nebius["pricing"]["instance_micros_per_hour"]
    )


class FakeNebius:
    """Records CLI calls; answers like `nebius ... --format json`."""

    def __init__(self):
        self.calls, self.keys = [], {}

    def __call__(self, *args):
        self.calls.append(args)
        if args[:4] == ("iam", "v2", "access-key", "create"):
            self.keys["accesskey-e00run"] = True
            return {
                "metadata": {"id": "accesskey-e00run"},
                "status": {"aws_access_key_id": "NAKIAFIXTURE", "secret": "fixture-secret"},
            }
        if args[:4] == ("iam", "v2", "access-key", "delete"):
            self.keys.pop(args[args.index("--id") + 1], None)
            return {}
        if args[:4] == ("iam", "v2", "access-key", "get"):
            key = args[args.index("--id") + 1]
            if key not in self.keys:
                raise sn.NebiusNotFound(key)
            return {"metadata": {"id": key}}
        if args[:3] == ("vpc", "security-group", "create"):
            self.groups = {"vpcsecuritygroup-e00runscope": []}
            return {"metadata": {"id": "vpcsecuritygroup-e00runscope"}}
        if args[:3] == ("vpc", "security-rule", "create"):
            group = args[args.index("--parent-id") + 1]
            rule = f"vpcsecurityrule-e00r{len(self.groups[group])}"
            self.groups[group].append(rule)
            return {"metadata": {"id": rule}}
        if args[:3] == ("vpc", "security-rule", "list"):
            group = args[args.index("--parent-id") + 1]
            return {"items": [{"metadata": {"id": r}} for r in self.groups.get(group, [])]}
        if args[:3] == ("vpc", "security-rule", "delete"):
            rule = args[args.index("--id") + 1]
            for rules in self.groups.values():
                if rule in rules:
                    rules.remove(rule)
            return {}
        if args[:3] == ("vpc", "security-group", "delete"):
            group = args[args.index("--id") + 1]
            if self.groups.get(group):
                raise AssertionError("group deleted with rules left")
            self.groups.pop(group, None)
            return {}
        if args[:3] == ("vpc", "security-group", "get"):
            group = args[args.index("--id") + 1]
            if group not in getattr(self, "groups", {}):
                raise sn.NebiusNotFound(group)
            return {"metadata": {"id": group}}
        raise AssertionError(f"unexpected call {args}")


def test_a_run_key_expires_with_the_run_and_is_deleted_and_verified_at_teardown():
    cli = FakeNebius()
    deadline = datetime(2026, 11, 22, 16, 0, tzinfo=UTC)
    key = sn.create_run_access_key(cli, nebius=NEBIUS, run_id="s5-test", expires_at=deadline)
    assert key == {
        "id": "accesskey-e00run",
        "access_key_id": "NAKIAFIXTURE",
        "secret_key": "fixture-secret",
    }
    create = cli.calls[0]
    assert (
        "--expires-at" in create
        and create[create.index("--expires-at") + 1] == "2026-11-22T16:00:00Z"
    )
    assert (
        create[create.index("--account-service-account-id") + 1]
        == NEBIUS["controller_service_account"]
    )
    assert create[create.index("--secret-delivery-mode") + 1] == "inline"
    assert "run=s5-test" in create[create.index("--labels") + 1]
    sn.delete_run_access_key(cli, "accesskey-e00run")
    assert not sn.access_key_exists(cli, "accesskey-e00run")


def test_each_run_gets_its_own_worker_group_open_only_to_the_gateways():
    # A security rule's spec cannot be edited (update changes only name and labels), so a run
    # never narrows the standing group: it creates its own and deletes it at teardown.
    cli = FakeNebius()
    group = sn.create_run_worker_group(
        cli, nebius=NEBIUS, run_id="s5-test", gateway_ips=["3.1.2.3"]
    )
    assert group == "vpcsecuritygroup-e00runscope"
    create = cli.calls[0]
    assert create[:3] == ("vpc", "security-group", "create")
    assert create[create.index("--network-id") + 1] == NEBIUS["network"]
    ingress, egress = cli.calls[1], cli.calls[2]
    assert ingress[ingress.index("--ingress-source-cidrs") + 1] == "3.1.2.3/32"
    assert ingress[ingress.index("--ingress-destination-ports") + 1] == "18443"
    assert ingress[ingress.index("--protocol") + 1] == "TCP"
    assert egress[egress.index("--egress-destination-cidrs") + 1] == "0.0.0.0/0"
    assert all(c[c.index("--parent-id") + 1] == group for c in (ingress, egress))
    sn.delete_run_worker_group(cli, group)
    assert not sn.worker_group_exists(cli, group)
    for bad in ([], ["10.0.0.1"], ["not-an-ip"]):
        with pytest.raises(ValueError):
            sn.create_run_worker_group(cli, nebius=NEBIUS, run_id="s5-test", gateway_ips=bad)


def test_the_runtime_secret_fits_one_standard_parameter_and_is_well_formed():
    service_account = json.dumps({"subject-credentials": {"private-key": "x" * 1700, "kid": "k"}})
    secret = sn.runtime_secret(
        service_account=service_account,
        launch_key="b" * 64,
        access_key={"id": "accesskey-e00run", "access_key_id": "NAKIA", "secret_key": "s"},
    )
    assert len(secret.encode()) <= 4096
    parsed = json.loads(secret)
    assert set(parsed) == {"service_account", "launch_key", "store_access_key", "store_secret_key"}
    with pytest.raises(ValueError):
        sn.runtime_secret(
            service_account="{}",
            launch_key="short",
            access_key=parsed and {"id": "a", "access_key_id": "b", "secret_key": "c"},
        )
