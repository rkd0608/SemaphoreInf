"""Drive every W0 stage against simulated SDK, CLI and browser boundaries."""

import json
import os
import signal
import subprocess
import time
from datetime import UTC, datetime, timedelta, timezone
from pathlib import Path

import pytest
import staging_nebius
import staging_w0
from ec2_run import ROOT, plan_digest
from staging_boot import digest
from staging_capacity import resolve
from staging_freeze import freeze
from staging_w0 import StagingRun, cli_utc, validate


def test_image_failure_keeps_safe_cli_diagnostic_but_other_commands_do_not(frozen, monkeypatch):
    plan, assets, work = frozen
    run = StagingRun(plan, assets, work, None, oidc_secret="", sign_in=lambda _: None)
    monkeypatch.setattr(
        subprocess,
        "run",
        lambda *a, **kw: subprocess.CompletedProcess(a, 1, b"", b"digest reference required"),
    )
    with pytest.raises(RuntimeError, match="image publish exited 1: digest reference required"):
        run.client("image", "publish", "--image", "python@sha256:" + "a" * 64)
    with pytest.raises(RuntimeError) as error:
        run.client("org-key", "create")
    assert "digest reference required" not in str(error.value)


@pytest.mark.parametrize("actions", [["create"], ["delete", "create"]])
def test_retained_apply_uses_original_state_and_refuses_replacement(frozen, monkeypatch, actions):
    plan, assets, work = frozen
    run = StagingRun(plan, assets, work, None, oidc_secret="", sign_in=lambda _: None)
    staging_w0.copy_staging_terraform(run.work / "terraform")
    (run.terraform / "w0.tfvars.json").write_text(json.dumps(run.inputs["terraform"]))
    (run.terraform / "terraform.tfstate").write_text("{}")
    calls = []

    def tf(*args):
        calls.append(args[0])
        if args[0] == "show":
            return json.dumps(
                {
                    "resource_changes": [
                        {"address": "aws_iam_role.service", "change": {"actions": actions}}
                    ]
                }
            )
        return "{}"

    monkeypatch.setattr(run, "tf", tf)
    if actions == ["create"]:
        run.resume_infrastructure()
        assert calls == ["plan", "show", "apply", "output"]
    else:
        with pytest.raises(RuntimeError, match="would remove or replace aws_iam_role.service"):
            run.resume_infrastructure()
        assert calls == ["plan", "show"]


def test_teardown_accepts_changed_build_inputs_but_checks_infrastructure(frozen):
    plan, assets, _ = frozen
    source = "pkg/agent/pull.go"
    plan["source_provenance"] = {source: "0" * 64}
    plan["sources"].update(plan["source_provenance"])
    plan["plan_sha256"] = plan_digest(plan)

    with pytest.raises(ValueError, match=source):
        staging_w0.validate(plan, assets, harness_may_drift=True)
    staging_w0.validate(plan, assets, harness_may_drift=True, teardown_only=True)
    staging_w0.validate(plan, assets, harness_may_drift=True, retained_pilot=True)

    terraform = "infra/terraform/staging/main.tf"
    plan["sources"][terraform] = "0" * 64
    plan["plan_sha256"] = plan_digest(plan)
    with pytest.raises(ValueError, match=terraform):
        staging_w0.validate(plan, assets, harness_may_drift=True, teardown_only=True)
    with pytest.raises(ValueError, match=terraform):
        staging_w0.validate(plan, assets, harness_may_drift=True, retained_pilot=True)


def test_image_preflight_uses_frozen_cli_for_every_remote_fixture(frozen, monkeypatch):
    plan, assets, work = frozen
    plan["fixtures"]["gpu"] = {
        "remote_image": "registry.test/team/gpu@sha256:" + "a" * 64,
        "spec": "websocket-spec.json",
    }
    run = StagingRun(plan, assets, work, None, oidc_secret="", sign_in=lambda _: None)
    calls = []
    monkeypatch.setattr(run, "client", lambda *a: calls.append(a) or '{"image":"resolved"}')
    run.preflight_images()
    assert calls[0] == ("validate", "--spec", str(assets / "websocket-spec.json"))
    assert calls[1][:4] == ("image", "publish", "--image", plan["fixtures"]["gpu"]["remote_image"])
    proof, image = run.publish(plan["fixtures"]["gpu"], "after-infrastructure")
    assert proof == work / "preflight-gpu-proof.json"
    assert image == "resolved"
    assert len(calls) == 2


