"""Drive every W0 stage against simulated SDK, CLI and browser boundaries."""

import json
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest
from ec2_run import ROOT, plan_digest
from staging_boot import digest
from staging_freeze import freeze
from staging_w0 import StagingRun, validate


@pytest.fixture
def frozen(tmp_path):
    assets = tmp_path / "assets"
    assets.mkdir()
    for filename in ("sema-client", "sema-linux", "rds-ca.pem"):
        (assets / filename).write_text(filename)
    fixtures = {}
    bundle = assets / "bundle"
    bundle.mkdir()
    (bundle / "fixture.txt").write_text("opaque test bundle")
    for transport in ("websocket", "webrtc"):
        (assets / f"{transport}.tar").write_text("simulated image archive")
        (assets / f"{transport}-workload.json").write_text(
            json.dumps(
                {
                    "sessions": 1,
                    "concurrency": 1,
                    "probe": {"echo_timing": transport == "websocket"},
                }
            )
        )
        (assets / f"{transport}-spec.json").write_text(
            json.dumps(
                {
                    "name": transport,
                    "gpu": {"count": 0},
                    "webrtc": transport == "webrtc",
                    "scaling": {"min_warm": 1, "max_replicas": 1},
                    "recycle": "restart_after_session",
                }
            )
        )
        fixtures[transport] = {
            "image_archive": f"{transport}.tar",
            "local_image": f"fixture/{transport}:w0",
            "spec": f"{transport}-spec.json",
            "workload": f"{transport}-workload.json",
            "artifact_source": "bundle",
        }
    terraform = {
        "run_id": "w0-test",
        "region": "us-east-1",
        "account_id": "012345678901",
        "api_hostname": "api.example.test",
        "relay_ami": "ami-0123456789abcdef0",
    }
    sources = {}
    for area in (
        "infra/staging",
        "infra/terraform",
        "infra/migrations",
        "infra/validation",
        "infra/worker-ami",
    ):
        for path in (ROOT / area).rglob("*"):
            if path.is_file() and path.suffix in (".py", ".sh", ".tf", ".sql", ".hcl"):
                sources[str(path.relative_to(ROOT))] = digest(path)
    plan = {
        "kind": "aws-staging-w0",
        "max_wall_clock_s": 600,
        "inputs": {
            **terraform,
            "terraform": terraform,
            "agent_sha256": digest(assets / "sema-linux"),
            "cli_sha256": digest(assets / "sema-client"),
            "rds_ca_sha256": digest(assets / "rds-ca.pem"),
            "browser_executable": "/browser",
            "worker_hourly_cost_micros": 20000,
        },
        "sources": sources,
        "files": {"cli": "sema-client", "agent": "sema-linux", "rds_ca": "rds-ca.pem"},
        "fixtures": fixtures,
        "artifacts": {
            str(path.relative_to(assets)): digest(path)
            for path in assets.rglob("*")
            if path.is_file()
        },
    }
    plan["plan_sha256"] = plan_digest(plan)
    work = tmp_path / "run"
    work.mkdir()
    return plan, assets, work


