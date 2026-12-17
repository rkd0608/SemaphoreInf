"""R6 staging pieces for the Nebius placement, without AWS or Nebius (Plan 22, run matrix R6).

The staging controller runs as a fleet over an AWS and a Nebius placement. Nebius credentials are
per run (user decision 2026-11-22): an object-store access key for the controller's service
account, created at boot with an expiry and deleted at teardown, and registry access with the
service account's own IAM tokens; no long-lived Nebius secret is stored anywhere.
"""

import json
import subprocess
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import staging_nebius as sn  # noqa: E402

FIXTURE = HERE / "testdata" / "staging-fleet-catalog.json"


@pytest.mark.parametrize(
    "stdout,stderr",
    [(b"partial", b" failed"), ("partial", " failed"), (None, b"failed"), (b"\xff", "failed")],
)
def test_cli_timeout_accepts_bytes_and_text(monkeypatch, stdout, stderr):
    def expired(*args, **kwargs):
        raise subprocess.TimeoutExpired("nebius", 1, output=stdout, stderr=stderr)

    monkeypatch.setattr(sn.subprocess, "run", expired)
    with pytest.raises(RuntimeError, match="timed out after 1s; partial output"):
        sn.nebius_cli("compute", "instance", "delete", timeout=1)
    with pytest.raises(RuntimeError, match="^Nebius serial log query timed out$"):
        sn.nebius_cli("compute", "instance", "logs", timeout=1)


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
    "project": "project-u02jzrx9ig00hqks709xw6",
    "region": "us-north1",
    "subnet": "vpcsubnet-u02fg4djc9ej0xaw06",
    "security_group": "vpcsecuritygroup-u02fixturegroup00",
    "platform": "cpu-d3",
    "preset": "2vcpu-8gb",
    "image_id": "computeimage-e00fixtureimage0000",
    "disk_gib": 20,
    "worker_service_account": "serviceaccount-u02wj08z7q6m3y2tmp",
    "controller_service_account": "serviceaccount-e00txs1ygf4hhjpqxr",
    "bucket": "nebius-controller-artifacts-us-north1",
    "registry": "registry-u02w23yaxnw6np1c8w",
    "network": "vpcnetwork-u02e3pfgf9619xxxz0",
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
    assert store["endpoint"] == "https://storage.us-north1.nebius.cloud"
    assert store["registry"] == {
        "repository": "cr.us-north1.nebius.cloud/u02w23yaxnw6np1c8w/apps",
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

    def __call__(self, *args, timeout=180):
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


class FakeProject(FakeNebius):
    """Adds the project's instances and disks, labelled as the Nebius adapter labels them."""

    def __init__(self, instances=(), disks=()):
        super().__init__()
        self.instances = dict(instances)
        self.disks = dict(disks)

    def __call__(self, *args, timeout=180):
        if args[:3] == ("compute", "instance", "list"):
            self.calls.append(args)
            return {
                "items": [
                    {"metadata": {"id": i, "labels": lbl}} for i, lbl in self.instances.items()
                ]
            }
        if args[:3] == ("compute", "disk", "list"):
            self.calls.append(args)
            return {
                "items": [{"metadata": {"id": d, "labels": lbl}} for d, lbl in self.disks.items()]
            }
        if args[:3] == ("compute", "instance", "delete"):
            self.calls.append(args)
            self.instances.pop(args[args.index("--id") + 1], None)
            return {}
        if args[:3] == ("compute", "disk", "delete"):
            self.calls.append(args)
            self.disks.pop(args[args.index("--id") + 1], None)
            return {}
        return super().__call__(*args)


def test_teardown_deletes_the_runs_nebius_leftovers_and_proves_them_gone():
    run_label = {"semaphore-cluster": "s5-test-nebius-cpu", "semaphore-allocation": "a1"}
    bare = {"semaphore-cluster": "s5-test", "semaphore-allocation": "a2"}
    other = {"semaphore-cluster": "s5-other-nebius-cpu", "semaphore-allocation": "b1"}
    cli = FakeProject(
        instances=[
            ("computeinstance-run", run_label),
            ("computeinstance-bare", bare),
            ("computeinstance-other", other),
        ],
        disks=[
            ("computedisk-run", run_label),
            ("computedisk-bare", bare),
            ("computedisk-other", other),
        ],
    )
    key = sn.create_run_access_key(
        cli, nebius=NEBIUS, run_id="s5-test", expires_at=datetime(2026, 11, 22, 16, 0, tzinfo=UTC)
    )
    group = sn.create_run_worker_group(
        cli, nebius=NEBIUS, run_id="s5-test", gateway_ips=["3.1.2.3"]
    )
    result = sn.cleanup_run(
        cli, nebius=NEBIUS, run_id="s5-test", state={"access_key": key["id"], "group": group}
    )
    assert result["errors"] == []
    assert result["listings"] == {
        "nebius_instances": [],
        "nebius_disks": [],
        "nebius_access_key": [],
        "nebius_group": [],
    }
    # Another run's resources in the same project are never touched.
    assert "computeinstance-other" in cli.instances and "computedisk-other" in cli.disks
    assert "computeinstance-bare" not in cli.instances and "computedisk-bare" not in cli.disks
    deleted = [c for c in cli.calls if c[2] == "delete"]
    assert deleted.index(next(c for c in deleted if c[1] == "instance")) < deleted.index(
        next(c for c in deleted if c[1] == "disk")
    ), "a VM's disks are deleted after the VM"


def test_teardown_reports_what_it_could_not_remove():
    run_label = {"semaphore-cluster": "s5-test-nebius-cpu", "semaphore-allocation": "a1"}

    class Stuck(FakeProject):
        def __call__(self, *args, timeout=180):
            if args[:3] == ("compute", "instance", "delete"):
                raise RuntimeError("nebius compute instance delete failed: busy")
            return super().__call__(*args)

    cli = Stuck(instances=[("computeinstance-run", run_label)])
    result = sn.cleanup_run(cli, nebius=NEBIUS, run_id="s5-test", state={})
    assert result["listings"]["nebius_instances"] == ["computeinstance-run"]
    assert result["errors"]


def test_boot_creates_the_group_before_the_key_and_saves_each_id_as_it_goes(tmp_path):
    saved = []
    cli = FakeNebius()
    inputs = {
        "run_id": "s5-test",
        "region": "us-east-1",
        "account_id": "014498623375",
        "worker_instance_type": "t2.small",
        "worker_hourly_cost_micros": 23000,
        "worker_app_port": 18080,
        "agent_sha256": "a" * 64,
        "nebius": {k: v for k, v in NEBIUS.items() if k != "security_group"},
    }
    outputs = {
        "worker_ami": "ami-0123456789abcdef0",
        "control_settings": {
            "api_origin": "https://api.staging.example.test",
            "worker_zone": "us-east-1a",
            "worker_subnet": "subnet-0123456789abcdef0",
            "worker_vpc": "vpc-0123456789abcdef0",
            "worker_profile": "arn:aws:iam::014498623375:instance-profile/s5-test-worker",
            "worker_group": "sg-0123456789abcdef0",
            "worker_port": 18443,
            "egress_ip": "3.1.2.3",
        },
        "relay_settings": {"worker_ice_port": 19302},
    }
    fleet = sn.boot_fleet(
        cli,
        inputs=inputs,
        outputs=outputs,
        expires_at=datetime(2026, 11, 22, 16, 0, tzinfo=UTC),
        service_account='{"subject-credentials": {"kid": "k"}}',
        save_state=lambda state: saved.append(dict(state)),
    )
    assert saved == [
        {"group": "vpcsecuritygroup-e00runscope"},
        {"group": "vpcsecuritygroup-e00runscope", "access_key": "accesskey-e00run"},
    ]
    nebius = next(p for p in fleet["catalog"]["profiles"] if p["name"] == sn.NEBIUS_PROFILE)
    assert nebius["config"]["security_group"] == "vpcsecuritygroup-e00runscope"
    aws = next(p for p in fleet["catalog"]["profiles"] if p["name"] == sn.AWS_PROFILE)
    assert aws["config"]["image"] == "ami-0123456789abcdef0"
    secret = json.loads(fleet["secret"])
    assert secret["store_access_key"] == "NAKIAFIXTURE" and len(secret["launch_key"]) == 64


def frozen_inputs():
    return {k: v for k, v in NEBIUS.items() if k != "security_group"}


def test_nebius_inputs_are_checked_before_they_enter_a_plan():
    sn.validate_inputs(frozen_inputs())
    for key, bad in {
        "project": "default-project",
        "subnet": "subnet-1",
        "region": "EU North",
        "image_id": "",
        "disk_gib": 0,
        "price_micros": -1,
        "cap": 0,
        "bucket": "Bad_Bucket",
        "controller_service_account": NEBIUS["worker_service_account"],
    }.items():
        with pytest.raises(ValueError):
            sn.validate_inputs({**frozen_inputs(), key: bad})
    with pytest.raises(ValueError):
        sn.validate_inputs({**frozen_inputs(), "surprise": 1})
    with pytest.raises(ValueError):
        sn.validate_inputs({**frozen_inputs(), "security_group": "vpcsecuritygroup-e00x"})


def test_serving_check_is_optional_and_reaches_the_worker_profile():
    """ADR-117 rollout: absent renders no key (unchanged plans); set must be a known mode."""
    ports = {
        "control_url": "https://w.example.test",
        "agent_sha256": "a" * 64,
        "app_port": 18080,
        "ingress_port": 18443,
    }
    assert "serving_check" not in sn.nebius_worker_profile(NEBIUS, **ports)
    for mode in ("directory", "local"):
        sn.validate_inputs({**frozen_inputs(), "serving_check": mode})
        profile = sn.nebius_worker_profile({**NEBIUS, "serving_check": mode}, **ports)
        assert profile["serving_check"] == mode
    for bad in ("remote", "", None, 1, []):
        with pytest.raises(ValueError):
            sn.validate_inputs({**frozen_inputs(), "serving_check": bad})


class ReadOnlyProject:
    """Answers the freeze's read-only Nebius checks; fails the test if anything is changed."""

    KINDS = ("project", "subnet", "image", "service-account", "bucket", "registry")

    def __init__(self, versioning="ENABLED", bucket=None, **broken):
        self.broken, self.calls, self.versioning = broken, [], versioning
        self.bucket = bucket or NEBIUS["bucket"]

    def __call__(self, *args, timeout=180):
        self.calls.append(args)
        assert "get" in args or "list" in args, f"freeze changed Nebius: {args}"
        kind = next(a for a in args if a in self.KINDS)
        if self.broken.get(kind):
            raise sn.NebiusNotFound(kind)
        if kind == "project":
            region = "eu-north1" if args[-1] == STORE["project"] else "us-north1"
            return {"spec": {"region": region}, "status": {"project_state": "ACTIVE"}}
        if kind == "subnet":
            return {"spec": {"network_id": NEBIUS["network"]}}
        if kind == "image":
            return {"status": {"state": "READY", "min_disk_size_bytes": str(20 * 1024**3)}}
        if kind == "bucket":
            item = {"metadata": {"name": self.bucket}, "spec": {}}
            if self.versioning:
                item["spec"]["versioning_policy"] = self.versioning
            return {"items": [item]}
        return {"metadata": {"id": args[-1]}}


def test_the_freeze_checks_every_nebius_reference_read_only():
    cli = ReadOnlyProject()
    sn.verify_inputs(cli, frozen_inputs())
    kinds = {next(a for a in c if a in ReadOnlyProject.KINDS) for c in cli.calls}
    assert {"project", "subnet", "image", "service-account", "bucket", "registry"} <= kinds
    for kind in ("image", "registry", "bucket"):
        with pytest.raises(ValueError):
            sn.verify_inputs(ReadOnlyProject(**{kind: True}), frozen_inputs())
    with pytest.raises(ValueError):
        sn.verify_inputs(ReadOnlyProject(), {**frozen_inputs(), "network": "vpcnetwork-e00other"})


REFUSING = {
    "project": "project-e00grpdppr00rfn67esey8",
    "region": "eu-north1",
    "subnet": "vpcsubnet-e00brjgpz749kg4r52",
    "network": "vpcnetwork-e00kskh1g1q5y9qfpq",
    "security_group": "vpcsecuritygroup-e00tcpzsbmsyq13x4c",
    "image_id": "computeimage-e00publicubuntu0000",
    "worker_service_account": "serviceaccount-e00cr8zx214mm31x8b",
    "platform": "cpu-d3",
    "preset": "2vcpu-8gb",
}


def test_a_refusing_placement_is_the_cheapest_and_copies_nothing():
    # MC-02/MC-04 on staging (user choice 2026-11-22): a real zero-quota Nebius region refuses
    # every create (probe 2026-11-22: ResourceExhausted with QuotaFailure, nothing left).
    with_refusing = sn.fleet_catalog(aws=AWS, nebius={**NEBIUS, "refusing": REFUSING}, **WORKER)
    profiles = {p["name"]: p for p in with_refusing["profiles"]}
    assert list(profiles) == [sn.AWS_PROFILE, sn.NEBIUS_PROFILE, sn.REFUSING_PROFILE]
    refusing = profiles[sn.REFUSING_PROFILE]
    price = "instance_micros_per_hour"
    assert refusing["pricing"][price] < min(
        profiles[n]["pricing"][price] for n in (sn.AWS_PROFILE, sn.NEBIUS_PROFILE)
    )
    assert refusing["max_allocations"] == 1 and "artifacts" not in refusing
    assert refusing["config"]["project"] == REFUSING["project"]
    assert refusing["config"]["image_id"] == REFUSING["image_id"]
    assert sn.profile_names(with_refusing) == ["aws-cpu", "nebius-cpu", "nebius-refusing"]
    assert sn.profile_names(catalog()) == ["aws-cpu", "nebius-cpu"]


def test_the_refusing_inputs_are_checked_and_its_quota_must_stay_below_the_preset():
    inputs = {**frozen_inputs(), "refusing": dict(REFUSING)}
    sn.validate_inputs(inputs)
    with pytest.raises(ValueError):
        sn.validate_inputs({**inputs, "refusing": {**REFUSING, "project": "nope"}})
    with pytest.raises(ValueError):
        sn.validate_inputs({**inputs, "refusing": {**REFUSING, "project": NEBIUS["project"]}})

    class Quota(ReadOnlyProject):
        KINDS = (*ReadOnlyProject.KINDS, "quota-allowance")

        def __init__(self, limit, **broken):
            super().__init__(**broken)
            self.limit = limit

        def __call__(self, *args, timeout=180):
            if "quota-allowance" in args:
                self.calls.append(args)
                return {
                    "items": [
                        {
                            "metadata": {"name": "compute.instance.non-gpu.vcpu"},
                            "spec": {"region": "eu-north1", "limit": str(self.limit)},
                        },
                        {
                            "metadata": {"name": "compute.instance.non-gpu.vcpu"},
                            "spec": {"region": "us-north1", "limit": "200"},
                        },
                    ]
                }
            if "project" in args and REFUSING["project"] in args:
                return {"spec": {"region": "eu-north1"}, "status": {"project_state": "ACTIVE"}}
            if "subnet" in args and REFUSING["subnet"] in args:
                return {"spec": {"network_id": REFUSING["network"]}}
            return super().__call__(*args)

    sn.verify_inputs(Quota(0), inputs, tenant="tenant-e00m5gz4brmqv4maec")
    with pytest.raises(ValueError, match="quota"):
        sn.verify_inputs(Quota(8), inputs, tenant="tenant-e00m5gz4brmqv4maec")


def test_the_targets_placement_table_matches_the_catalog():
    inputs = {
        "worker_hourly_cost_micros": AWS["price_micros"],
        "nebius": {**frozen_inputs(), "refusing": dict(REFUSING)},
    }
    table = sn.placement_table(inputs)
    built = sn.fleet_catalog(aws=AWS, nebius={**NEBIUS, "refusing": REFUSING}, **WORKER)
    for profile in built["profiles"]:
        row = table[profile["name"]]
        assert row["price"] == profile["pricing"]["instance_micros_per_hour"]
        assert row["cap"] == profile["max_allocations"]
        assert row["provider"] == {"ec2": "aws", "nebius": "nebius"}[profile["provider"]]
    assert table[sn.REFUSING_PROFILE]["refusing"] is True
    assert not table[sn.NEBIUS_PROFILE].get("refusing")
    assert set(sn.placement_table({**inputs, "nebius": frozen_inputs()})) == {
        "aws-cpu",
        "nebius-cpu",
    }


# R6 2026-11-22: the us-north1 project has no bucket-size quota, so its workers read from a
# bucket in the eu-north1 project (probe nebius-copy-probe-20261122-174256).
STORE = {"project": "project-e00grpdppr00rfn67esey8", "region": "eu-north1"}
STORE_BUCKET = "nebius-controller-artifacts"


def with_store():
    return {**frozen_inputs(), "bucket": STORE_BUCKET, "store": dict(STORE)}


def test_the_artifact_store_defaults_to_the_workers_project_and_region():
    assert sn.artifact_store(frozen_inputs()) == {
        "project": NEBIUS["project"],
        "region": NEBIUS["region"],
        "bucket": NEBIUS["bucket"],
    }


def test_a_separate_store_sets_the_catalog_endpoint_and_the_run_keys_project():
    inputs = with_store()
    sn.validate_inputs(inputs)
    assert sn.artifact_store(inputs) == {**STORE, "bucket": "nebius-controller-artifacts"}
    cli = FakeNebius()
    sn.create_run_access_key(
        cli, nebius=inputs, run_id="s5-test", expires_at=datetime(2026, 11, 22, 16, tzinfo=UTC)
    )
    create = cli.calls[0]
    assert create[create.index("--parent-id") + 1] == STORE["project"]


def test_a_separate_store_is_checked_in_its_own_project_and_must_be_versioned():
    cli = ReadOnlyProject(bucket=STORE_BUCKET)
    sn.verify_inputs(cli, with_store())
    lists = [c for c in cli.calls if "bucket" in c]
    assert lists and all(c[c.index("--parent-id") + 1] == STORE["project"] for c in lists)
    with pytest.raises(ValueError, match="versions"):
        sn.verify_inputs(ReadOnlyProject(versioning="SUSPENDED", bucket=STORE_BUCKET), with_store())
    wrong_region = {**with_store(), "store": {**STORE, "region": "us-north1"}}
    with pytest.raises(ValueError, match="store region"):
        sn.verify_inputs(ReadOnlyProject(bucket=STORE_BUCKET), wrong_region)


def test_store_inputs_are_exact():
    for bad in ({"project": STORE["project"]}, {**STORE, "bucket": "x"}, {**STORE, "region": "EU"}):
        with pytest.raises(ValueError):
            sn.validate_inputs({**frozen_inputs(), "store": bad})


def test_the_catalog_points_nebius_workers_at_a_separate_store():
    inputs = {**NEBIUS, "bucket": "nebius-controller-artifacts", "store": STORE}
    built = sn.fleet_catalog(aws=AWS, nebius=inputs, **WORKER)
    nebius = {p["name"]: p for p in built["profiles"]}[sn.NEBIUS_PROFILE]
    assert nebius["artifacts"]["endpoint"] == "https://storage.eu-north1.nebius.cloud"
    assert nebius["artifacts"]["region"] == "eu-north1"
    assert nebius["artifacts"]["bucket"] == "nebius-controller-artifacts"
    # The workers, their registry and their project stay in us-north1.
    assert nebius["config"]["region"] == "us-north1"
    assert nebius["artifacts"]["registry"]["repository"].startswith("cr.us-north1.")


@pytest.mark.parametrize(
    "minimum,ok",
    [
        (30 * 1024**3, False),
        (20 * 1024**3, True),
        (20 * 1024**3 + 1, False),
        (None, False),
        (0, False),
    ],
)
def test_freeze_checks_image_minimum_disk_bytes(minimum, ok):
    base = ReadOnlyProject()

    def cli(*args):
        value = base(*args)
        if args[:2] == ("compute", "image"):
            value["status"]["min_disk_size_bytes"] = minimum
        return value

    if ok:
        sn.verify_inputs(cli, frozen_inputs())
    else:
        with pytest.raises(ValueError, match="minimum"):
            sn.verify_inputs(cli, frozen_inputs())


def private_policy():
    return {
        **NEBIUS,
        "private": True,
        "worker_path": "link",
        "egress_allowlist": [
            {"purpose": purpose, "protocol": "TCP", "port": port, "cidrs": [cidr]}
            for purpose, port, cidr in [
                ("control-plane", 8443, "@control-plane"),
                ("gateway-links", 18444, "@gateway-links"),
                ("registry", 443, "@registry"),
                ("object-storage", 443, "@object-storage"),
                ("dns", 53, "169.254.169.2/32"),
                ("metadata", 80, "169.254.169.254/32"),
            ]
        ],
    }


def test_private_policy_resolves_only_run_dependencies_before_any_create():
    frozen = private_policy()
    output = {
        "control_settings": {"nebius_worker_origin": "https://control.example.test:8443"},
        "worker_link_settings": {
            "destination_ips": ["3.1.2.3", "3.1.2.4"],
            "addresses": ["stack.elb.eu-north-1.amazonaws.com:18444"],
        },
    }
    hosts = []

    def resolve(host):
        hosts.append(host)
        return ["8.1.2.3"]

    resolved = sn.resolve_private_egress(frozen, output, resolve=resolve)
    assert all(c.endswith("/32") for r in resolved["egress_allowlist"] for c in r["cidrs"])
    assert resolved["egress_allowlist"][1]["cidrs"] == ["3.1.2.3/32", "3.1.2.4/32"]
    assert frozen["egress_allowlist"][1]["cidrs"] == ["@gateway-links"]
    assert hosts[0] == "control.example.test"
    cli = FakeNebius()
    sn.create_run_worker_group(cli, nebius=resolved, run_id="s5-test", gateway_ips=[])
    assert not any("--ingress-source-cidrs" in c for c in cli.calls)
    assert not any("0.0.0.0/0" in c for c in cli.calls)
    for ip in ("10.0.0.1", "127.0.0.1", "169.254.169.254"):
        with pytest.raises(ValueError):
            sn.resolve_private_egress(frozen, output, resolve=lambda _, address=ip: [address])
    cli = FakeNebius()
    with pytest.raises(ValueError):
        sn.create_run_worker_group(cli, nebius=frozen, run_id="s5-test", gateway_ips=[])
    assert cli.calls == []


def test_boot_disk_type_is_optional_validated_and_reaches_the_worker_profile():
    """ADR-150: absent keeps Network SSD; an NVMe-backed type is sized in 93 GiB units."""
    ports = {
        "control_url": "https://w.example.test",
        "agent_sha256": "a" * 64,
        "app_port": 18080,
        "ingress_port": 18443,
    }
    assert "disk_type" not in sn.nebius_worker_profile(NEBIUS, **ports)
    for kind, size in (("network_ssd", 120), ("network_ssd_non_replicated", 465), ("network_ssd_io_m3", 930)):
        sn.validate_inputs({**frozen_inputs(), "disk_type": kind, "disk_gib": size})
        profile = sn.nebius_worker_profile({**NEBIUS, "disk_type": kind, "disk_gib": size}, **ports)
        assert (profile["disk_type"], profile["disk_gib"]) == (kind, size)
    for kind, size in (("network_hdd", 120), ("network_ssd_non_replicated", 120), ("", 93), (None, 93)):
        with pytest.raises(ValueError):
            sn.validate_inputs({**frozen_inputs(), "disk_type": kind, "disk_gib": size})