@pytest.fixture
def frozen(tmp_path):
    assets = tmp_path / "assets"
    assets.mkdir()
    for filename in ("sema-client", "sema-linux", "rds-ca.pem", "clickhouse.tar"):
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
    capacity = resolve()
    terraform = {
        "run_id": "w0-test",
        "region": "us-east-1",
        "account_id": "012345678901",
        "api_hostname": "api.example.test",
        "relay_ami": "ami-0123456789abcdef0",
        "availability_zones": ["us-east-1a", "us-east-1b"],
        "postgres_instance_class": "db.t4g.medium",
        "postgres_version": "17.10",
        **{
            key: capacity[key]
            for key in (
                "service_instance_type",
                "relay_instance_type",
                "builder_instance_type",
                "gateway_count",
            )
        },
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
            "capacity": capacity,
            "applied_standard_vcpu_quota": 12,
            "worker_instance_type": capacity["worker_instance_type"],
            "agent_sha256": digest(assets / "sema-linux"),
            "cli_sha256": digest(assets / "sema-client"),
            "rds_ca_sha256": digest(assets / "rds-ca.pem"),
            "clickhouse_sha256": digest(assets / "clickhouse.tar"),
            "browser_executable": "/browser",
            "worker_hourly_cost_micros": 20000,
        },
        "sources": sources,
        "files": {
            "cli": "sema-client",
            "agent": "sema-linux",
            "rds_ca": "rds-ca.pem",
            "clickhouse": "clickhouse.tar",
        },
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
        self.snapshot_poll_s = 0
        self.fail = fail
        self.app = ""
        self.commands = []
        self.api_calls = []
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
        if argv[0] == "curl":
            if self.fail == "unreachable-auth":
                return "6\n000\n"
            return "0\n302\nhttps://auth.example.test/authorize"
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
        self.api_calls.append(args)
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
        if args[:2] == ("rds", "describe-db-snapshots"):
            self.snapshot_checks = getattr(self, "snapshot_checks", 0) + 1
            if self.fail == "snapshot-still-present":
                return '{"DBSnapshots":[{"Status":"available"}]}'
            if self.fail == "snapshot-being-deleted" and self.snapshot_checks <= 2:
                return '{"DBSnapshots":[{"Status":"deleting"}]}'
            raise RuntimeError("DBSnapshotNotFound")
        for label, empty in {
            "describe-instances": "Reservations",
            "describe-volumes": "Volumes",
            "describe-network-interfaces": "NetworkInterfaces",
            "describe-images": "Images",
            "describe-snapshots": "Snapshots",
            "describe-vpc-endpoints": "VpcEndpoints",
            "describe-subnets": "Subnets",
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
                        },
                        {
                            "ResourceARN": (
                                "arn:aws:ec2:us-east-1:012345678901:snapshot/snap-deleted"
                            )
                        },
                        {
                            "ResourceARN": (
                                "arn:aws:rds:us-east-1:012345678901:"
                                "snapshot:rds:w0-test-db-2026-11-16-22-00"
                            )
                        },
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
    assert report["configuration"]["required_standard_vcpus"] == 9
    assert report["configuration"]["gateway_count"] == 2
    assert json.loads((work / "auth-preflight.json").read_text()) == {
        "http_status": "302",
        "curl_exit_code": "0",
        "transport_failure": None,
        "redirect_host": "auth.example.test",
    }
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


# Every command pair the runner sends through api(), one per call site kind.
API_COMMANDS = {
    ("org", "create"),
    ("app", "deploy"),
    ("app", "status"),
    ("org-key", "create"),
    ("app", "suspend"),
    ("app", "usage"),
}


def real_api_argv(runner, args):
    """Return the exact CLI argv the unpatched api() helper sends for args."""
    sent = []

    def capture(*argv, **_):
        sent.append(argv)
        return json.dumps({"ok": True, "data": {"id": "captured"}})

    runner.client = capture
    assert StagingRun.api(runner, *args) == {"id": "captured"}
    return sent[-1]


def test_w0_api_requests_the_cli_json_output_option(frozen):
    runner = SimulatedRun(*frozen)
    argv = real_api_argv(runner, ("org", "create", "--name", "w0-test"))
    assert argv == ("org", "create", "--name", "w0-test", "--output", "json")


def test_w0_usage_window_uses_the_cli_utc_form():
    moment = datetime(2026, 11, 17, 19, 15, 19, 28967, tzinfo=UTC)
    assert cli_utc(moment) == "2026-11-17T19:15:19.028967Z"
    eastern = moment.astimezone(timezone(timedelta(hours=-5)))
    assert cli_utc(eastern) == "2026-11-17T19:15:19.028967Z"
    with pytest.raises(ValueError):
        cli_utc(moment.replace(tzinfo=None))