class SimulatedRun(StagingRun):
    """Simulate response payloads at the runner's external boundaries."""

    def __init__(self, plan, assets, work, *, fail=""):
        super().__init__(
            plan,
            assets,
            work,
            None,
            oidc_secret="fake-test-only",
            sign_in=lambda _origin: None,
            poll_s=0,
        )
        self.fail = fail
        self.app = ""
        self.commands = []
        self.suspended = set()

    @staticmethod
    def at(app, seconds):
        return (
            datetime(2026, 11, 16, tzinfo=UTC)
            + timedelta(minutes=int(app == "webrtc"), seconds=seconds)
        ).isoformat()

    def tf(self, *args):
        self.commands.append(args)
        if args[0] == "output":
            return json.dumps(
                {
                    "services": {"value": {"api": {"instance_id": "i-api"}}},
                    "fixture_repository": {"value": "fixture.example.test/w0"},
                }
            )
        return ""

    def boot(self):
        return "simulated staging bootstrap"

    def ami(self):
        return "simulated worker AMI build"

    def process(self, *argv, **_):
        if argv[:3] == ("docker", "image", "load"):
            return f"Loaded image: fixture/{Path(argv[-1]).stem}:w0\n"
        return ""

    def client(self, *args, **options):
        if args[:2] == ("image", "publish"):
            Path(args[-1]).write_text("{}")
            return json.dumps({"image": "registry.example.test/fixture@sha256:" + "a" * 64})
        if args[:2] == ("artifact", "upload"):
            return json.dumps({"artifact_id": "artifact-fixture"})
        if args[0] == "load":
            assert options["env"]["SEMA_API_KEY"] != options["env"]["SEMA_LOAD_SESSION_KEY"]
            report = Path(args[args.index("--out") + 1])
            report.write_text(
                json.dumps(
                    {
                        "usage": {"clean": True},
                        "generator": {"generator_bound": False},
                        "workload_sha256": "a" * 64,
                        "sessions": [
                            {
                                "session_id": self.app,
                                "outcome": "disconnected" if self.fail == self.app else "ok",
                                "first_useful_ms": 10,
                                "max_gap_ms": 30,
                                "decoded_color_changes": 1,
                                "ice_local_candidate_type": "relay",
                                "ice_relay_protocol": "udp",
                                "timing": {"matched_echo_ms": 8}
                                if self.app == "websocket" and self.fail != "missing-echo"
                                else {},
                            }
                        ],
                    }
                )
            )
        return ""

    def api(self, *args):
        match args[:2]:
            case ("org", "create"):
                return {"id": "org-fixture"}
            case ("app", "deploy"):
                self.app = json.loads(Path(args[args.index("--spec") + 1]).read_text())["name"]
                return {"active_revision_id": f"rev-{self.app}"}
            case ("app", "suspend"):
                assert self.app in self.reports
                self.suspended.add(self.app)
                self.commands.append(args)
                return {}
            case ("app", "status"):
                return {
                    "available_slots": 1,
                    "runtime": {
                        "recent_failures": [],
                        "allocations": [
                            {
                                "allocation_id": self.app,
                                "revision_id": f"rev-{self.app}",
                                "phase": "running",
                            }
                        ],
                        "replicas": [
                            {"allocation_id": self.app, "generation": 1, "available_slots": 1}
                        ],
                    },
                }
            case ("org-key", "create"):
                return {"token": f"fake-{args[-1]}"}
            case ("app", "usage"):
                return {
                    "sessions": [
                        {
                            "session_id": app,
                            "org_id": "org-fixture",
                            "app": app,
                            "revision_id": f"rev-{app}",
                            "replica_id": f"replica-{app}",
                            "session_minutes": 0.1,
                            "started_at": self.at(app, 2),
                            "ended_at": self.at(app, 8),
                            "end_reason": "client_closed",
                        }
                        for app in ("websocket", "webrtc")
                    ]
                }
        raise AssertionError(args)

    def worker_instance(self, _allocation):
        return f"i-{self.app}"

    def relay_status(self, _session):
        return {"closed": True, "peer_bytes_in": 400, "peer_bytes_out": 400}

    def wait_online(self, _instance):
        pass

    def operator(self, operation, *args):
        if operation == "observe":
            batch = json.loads(args[0])["sessions"]
            assert [row["session_id"] for row in batch] == ["websocket", "webrtc"]
            assert all(row["organization"] == "org-fixture" for row in batch)
            assert all("decoded_colors" not in row["measurement"] for row in batch)
            return json.dumps({"ok": True, "data": {"observations": len(batch)}})
        if operation == "status":
            return json.dumps(
                {
                    "data": {
                        "allocation_id": args[0],
                        "organization": "org-fixture",
                        "app": self.app,
                        "revision": f"rev-{self.app}",
                        "replicas": [
                            {
                                "replica_id": f"replica-{self.app}",
                                "generation": 2,
                                "state": "ready",
                                "gateway_path_healthy": True,
                                "held": 0,
                                "starts": [
                                    {
                                        "kind": "recycle",
                                        "generation": 2,
                                        "outcome": "admittable",
                                        "started_at": self.at(self.app, 8),
                                        "admittable_seconds": 2,
                                    },
                                ],
                            }
                        ],
                        "launch": {
                            "started_at": self.at(self.app, 0),
                            "admittable_seconds": 1,
                            "milestones": [{"name": "admittable", "step_seconds": 1}],
                        },
                        "allocation_state": "terminated"
                        if self.app in self.suspended
                        else "running",
                        "terminating_at": self.at(self.app, 11),
                        "terminal_at": self.at(self.app, 13),
                    }
                }
            )
        return ""

    def aws(self, *args, **_):
        if args[:3] == ("ec2", "wait", "instance-terminated"):
            self.commands.append(args)
        if args[:3] == ("ec2", "describe-instances", "--instance-ids"):
            return json.dumps(
                {
                    "Reservations": [
                        {
                            "OwnerId": self.inputs["account_id"],
                            "Instances": [
                                {
                                    "InstanceId": args[-1],
                                    "State": {"Name": "running"},
                                    "Tags": [
                                        {"Key": "semaphore:cluster", "Value": self.run_id},
                                        {
                                            "Key": "semaphore:allocation",
                                            "Value": "foreign"
                                            if self.fail == "wrong-machine"
                                            else self.app,
                                        },
                                    ],
                                }
                            ],
                        }
                    ],
                }
            )
        if args[:2] == ("ssm", "describe-parameters"):
            return '{"Parameters":[]}'
        for label, empty in {
            "describe-instances": "Reservations",
            "describe-volumes": "Volumes",
            "describe-network-interfaces": "NetworkInterfaces",
            "describe-images": "Images",
            "describe-snapshots": "Snapshots",
            "describe-vpc-endpoints": "VpcEndpoints",
        }.items():
            if args[1] == label:
                return json.dumps({empty: []})
        if args[1] == "get-resources":
            return json.dumps(
                {
                    "ResourceTagMappingList": [
                        {
                            "ResourceARN": (
                                "arn:aws:ec2:us-east-1:012345678901:vpc-endpoint/vpce-deleted"
                            )
                        }
                    ]
                }
            )
        return "{}"