@pytest.mark.skipif(
    not os.environ.get("SEMA_TEST_CLI"),
    reason="set SEMA_TEST_CLI to the frozen release CLI to check its flag parser",
)
def test_w0_api_arguments_parse_with_the_real_cli(frozen):
    runner = SimulatedRun(*frozen)
    assert runner.execute()["status"] == "pass"
    assert {args[:2] for args in runner.api_calls} == API_COMMANDS
    # A plain-HTTP origin passes flag parsing, then stops before any network
    # request or credential-store read.
    env = {"PATH": os.environ["PATH"], "SEMA_API_URL": "http://cli-flag-check.invalid"}
    for args in runner.api_calls:
        argv = real_api_argv(SimulatedRun(*frozen), args)
        result = subprocess.run(
            [os.environ["SEMA_TEST_CLI"], *argv],
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
            check=False,
        )
        assert result.returncode != 0, argv
        assert "flag provided but not defined" not in result.stderr, (argv, result.stderr)
        assert "hosted HTTPS origin" in result.stderr, (argv, result.stderr)


def test_w0_refuses_a_worker_with_mismatched_provider_tags(frozen):
    runner = SimulatedRun(*frozen, fail="wrong-machine")
    report = runner.execute()
    assert report["status"] == "fail" and "did not confirm the listed worker" in report["failure"]
    assert not (runner.work / "w0-websocket-report.json").exists()
    assert report["teardown"]["verified_empty"]


def test_w0_keeps_a_snapshot_that_rds_still_reports(frozen):
    runner = SimulatedRun(*frozen, fail="snapshot-still-present")
    report = runner.execute()
    assert not report["teardown"]["verified_empty"]
    assert len(report["teardown"]["listings"]["tagged"]) == 1
    # It was re-checked for the whole bounded wait before being reported.
    assert runner.snapshot_checks == staging_w0.SNAPSHOT_CHECKS


@pytest.mark.parametrize(
    "state,date,classified",
    [
        ("PendingDeletion", "2026-12-21T00:00:00Z", True),
        ("PendingDeletion", None, False),
        ("Enabled", None, False),
        ("PendingReplicaDeletion", None, False),
    ],
)
def test_scheduled_key_classification_requires_owning_state(
    frozen, monkeypatch, state, date, classified
):
    runner = SimulatedRun(*frozen)
    arn = "arn:aws:kms:eu-north-1:123456789012:key/test-key"
    entries = [{"ResourceARN": arn}, {"ResourceARN": "arn:aws:s3:::still-present"}]
    listings = {"tagged": list(entries)}
    calls = []

    def describe(*args):
        calls.append(args)
        return json.dumps({"KeyMetadata": {"KeyState": state, "DeletionDate": date}})

    monkeypatch.setattr(runner, "aws", describe)
    pending = runner.verify_pending_key_deletions(listings)
    assert calls == [("kms", "describe-key", "--key-id", arn)]
    assert bool(pending) is classified
    assert listings["tagged"] == (entries[1:] if classified else entries)
    if classified:
        assert pending == [{"arn": arn, "state": state, "deletion_date": date}]


def test_scheduled_key_readback_failure_stays_uncertain(frozen, monkeypatch):
    runner = SimulatedRun(*frozen)
    entries = [{"ResourceARN": "arn:aws:kms:eu-north-1:123456789012:key/test-key"}]
    listings = {"tagged": entries.copy()}

    def denied(*args):
        raise RuntimeError("AccessDenied")

    monkeypatch.setattr(runner, "aws", denied)
    with pytest.raises(RuntimeError, match="AccessDenied"):
        runner.verify_pending_key_deletions(listings)
    assert listings["tagged"] == entries


def test_scheduled_key_cleanup_is_verified_without_claiming_empty(frozen, monkeypatch):
    runner = SimulatedRun(*frozen)
    original = runner.aws
    arn = "arn:aws:kms:eu-north-1:123456789012:key/test-key"

    def aws(*args, **kwargs):
        if args[:2] == ("kms", "describe-key"):
            return json.dumps(
                {
                    "KeyMetadata": {
                        "KeyState": "PendingDeletion",
                        "DeletionDate": "2026-12-21T00:00:00Z",
                    }
                }
            )
        result = original(*args, **kwargs)
        if args[:2] == ("resourcegroupstaggingapi", "get-resources"):
            value = json.loads(result)
            value["ResourceTagMappingList"].append({"ResourceARN": arn})
            return json.dumps(value)
        return result

    monkeypatch.setattr(runner, "aws", aws)
    report = runner.execute()
    assert report["status"] == "pass", report
    assert report["teardown"]["verified_cleanup"] is True
    assert report["teardown"]["verified_empty"] is False
    assert report["teardown"]["pending_key_deletions"] == [
        {"arn": arn, "state": "PendingDeletion", "deletion_date": "2026-12-21T00:00:00Z"}
    ]


def test_w0_waits_for_rds_to_finish_deleting_its_automatic_snapshot(frozen):
    # AWS removes a deleted database's automatic snapshot minutes later (2026-11-21 runs).
    runner = SimulatedRun(*frozen, fail="snapshot-being-deleted")
    report = runner.execute()
    assert report["teardown"]["verified_empty"], report["teardown"]
    assert runner.snapshot_checks == 3


def test_w0_reports_unreachable_public_auth_before_opening_browser(frozen):
    runner = SimulatedRun(*frozen, fail="unreachable-auth")
    runner.sign_in = lambda _: pytest.fail("browser opened before auth preflight passed")
    report = runner.execute()
    assert "public CLI sign-in endpoint unreachable" in report["failure"]
    assert "DNS resolution failed" in report["failure"]
    assert json.loads((runner.work / "auth-preflight.json").read_text())["curl_exit_code"] == "6"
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


@pytest.mark.parametrize(("budget", "service"), [(9, "t2.small"), (14, "t3.small")])
def test_w0_freezes_only_read_resolved_correct_account_inputs(frozen, budget, service):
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
                "get-service-quota": {"Quota": {"Value": budget}},
                "describe-availability-zones": {
                    "AvailabilityZones": [
                        {"ZoneName": zone} for zone in ("us-east-1a", "us-east-1b")
                    ]
                },
                "describe-instance-type-offerings": {
                    "InstanceTypeOfferings": [
                        {"InstanceType": kind, "Location": zone}
                        for kind in {"t3.small", service}
                        for zone in ("us-east-1a", "us-east-1b")
                    ],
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
        config,
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=ReadOnly(),
        standard_vcpus=budget,
    )
    assert settled["inputs"]["terraform"]["postgres_version"] == "17.10"
    assert settled["inputs"]["oidc_pilot_subjects"] == ["auth0|fixture"]
    assert settled["inputs"]["capacity"]["required_standard_vcpus"] == budget
    assert settled["inputs"]["terraform"]["service_instance_type"] == service
    assert settled["inputs"]["terraform"]["builder_instance_type"] == "t3.small"
    assert "budget" not in settled and settled["plan_sha256"] == plan_digest(settled)
    assert "console_hostname" not in settled["inputs"]["terraform"]
    function_plan = freeze(
        {**config, "admission_mode": "function"},
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=ReadOnly(),
        standard_vcpus=budget,
    )
    assert function_plan["inputs"]["admission_mode"] == "function"
    assert function_plan["plan_sha256"] != settled["plan_sha256"]
    with pytest.raises(ValueError, match="admission_mode"):
        freeze(
            {**config, "admission_mode": True},
            assets,
            subject="auth0|fixture",
            operator_cidr="192.0.2.1/32",
            cloud=ReadOnly(),
            standard_vcpus=budget,
        )

    split = freeze(
        {**config, "console_hostname": "console.example.test"},
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=ReadOnly(),
        standard_vcpus=budget,
    )
    assert split["inputs"]["terraform"]["console_hostname"] == "console.example.test"
    for bad in ("api.example.test", "Console.Example.test"):
        with pytest.raises(ValueError, match="console_hostname"):
            freeze(
                {**config, "console_hostname": bad},
                assets,
                subject="auth0|fixture",
                operator_cidr="192.0.2.1/32",
                cloud=ReadOnly(),
                standard_vcpus=budget,
            )
    # Plan 25 D6: the default keeps the burstable class; a config may name a non-burstable one,
    # which is the class the orderability check asks about and the plan pins.
    assert settled["inputs"]["terraform"]["postgres_instance_class"] == "db.t4g.medium"
    asked = []

    class Recording(ReadOnly):
        def run(self, argv, **kwargs):
            if argv[6] == "describe-orderable-db-instance-options":
                asked.append(argv[argv.index("--db-instance-class") + 1])
            return super().run(argv, **kwargs)

    steady = {**config, "topology": {"database_class": "db.m6i.large"}}
    settled = freeze(
        steady,
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=Recording(),
        standard_vcpus=budget,
    )
    assert asked == ["db.m6i.large"]
    assert settled["inputs"]["terraform"]["postgres_instance_class"] == "db.m6i.large"
    for bad in ("m6i.large", "db.m6i.large; rm", 3):
        with pytest.raises(ValueError, match="database_class"):
            freeze(
                {**config, "topology": {"database_class": bad}},
                assets,
                subject="auth0|fixture",
                operator_cidr="192.0.2.1/32",
                cloud=ReadOnly(),
                standard_vcpus=budget,
            )
    # R6: a Nebius placement is checked read-only and frozen, and only into a suite packet.
    from test_staging_nebius import ReadOnlyProject, frozen_inputs

    with pytest.raises(ValueError, match="suite"):
        freeze(
            config,
            assets,
            subject="auth0|fixture",
            operator_cidr="192.0.2.1/32",
            cloud=ReadOnly(),
            standard_vcpus=budget,
            nebius=frozen_inputs(),
            nebius_cli=ReadOnlyProject(),
        )

    class SuiteQuota(ReadOnly):
        def run(self, argv, **kwargs):
            if argv[6] == "get-service-quota":
                return json.dumps({"Quota": {"Value": 16}})
            return super().run(argv, **kwargs)

    nebius_cli = ReadOnlyProject()
    fleet = freeze(
        config,
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=SuiteQuota(),
        standard_vcpus=16,
        suite=True,
        nebius=frozen_inputs(),
        nebius_cli=nebius_cli,
    )
    assert fleet["inputs"]["nebius"] == frozen_inputs() and nebius_cli.calls
    assert "infra/validation/staging_nebius.py" in fleet["sources"]
    assert fleet["plan_sha256"] == plan_digest(fleet)