def test_w0_runs_both_fixtures_reconciles_and_tears_down(frozen):
    plan, assets, work = frozen
    validate(plan, assets)
    runner = SimulatedRun(*frozen)
    report = runner.execute()
    assert report["status"] == "pass", report
    assert [row["stage"] for row in report["stages"]] == [
        "infrastructure",
        "worker_ami",
        "role_startup",
        "organization",
        "websocket",
        "webrtc",
        "evidence",
    ]
    assert report["teardown"]["verified_empty"]
    assert ("destroy",) in runner.commands
    assert (
        "ec2",
        "wait",
        "instance-terminated",
        "--instance-ids",
        "i-websocket",
    ) in runner.commands
    assert len(json.loads((work / "evidence.json").read_text())["sessions"]) == 2
    assert runner.suspended == {"websocket", "webrtc"}
    assert (work / "w0-webrtc-terminal.json").exists()
    assert (work / "session-timing-receipt.json").exists()
    for transport in ("websocket", "webrtc"):
        machine = json.loads((work / f"w0-{transport}-machine.json").read_text())
        assert machine["allocation_id"] == transport
        assert machine["instance_id"] == f"i-{transport}"
        assert machine["terminated_confirmed_at"] >= machine["running_inspected_at"]


def test_w0_refuses_a_worker_with_mismatched_provider_tags(frozen):
    runner = SimulatedRun(*frozen, fail="wrong-machine")
    report = runner.execute()
    assert report["status"] == "fail" and "did not confirm the listed worker" in report["failure"]
    assert not (runner.work / "w0-websocket-report.json").exists()
    assert report["teardown"]["verified_empty"]


@pytest.mark.parametrize(
    ("failure", "message"),
    [("websocket", "session failed"), ("missing-echo", "exact tagged echo")],
)
def test_w0_keeps_a_failed_report_and_tears_down_without_repeating(frozen, failure, message):
    runner = SimulatedRun(*frozen, fail=failure)
    report = runner.execute()
    assert report["status"] == "fail" and report["failure"].startswith("websocket:")
    assert message in report["failure"]
    assert report["teardown"]["verified_empty"]
    assert (runner.work / "w0-websocket-report.json").exists()
    assert not (runner.work / "w0-webrtc-report.json").exists()
    assert runner.commands.count(("destroy",)) == 1


def test_w0_refuses_drift_before_provisioning(frozen):
    plan, assets, _ = frozen
    (assets / "bundle/fixture.txt").write_text("changed")
    with pytest.raises(ValueError, match="drift"):
        validate(plan, assets)


def test_w0_freezes_only_read_resolved_correct_account_inputs(frozen):
    plan, assets, _ = frozen
    (assets / "release.json").write_text(
        json.dumps({key: plan[key] for key in ("files", "artifacts", "fixtures")})
    )
    config = {
        "account_id": plan["inputs"]["account_id"],
        "region": "us-east-1",
        "api_hostname": "api.example.test",
        "turn_hostname": "turn.example.test",
        "public_zone_id": "Z-example",
        "oidc_issuer": "https://auth.example.test",
        "oidc_client_id": "client",
        "browser_executable": "/browser",
    }

    class ReadOnly:
        def run(self, argv, **_):
            responses = {
                "get-caller-identity": {"Account": config["account_id"]},
                "get-service-quota": {"Quota": {"Value": 12}},
                "describe-availability-zones": {
                    "AvailabilityZones": [
                        {"ZoneName": zone} for zone in ("us-east-1a", "us-east-1b")
                    ]
                },
                "describe-orderable-db-instance-options": {
                    "OrderableDBInstanceOptions": [
                        {
                            "EngineVersion": "17.10",
                            "MultiAZCapable": True,
                            "StorageType": "gp3",
                            "SupportsStorageEncryption": True,
                            "AvailabilityZones": [
                                {"Name": zone} for zone in ("us-east-1a", "us-east-1b")
                            ],
                        }
                    ]
                },
                "get-parameter": {"Parameter": {"Value": "ami-0123456789abcdef0"}},
            }
            return json.dumps(responses[argv[6]])

    settled = freeze(
        config, assets, subject="auth0|fixture", operator_cidr="192.0.2.1/32", cloud=ReadOnly()
    )
    assert settled["inputs"]["terraform"]["postgres_version"] == "17.10"
    assert settled["inputs"]["oidc_pilot_subjects"] == ["auth0|fixture"]
    assert "budget" not in settled and settled["plan_sha256"] == plan_digest(settled)