def test_capacity_rejects_overbudget_and_keeps_gpu_quota_separate():
    with pytest.raises(ValueError, match="requires 14 Standard vCPUs"):
        resolve(standard_vcpus=8, service_type="t3.small")
    with pytest.raises(ValueError, match="choose a CPU worker"):
        resolve(worker_type="p5.4xlarge")
    assert resolve(window="w2")["required_p_family_vcpus"] == 16
    capacity = resolve(window="w3", standard_vcpus=9)
    assert capacity["required_standard_vcpus"] == 9
    assert capacity["required_p_family_vcpus"] == 32
    assert capacity["h100_count"] == 2


def test_gpu_accounted_capacity_without_nebius_is_refused_before_apply(frozen):
    plan, assets, _ = frozen
    plan["inputs"]["capacity"]["nebius_gpu"] = True
    plan["plan_sha256"] = plan_digest(plan)
    with pytest.raises(ValueError, match="GPU profile and capacity"):
        validate(plan, assets)


class InstanceStateRun(SimulatedRun):
    """Use the runner's real wait for a worker, with EC2 and SSM answers scripted."""

    def __init__(self, *frozen, state):
        super().__init__(*frozen)
        self.state = state

    wait_online = StagingRun.wait_online

    def aws(self, *args, **_):
        if args[:2] == ("ssm", "describe-instance-information"):
            return json.dumps({"InstanceInformationList": []})
        if args[:3] == ("ec2", "describe-instances", "--instance-ids"):
            return json.dumps(
                {
                    "Reservations": [
                        {"Instances": [{"InstanceId": args[-1], "State": {"Name": self.state}}]}
                    ]
                }
            )
        return super().aws(*args)


@pytest.mark.parametrize("state", ["shutting-down", "terminated", "stopping", "stopped"])
def test_w0_worker_wait_stops_when_the_worker_is_gone(frozen, state):
    # 2026-11-17 W0: the platform terminated the worker, and the runner kept polling SSM for
    # it until the 3-hour deadline.
    runner = InstanceStateRun(*frozen, state=state)
    runner.deadline = time.monotonic() + 2
    with pytest.raises(RuntimeError, match=f"worker i-gone is {state} before it came online"):
        runner.wait_online("i-gone")


def test_w0_worker_wait_keeps_polling_a_booting_worker(frozen):
    runner = InstanceStateRun(*frozen, state="pending")
    runner.deadline = time.monotonic() + 0.2
    with pytest.raises(TimeoutError, match="max_wall_clock_exceeded"):
        runner.wait_online("i-booting")


class InterruptedTeardownRun(SimulatedRun):
    """A second Ctrl-C and a closed terminal arrive while teardown runs."""

    def teardown(self):
        os.kill(os.getpid(), signal.SIGINT)
        os.kill(os.getpid(), signal.SIGHUP)
        return super().teardown()


def test_w0_teardown_finishes_through_repeated_interrupts(frozen):
    previous = signal.signal(signal.SIGHUP, signal.default_int_handler)
    try:
        report = InterruptedTeardownRun(*frozen).execute()
    finally:
        signal.signal(signal.SIGHUP, previous)
    assert report["teardown"]["verified_empty"], report
    assert signal.getsignal(signal.SIGINT) is signal.default_int_handler


def test_w0_treats_a_closed_terminal_as_an_interrupt():
    source = (ROOT / "infra/validation/staging_w0.py").read_text()
    assert "signal.signal(signal.SIGHUP, interrupt)" in source


class FlakyLookupRun(InstanceStateRun):
    """The EC2 lookup fails transiently once, then the worker comes online."""

    def __init__(self, *frozen):
        super().__init__(*frozen, state="pending")
        self.lookups = 0

    def aws(self, *args, **_):
        if args[:2] == ("ssm", "describe-instance-information"):
            online = [{"PingStatus": "Online"}] if self.lookups >= 2 else []
            return json.dumps({"InstanceInformationList": online})
        if args[:3] == ("ec2", "describe-instances", "--instance-ids"):
            self.lookups += 1
            if self.lookups == 1:
                raise RuntimeError("RequestLimitExceeded")
        return super().aws(*args)


def test_w0_worker_wait_survives_a_transient_state_lookup_error(frozen):
    runner = FlakyLookupRun(*frozen)
    runner.deadline = time.monotonic() + 5
    runner.wait_online("i-booting")
    assert runner.lookups == 2


def suite_cloud(config, budget):
    """Read-only AWS answers for a freeze, with t2 and t3 types offered in both zones."""

    class ReadOnly:
        def run(self, argv, **_):
            responses = {
                "get-caller-identity": {"Account": config["account_id"]},
                "get-service-quota": {"Quota": {"Value": budget}},
                "describe-availability-zones": {
                    "AvailabilityZones": [
                        {"ZoneName": zone} for zone in ("us-east-1a", "us-east-1b")
                    ]
                },
                "describe-instance-type-offerings": {
                    "InstanceTypeOfferings": [
                        {"InstanceType": kind, "Location": zone}
                        for kind in ("t2.small", "t3.small")
                        for zone in ("us-east-1a", "us-east-1b")
                    ],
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

    return ReadOnly()


# Plan 20 phase 5: the workload suite on staging. Two t2.small workers, two gateways and the
# ClickHouse analytics host fit the applied 8 vCPU quota; the packet pins the harness that
# drives them.
@pytest.mark.parametrize("with_capacity", [False, True])
@pytest.mark.parametrize("m0", [False, True])
def test_suite_packet_fits_two_workers_in_eight_vcpus_and_pins_the_harness(
    frozen, with_capacity, m0
):
    plan, assets, _ = frozen
    (assets / "release.json").write_text(
        json.dumps({key: plan[key] for key in ("files", "artifacts", "fixtures")})
    )
    config = {
        "plan31_m0": m0,
        **(
            {
                "topology": {
                    "database_class": "db.m6i.large",
                    "database": {
                        "pool_max_conns": 10,
                        "max_connections": 200,
                        "headroom": 32,
                    },
                }
            }
            if m0
            else {}
        ),
        "account_id": plan["inputs"]["account_id"],
        "region": "us-east-1",
        "api_hostname": "api.example.test",
        "turn_hostname": "turn.example.test",
        "public_zone_id": "Z-example",
        "oidc_issuer": "https://auth.example.test",
        "oidc_client_id": "client",
        "browser_executable": "/browser",
    }
    capacity_controls = None
    if with_capacity:
        controls = json.loads(
            (ROOT / "infra/localstack/tests/fixtures/plan28-capacity-controls.json").read_text()
        )
        # The old mock only declared scaling/GPU fields. Capacity requires the
        # session bound and full spec that the native CLI validates.
        complete_spec = {**controls["base_spec"], "name": "websocket"}
        (assets / "websocket-spec.json").write_text(json.dumps(complete_spec))
        plan["artifacts"]["websocket-spec.json"] = digest(assets / "websocket-spec.json")
        (assets / "release.json").write_text(
            json.dumps({key: plan[key] for key in ("files", "artifacts", "fixtures")})
        )
        controls["base_spec"] = json.loads((assets / "websocket-spec.json").read_text())
        controls["base_spec"].update(
            name="$APP", image="$IMAGE", scaling={"min_warm": 1, "max_replicas": 2}
        )
        controls["base_workload"].update(app="$APP", org="$ORG", gateway_url="$GATEWAY")
        controls["execution_order"] = "floor_grouped"
        controls["cohorts"] = [{"name": "short", "duration_ms": 1, "sessions": 2, "interval_ms": 1}]
        controls["clock_policy"] = {
            "max_drift_ppm": 100,
            "max_distance_ms": 5000,
            "max_wall_error_ms": 10,
        }
        capacity_controls = {"fixture": "websocket", "controls": controls}
    settled = freeze(
        config,
        assets,
        subject="auth0|fixture",
        operator_cidr="192.0.2.1/32",
        cloud=suite_cloud(config, 8),
        suite=True,
        worker_hourly_cost_micros=23000,
        standard_vcpus=8,
        relay_type="t2.small",
        worker_type="t2.small",
        worker_count=2,
        capacity_experiment=capacity_controls,
    )
    capacity = settled["inputs"]["capacity"]
    assert settled["kind"] == "aws-staging-suite"
    assert settled.get("plan31_m0", False) is m0
    assert settled["inputs"]["run_id"].startswith("s5-")
    assert capacity["window"] == "w1" and capacity["peak_worker_count"] == 2
    assert capacity["required_standard_vcpus"] == 8 and capacity["gateway_count"] == 2
    assert {
        "infra/localstack/target.py",
        "infra/localstack/staging_target.py",
        "infra/validation/rds_failover_evidence.py",
    } <= set(settled["sources"])
    validate(settled, assets)
    tampered = json.loads(json.dumps(settled))
    tampered["inputs"]["capacity"]["peak_worker_count"] = 3
    tampered["plan_sha256"] = plan_digest(tampered)
    with pytest.raises(ValueError, match=r"capacity|requires 9 Standard vCPUs"):
        validate(tampered, assets)
    with pytest.raises(ValueError, match="requires 9 Standard vCPUs"):
        freeze(
            config,
            assets,
            subject="auth0|fixture",
            operator_cidr="192.0.2.1/32",
            cloud=suite_cloud(config, 8),
            suite=True,
            worker_hourly_cost_micros=23000,
            standard_vcpus=8,
            relay_type="t2.small",
            worker_type="t2.small",
            worker_count=3,
        )


def _worker_evidence_run(frozen, instances):
    """A StagingRun whose Nebius side answers with the given instance items."""
    plan, assets, work = frozen
    plan["inputs"]["nebius"] = {"project": "project-test"}
    (work / "nebius-run.json").write_text(json.dumps({"group": "group-1", "access_key": "key-1"}))
    run = StagingRun(plan, assets, work, None, oidc_secret="", sign_in=lambda _: None)

    def fake_cli(*args, **options):
        if args[:2] == ("compute", "instance") and args[2] == "list":
            return {"items": instances}
        if args[:2] == ("compute", "disk") and args[2] == "list":
            return {"items": []}
        if args[:4] == ("compute", "instance", "operation", "list"):
            assert args[4:] == ("--resource-id", "instance-1", "--all")
            return {
                "operations": [
                    {
                        "id": "create-1",
                        "description": "Create Instance",
                        "status": {"code": 8, "details": [{"code": "NotEnoughResources"}]},
                    }
                ]
            }
        if args[:3] == ("compute", "instance", "logs"):
            return "agent boot log: enrolling"
        if args[:3] == ("vpc", "security-group", "get"):
            return {"metadata": {"id": "group-1"}}
        raise AssertionError(f"unexpected cli call {args}")

    return run, fake_cli


def _run_instance(run):
    """One worker instance the Nebius adapter labelled for this run."""
    return {
        "metadata": {
            "id": "instance-1",
            "name": "worker",
            "labels": {"semaphore-cluster": f"{run.run_id}-workers"},
        },
        "status": "READY",
    }


def test_capture_worker_evidence_keeps_provider_state(frozen, monkeypatch):
    """R7: a failed GPU run's only chance to see the worker is this capture."""
    run, fake_cli = _worker_evidence_run(frozen, [])
    instances = [_run_instance(run)]
    _, fake_cli_with_worker = _worker_evidence_run(frozen, instances)
    monkeypatch.setattr(staging_nebius, "nebius_cli", fake_cli_with_worker)
    run.capture_worker_evidence()
    evidence = json.loads((run.work / "worker-evidence.json").read_text())
    assert evidence["instances"] == [{"id": "instance-1", "name": "worker", "status": "READY"}]
    assert evidence["instance_operations"]["instance-1"][0]["status"] == {
        "code": 8,
        "details": [{"code": "NotEnoughResources"}],
    }
    assert evidence["serial_console"]["instance-1"] == "agent boot log: enrolling"
    assert evidence["group"] == {"id": "group-1", "exists": True}
    assert "do not share" in evidence["warning"]


def test_capture_worker_evidence_keeps_logs_when_operations_are_unavailable(frozen, monkeypatch):
    run, _ = _worker_evidence_run(frozen, [])
    _, fake_cli = _worker_evidence_run(frozen, [_run_instance(run)])

    def unavailable_operations(*args, **kwargs):
        if args[:4] == ("compute", "instance", "operation", "list"):
            raise staging_nebius.NebiusNotFound("instance history unavailable")
        return fake_cli(*args, **kwargs)

    monkeypatch.setattr(staging_nebius, "nebius_cli", unavailable_operations)
    run.capture_worker_evidence()
    evidence = json.loads((run.work / "worker-evidence.json").read_text())
    assert evidence["instance_operations"] == {}
    assert "instance history unavailable" in evidence["errors"][0]
    assert evidence["serial_console"]["instance-1"] == "agent boot log: enrolling"


def test_nebius_serial_ndjson_yields_only_safe_boot_events(monkeypatch):
    from subprocess import CompletedProcess

    raw = "\n".join(
        json.dumps({"line": line})
        for line in (
            "cloud-init[1687]: /var/lib/cloud/instance/scripts/runcmd: 2: "
            "/run/semaphore/worker-bootstrap: Permission denied",
            "semaphore worker bootstrap: started",
            "worker boot stage stage=runtime-verify status=ok",
            "worker boot stage stage=enroll status=failed error=private detail",
            "worker boot stage stage=enroll status=failed another message",
        )
    )
    monkeypatch.setattr(
        staging_nebius.subprocess, "run", lambda *args, **kwargs: CompletedProcess([], 0, raw, "")
    )
    records = staging_nebius.nebius_cli("compute", "instance", "logs", "--id", "instance-1")
    assert staging_nebius.worker_boot_events(records) == [
        "bootstrap-invocation-denied",
        "bootstrap-started",
        "runtime-verify-ok",
        "enroll-failed",
    ]


def test_capture_worker_evidence_records_cli_errors_without_raising(frozen, monkeypatch):
    """A failing Nebius CLI still produces an evidence file; the error is the evidence."""
    run, _ = _worker_evidence_run(frozen, [])

    def broken_cli(*args, **options):
        raise RuntimeError("nebius offline")

    monkeypatch.setattr(staging_nebius, "nebius_cli", broken_cli)
    run.capture_worker_evidence()
    evidence = json.loads((run.work / "worker-evidence.json").read_text())
    assert evidence["errors"] and "nebius offline" in evidence["errors"][0]


def test_nebius_cli_timeout_carries_partial_output(monkeypatch):
    """A stalled create says what the CLI printed, instead of a bare TimeoutExpired string."""
    import subprocess as sp

    def stalled(*a, **kw):
        raise sp.TimeoutExpired("nebius", 180, output="operation queued: waiting for capacity\n")

    monkeypatch.setattr(sp, "run", stalled)
    with pytest.raises(RuntimeError, match="timed out after 180s.*waiting for capacity"):
        staging_nebius.nebius_cli("compute", "instance", "create", "--x")


def test_only_a_plan31_m0_packet_gets_four_hours_on_an_h100():
    assert staging_w0.h100_wall_clock_s({}) == 2 * 3600
    assert staging_w0.h100_wall_clock_s({"plan31_m0": "yes"}) == 2 * 3600
    assert staging_w0.h100_wall_clock_s({"plan31_m0": True}) == 4 * 3600


@pytest.mark.parametrize("flag", ["true", 1, None])
def test_m0_freeze_rejects_a_non_boolean_flag_before_cloud_reads(flag):
    with pytest.raises(ValueError, match="boolean"):
        freeze(
            {"plan31_m0": flag},
            Path("unused"),
            subject="test",
            operator_cidr="unused",
            cloud=None,
        )


def test_m0_freeze_requires_the_suite_before_cloud_reads():
    with pytest.raises(ValueError, match="suite packet"):
        freeze(
            {"plan31_m0": True},
            Path("unused"),
            subject="test",
            operator_cidr="unused",
            cloud=None,
        )


def test_a_fleet_placement_cluster_belongs_to_its_run():
    """M0 worker-kill: fleet workers are tagged "<run>-<placement>", not the bare run id."""
    from staging_w0 import worker_cluster_of_run

    def node(cluster):
        return {"Tags": [{"Key": "semaphore:cluster", "Value": cluster}]}

    run = "s5-20261214-0317-8d36"
    assert worker_cluster_of_run(node(run), run)
    assert worker_cluster_of_run(node(run + "-aws-cpu"), run)
    assert worker_cluster_of_run(node(run + "-nebius-h100"), run)
    assert not worker_cluster_of_run(node("s5-20261214-0317-8d3"), run)
    assert not worker_cluster_of_run(node(run + "x-aws-cpu"), run)
    assert not worker_cluster_of_run({"Tags": []}, run)


def test_an_operator_reply_past_the_ssm_cap_comes_back_whole():
    """M0 controller-restart: a kept stack's ledger outgrew SSM's 24,000-character inline cap."""
    import base64
    import gzip
    import shlex
    import subprocess as sp

    from staging_w0 import SSM_INLINE_OUTPUT_CAP, decode_packed, packed_command

    ledger = json.dumps({"data": [{"id": f"alloc-{i}", "state": "released"} for i in range(2000)]})
    assert len(ledger) > SSM_INLINE_OUTPUT_CAP
    host = sp.run(
        packed_command(f"printf %s {shlex.quote(ledger)}"),
        shell=True,
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    assert len(host) < SSM_INLINE_OUTPUT_CAP
    assert json.loads(decode_packed(host)) == json.loads(ledger)
    assert decode_packed(base64.b64encode(gzip.compress(b"")).decode()) == ""


def test_a_cut_or_failed_operator_reply_is_refused_by_name():
    import base64
    import gzip

    import pytest
    from staging_w0 import SSM_INLINE_OUTPUT_CAP, decode_packed

    whole = base64.b64encode(gzip.compress(b'{"data":[1,2,3]}' * 50)).decode()
    with pytest.raises(RuntimeError, match="complete packed payload"):
        decode_packed(whole[: len(whole) // 2])
    with pytest.raises(RuntimeError, match="SSM output cap"):
        decode_packed("A" * SSM_INLINE_OUTPUT_CAP)


def test_a_failing_operator_command_fails_its_packed_pipeline():
    import subprocess as sp

    from staging_w0 import packed_command

    command = packed_command("false")
    assert sp.run(command, shell=True, capture_output=True).returncode != 0
