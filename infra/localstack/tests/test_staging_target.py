"""The staging target against a recording runner: no AWS calls (Plan 20 phase 5)."""

import json
import socket
import subprocess
import sys
import time
import urllib.error
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import cloudwatch  # noqa: E402
import staging_target  # noqa: E402
import target  # noqa: E402
import workloads  # noqa: E402
from staging_target import StagingTarget, WorkerWatcher  # noqa: E402

ROOT = HERE.parents[1]


class Runner:
    """Records what the target asks of the W0 StagingRun."""

    def __init__(self, work):
        self.run_id, self.region, self.work = "s5-test", "us-east-1", work
        self.origin = "https://api.example.test"
        self.cli, self.docker = Path("/bin/false"), work / "docker"
        self.artifacts = work / "assets"
        self.inputs = {
            "capacity": {
                "peak_worker_count": 3,
                "service_instance_type": "t2.small",
                "relay_instance_type": "t2.small",
                "worker_instance_type": "t2.small",
                "gateway_count": 2,
            },
            "terraform": {"postgres_instance_class": "db.t4g.medium", "postgres_version": "17.10"},
        }
        self.outputs = {
            "services": {
                name: {"instance_id": f"i-{name}"}
                for name in ("api", "controller", "gateway-a", "gateway-b")
            }
            | {"analytics": {"instance_id": "i-analytics", "private_ip": "10.0.1.9"}},
            "turn_instance_id": "i-turn",
            "target_groups": {"public-gateway": "arn:tg"},
        }
        self.calls, self.ledger, self.instances = [], [], {}

    def operator(self, *args):
        self.calls.append(("operator", *args))
        if args[0] == "call" and args[2].startswith("/v1/operator/allocations"):
            return json.dumps({"ok": True, "data": self.ledger})
        return json.dumps({"ok": True, "data": {"open_sessions": 0}})

    def ssm(self, instance, command, timeout=900):
        self.calls.append(("ssm", instance, command))
        return "active\n"

    def aws(self, *args, **_):
        self.calls.append(("aws", *args))
        return "{}"

    def preflight_images(self):
        self.calls.append(("preflight_images",))

    def worker_instance(self, allocation):
        return self.instances.get(allocation, "")

    def wait_online(self, instance):
        self.calls.append(("wait_online", instance))


@pytest.fixture
def staging(tmp_path):
    return StagingTarget(Runner(tmp_path))


def test_operator_calls_go_through_the_api_host_allowlist(staging):
    assert staging.integrity() == {"open_sessions": 0}
    staging.operator("PUT", "/v1/operator/orgs/o/session-limits", {"app": "a", "max_held": 1})
    calls = [c for c in staging.runner.calls if c[0] == "operator"]
    assert calls[0] == ("operator", "call", "GET", "/v1/operator/integrity")
    assert calls[1][:4] == ("operator", "call", "PUT", "/v1/operator/orgs/o/session-limits")
    assert json.loads(calls[1][4]) == {"app": "a", "max_held": 1}


def test_release_access_compares_paths_and_repairs_only_existing_operator_rules(
    staging, monkeypatch
):
    runner = staging.runner
    runner.outputs["target_groups"]["public-api"] = "arn:api"
    staging.operator_cidr = "192.0.2.1/32"

    def public_probe(url, *, timeout):
        assert url == staging.origin + "/v1/auth/session" and timeout <= 5
        raise urllib.error.URLError(socket.gaierror("private resolver detail"))

    def aws(*args, timeout):
        assert args == ("elbv2", "describe-target-health", "--target-group-arn", "arn:api")
        return '{"TargetHealthDescriptions":[{"TargetHealth":{"State":"healthy"}}]}'

    def ssm(instance, command, *, timeout, wait_timeout):
        assert instance == "i-api" and "http://127.0.0.1:8080/v1/auth/session" in command
        assert timeout == 30 and wait_timeout <= 18
        return "401"

    def tf(*args, timeout):
        runner.calls.append(args)
        assert 0 < timeout <= 45

    monkeypatch.setattr(staging_target.urllib.request, "urlopen", public_probe)
    monkeypatch.setattr(staging_target, "public_address", lambda: "192.0.2.2")
    runner.aws, runner.ssm, runner.tf = aws, ssm, tf
    record = staging.recover_release_access(time.monotonic() + 90, diagnose=True)
    assert record["public_api"] == {"class": "dns"}
    assert record["alb_targets"] == [{"state": "healthy", "reason": None}]
    assert record["api_host"] == {"status": 401}
    assert record["operator_cidr_move"]["to"] == "192.0.2.2/32"
    assert runner.calls[0][4:] == (
        "-var=operator_cidr=192.0.2.2/32",
        *(f"-target={rule}" for rule in staging_target.OPERATOR_RULES),
    )


def test_attach_reuses_its_own_organization_and_retains_prior_attempt(staging, monkeypatch):
    staging.reuse_session = True
    monkeypatch.setattr(
        staging,
        "api",
        lambda *args: [
            {"name": "other-run", "id": "other"},
            {"name": staging.run_id, "id": "original"},
        ],
    )
    monkeypatch.setattr(staging, "sign_in", lambda: pytest.fail("valid session was discarded"))
    suite = workloads.Suite(staging)
    assert suite.organization() == "original"
    original = workloads.Run(suite, "gpu-echo", {})
    resumed = workloads.Run(suite, "gpu-echo", {})
    assert resumed.dir != original.dir and resumed.app != original.app
    staging.resume_uploads = {"gpu-speaches"}
    stt = workloads.Run(suite, "gpu-speaches", {})
    continued = workloads.Run(suite, "gpu-speaches", {})
    assert continued.dir != stt.dir and continued.app == stt.app


def test_resume_uploads_only_selects_cases_before_deployment(tmp_path):
    import staging_suite

    plan = {"inputs": {"run_id": "r7"}, "plan_sha256": "test"}
    blocked = {"status": "blocked", "error": "CommandOverran: sema-app artifact upload timed out"}
    receipt = tmp_path / "result-resumed-140000.json"
    receipt.write_text(
        json.dumps(
            {
                "run_id": "r7",
                "plan_sha256": "test",
                "teardown": {"retained": True},
                "stages": [{"stage": "role_startup", "ok": True}],
                "workloads": {
                    "gpu-echo": {"status": "observed"},
                    "gpu-speaches": blocked,
                    "gpu-http-llm": {
                        **blocked,
                        "steps": {"deploy": {"revision": "already-deployed"}},
                    },
                },
            }
        )
    )
    assert staging_suite.retained_upload_cases(tmp_path, plan) == (["gpu-speaches"], receipt)


def test_observation_probe_gets_the_remaining_run_window(staging, tmp_path, monkeypatch):
    staging.runner.plan = {"files": {"r7_probe": "r7-probe"}}
    monkeypatch.setattr(staging, "seconds_left", lambda: 410.8)
    run = SimpleNamespace(
        dir=tmp_path,
        org="org",
        app="app",
        observation_only=True,
        keys={"sessions:mint": "fixture-key"},
    )

    def process(*args, env, timeout):
        assert timeout == 410
        assert env["SEMA_R7_PROBE_TIMEOUT"] == "400s"
        Path(args[-1]).write_text('{"complete": true}')

    staging.runner.process = process
    assert staging.r7_probe(run, "llm") == {"complete": True}


def test_controller_failure_snapshot_preserves_provider_denial(staging):
    denied = 'level=WARN msg="nebius worker create failed" error="PermissionDenied"'

    def ssm(instance, command, timeout):
        assert instance == "i-controller"
        lines = ["ActiveState=active", "NRestarts=0"]
        for marker, lookup in zip(
            command.splitlines()[2::2], command.splitlines()[3::2], strict=True
        ):
            lines.append(marker.removeprefix("echo "))
            if "nebius worker create failed" in lookup:
                lines.append(denied)
        return "\n".join(lines) + "\n"

    staging.runner.ssm = ssm
    evidence = staging.controller_failure_snapshot(("slot bound fully held",))
    assert evidence["controller_service"] == {"ActiveState": "active", "NRestarts": "0"}
    assert evidence["controller_journal"]["slot bound fully held"] == []
    assert evidence["controller_journal"]["nebius worker create failed"] == [denied]


def test_image_preflight_failure_prevents_infrastructure_creation(staging):
    calls = []

    def preflight():
        raise RuntimeError("fixture image refused")

    staging.runner.preflight_images = preflight
    staging.runner.stage = lambda name, action: (calls.append(name), action())[1]
    staging.runner.infrastructure = lambda: calls.append("created")
    with pytest.raises(RuntimeError, match="fixture image refused"):
        staging.up()
    assert calls == ["image_preflight"]
    assert staging.started is False


def test_image_preflight_command_needs_no_cloud_or_identity(tmp_path, monkeypatch):
    import staging_suite

    plan = tmp_path / "plan.json"
    plan.write_text('{"kind":"aws-staging-suite","inputs":{}}')
    work = tmp_path / "proofs"
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "staging_suite.py",
            "--plan",
            str(plan),
            "--artifacts",
            str(tmp_path),
            "--work",
            str(work),
            "--workload",
            "r7",
            "--image-preflight",
        ],
    )
    monkeypatch.setattr(staging_suite, "validate", lambda *a, **kw: None)
    monkeypatch.setattr(staging_suite, "unservable", lambda *a: None)
    checked = []
    monkeypatch.setattr(
        staging_suite,
        "StagingRun",
        lambda *a, **kw: __import__("types").SimpleNamespace(
            preflight_images=lambda: checked.append(True),
        ),
    )

    def forbidden(*a, **kw):
        pytest.fail("image preflight must not request identity, claim spending or contact cloud")

    for name in ("Shell", "temporary_aws_session", "auth0_secret", "claim_r7", "register"):
        monkeypatch.setattr(staging_suite, name, forbidden)
    staging_suite.main()
    assert checked == [True]
    assert work.is_dir()


def test_faults_reach_the_right_host_unit_instance_and_database(staging):
    runner = staging.runner
    staging.kill(target.GATEWAY)
    staging.restart(target.GATEWAY)
    staging.kill(target.RELAY)
    kill, start, relay = (c for c in runner.calls if c[0] == "ssm")
    assert kill[1] == "i-gateway-a" and "kill -9" in kill[2] and "stop sema-stage" in kill[2]
    assert start[1] == "i-gateway-a" and "systemctl start sema-stage.service" in start[2]
    assert relay[1] == "i-turn" and "sema-turn.service" in relay[2]
    with pytest.raises(target.Unsupported):
        staging.restart(target.CONTROLLER, extra_env={"SEMA_LOCAL_WORKER_FAULTS": "no-enroll"})
    runner.instances["alloc-1"] = "i-worker"
    staging.kill_worker("alloc-1")
    assert ("aws", "ec2", "terminate-instances", "--instance-ids", "i-worker") in runner.calls
    with pytest.raises(RuntimeError):
        staging.kill_worker("alloc-gone")
    staging.restart_database()
    reboot = next(c for c in runner.calls if c[:3] == ("aws", "rds", "reboot-db-instance"))
    assert "--force-failover" in reboot and "s5-test-db" in reboot


def test_combined_rds_collector_saves_a_verified_transition(tmp_path, monkeypatch):
    base = {
        "DBInstanceIdentifier": "s5-test-db",
        "DBInstanceArn": "arn:aws:rds:us-east-1:111122223333:db:s5-test-db",
        "DbiResourceId": "db-FIXTURE",
        "Engine": "postgres",
        "MultiAZ": True,
        "DBInstanceStatus": "available",
        "AvailabilityZone": "us-east-1a",
        "SecondaryAvailabilityZone": "us-east-1b",
    }
    calls = []
    after = {**base, "AvailabilityZone": "us-east-1b"}

    def aws(*args, **_):
        calls.append(args[1])
        if args[1] == "describe-db-instances":
            return json.dumps({"DBInstances": [base if len(calls) == 1 else after]})
        return json.dumps(
            {
                "Events": [
                    {
                        "SourceIdentifier": "s5-test-db",
                        "SourceArn": base["DBInstanceArn"],
                        "SourceType": "db-instance",
                        "EventCategories": ["failover"],
                        "Message": "Multi-AZ instance failover completed.",
                        "Date": fault["requested_at"],
                    }
                ]
            }
        )

    staging = object.__new__(StagingTarget)
    staging.run_id = "s5-test"
    staging.runner = SimpleNamespace(
        aws=aws,
        plan={"plan28_dispatch": {"schema_version": 1}},
        inputs={"run_id": "s5-test", "account_id": "111122223333", "region": "us-east-1"},
        deadline=time.monotonic() + 30,
    )
    before = staging.database_failover_before()
    now = datetime.now(UTC)
    before["observed_at"] = (now - timedelta(seconds=3)).isoformat()
    fault = {
        "requested_at": (now - timedelta(seconds=2)).isoformat(),
        "available_at": (now - timedelta(seconds=1)).isoformat(),
    }
    path = tmp_path / "rds-failover.json"
    result = staging.database_failover_after(before, fault, path)
    assert result["status"] == "verified"
    assert calls == ["describe-db-instances", "describe-db-instances", "describe-events"]
    assert json.loads(path.read_bytes())["after"]["AvailabilityZone"] == "us-east-1b"


def test_staging_skips_the_faults_aws_runs_for_it(staging, monkeypatch):
    for dependency in ("storage", "registry", "edge"):
        with pytest.raises(target.Unsupported):
            staging.stop_dependency(dependency)
    outcome = {}
    names = ["storage-outage", "registry-outage", "edge-outage", "ec2-timing", "never-enroll"]
    monkeypatch.setattr(staging, "reset_database_statistics", lambda: None)
    workloads.run_suite(staging, names, outcome)
    assert {w["status"] for w in outcome["workloads"].values()} == {"skipped"}
    assert not [c for c in staging.runner.calls if c[0] in ("ssm", "aws")]


def test_clickhouse_outage_stops_and_starts_the_analytics_container(staging):
    # RS-05 (R5): ClickHouse runs as a container on the analytics host; staging can stop it.
    assert target.OUTAGE_ANALYTICS in staging.faults
    staging.stop_dependency("analytics")
    staging.start_dependency("analytics")
    stop, start = (c for c in staging.runner.calls if c[0] == "ssm")
    assert stop[1] == start[1] == "i-analytics"
    assert "docker stop clickhouse" in stop[2]
    assert "docker start clickhouse" in start[2] and "10.0.1.9:8123/ping" in start[2]


def test_watcher_times_each_worker_enrolling_itself_and_never_relays(staging):
    runner = staging.runner
    runner.ledger = [
        {"allocation_id": "alloc-a", "app": "x", "state": "running"},
        {"allocation_id": "alloc-b", "app": "x", "state": "intent"},
    ]
    runner.instances["alloc-a"] = "i-a"
    statuses = iter([{}, {"credential_expires_at": "2026-11-18T01:00:00Z"}])
    original = runner.operator

    def operator(*args):
        if args[:3] == ("call", "GET", "/v1/worker-enrollment/alloc-a/status"):
            runner.calls.append(("operator", *args))
            return json.dumps({"ok": True, "data": next(statuses, {"credential_expires_at": "x"})})
        return original(*args)

    runner.operator = operator
    watcher = WorkerWatcher(staging, poll_s=0.01)
    watcher.start()
    deadline = time.monotonic() + 5
    while not watcher.handled.get("alloc-a", {}).get("enrolled_at"):
        assert time.monotonic() < deadline, watcher.handled
        time.sleep(0.01)
    watcher.stop()
    assert not [c for c in runner.calls if c[:2] == ("operator", "enroll")]
    record = json.loads((staging.dir / "enrollments.json").read_text())[0]
    assert record["instance_id"] == "i-a"
    assert record["seen_at"] <= record["instance_found_at"] <= record["enrolled_at"]
    assert "alloc-b" not in watcher.handled


def test_cloudwatch_summarises_each_series_and_says_when_there_is_none(staging):
    runner = staging.runner
    start = datetime(2026, 11, 18, tzinfo=UTC)

    def aws(*args, **_):
        if args[0] == "elbv2":
            arn = "arn:aws:elasticloadbalancing:us-east-1:1:loadbalancer/app/s5/abc"
            return json.dumps({"TargetGroups": [{"LoadBalancerArns": [arn]}]})
        queries = json.loads(args[args.index("--metric-data-queries") + 1])
        results = [
            {"Label": q["Label"], "Values": [1.0, 3.0] if "rds" in q["Label"] else []}
            for q in queries
        ]
        dimension = next(q for q in queries if q["Label"].startswith("alb"))
        assert dimension["MetricStat"]["Metric"]["Dimensions"][0]["Value"] == "app/s5/abc"
        return json.dumps({"MetricDataResults": results})

    runner.aws = aws
    out = cloudwatch.collect(runner, staging, start, start + timedelta(minutes=10))
    assert out["rds CPUUtilization (Average)"] == {"avg": 2.0, "max": 3.0, "points": 2}
    assert out["ec2 controller CPUCreditBalance (Minimum)"] == "no data points in the window"


@pytest.mark.parametrize(
    "args",
    [
        ["call", "DELETE", "/v1/operator/integrity"],
        ["call", "GET", "/v1/orgs/o/apps"],
        ["call", "GET", "/v1/operator/x;rm -rf /"],
        ["call", "GET", "/v1/operator/$(id)"],
    ],
)
def test_operator_script_refuses_calls_outside_the_operator_api(args):
    done = subprocess.run(
        ["sh", str(ROOT / "infra/staging/operator.sh"), *args],
        capture_output=True,
        text=True,
        env={"SEMA_APP_ADMIN_TOKEN": "x" * 32, "PATH": "/usr/bin:/bin"},
        check=False,
    )
    assert done.returncode == 2, done.stderr


def test_operator_script_passes_an_allowed_call_to_the_local_api():
    # Nothing listens on the API port here, so an allowed call fails in curl, not the checks.
    done = subprocess.run(
        ["sh", str(ROOT / "infra/staging/operator.sh"), "call", "GET", "/v1/operator/integrity"],
        capture_output=True,
        text=True,
        env={"SEMA_APP_ADMIN_TOKEN": "x" * 32, "PATH": "/usr/bin:/bin"},
        check=False,
    )
    assert done.returncode not in (0, 2) and "curl" in done.stderr, done.stderr


def test_operator_script_reuses_exact_completed_preparation(tmp_path, staging, monkeypatch):
    curl = tmp_path / "curl"
    curl.write_text(
        "#!/bin/sh\n"
        "cat >/dev/null\n"
        'case "$*" in *\'"reuse_prepared":true\'*) ;; *) exit 2 ;; esac\n'
        'printf \'%s\\n\' \'{"data":{"id":"existing","revision":"revision",'
        '"artifact_sha256":"artifact","prepared_at":"today"}}\'\n'
    )
    curl.chmod(0o700)
    script = ROOT / "infra/staging/operator.sh"

    def operator(*args):
        return subprocess.check_output(
            ["sh", str(script), *args],
            text=True,
            env={
                "SEMA_APP_ADMIN_TOKEN": "x" * 32,
                "PATH": f"{tmp_path}:{Path(sys.executable).parent}:/usr/bin:/bin",
            },
        )

    monkeypatch.setattr(staging.runner, "operator", operator)
    assert staging.prepare("org", "app", "revision") == {
        "reused": True,
        "revision": "revision",
        "artifact_sha256": "artifact",
        "prepared_at": "today",
    }


def test_a_resumed_run_picks_up_the_workloads_not_yet_complete(tmp_path):
    import staging_suite

    (tmp_path / "result.json").write_text(
        json.dumps(
            {
                "workloads": {
                    "steady-reuse": {"status": "complete"},
                    "rollout": {"status": "failed"},
                    "storage-outage": {"status": "skipped"},
                }
            }
        )
    )
    (tmp_path / "result-resumed-1830.json").write_text(
        json.dumps(
            {
                "workloads": {
                    "rollout": {"status": "complete"},
                    "tenants": {"status": "failed"},
                }
            }
        )
    )
    names = staging_suite.unfinished(tmp_path)
    assert names[0] == "cold-start" and "rollout" not in names and "tenants" in names
    assert "steady-reuse" not in names and names[-1] == "turn-outage"


def test_a_resumed_run_sets_the_earlier_image_proofs_aside(tmp_path):
    import staging_suite

    (tmp_path / "attempt-1").mkdir()
    (tmp_path / "s5-x-websocket-proof.json").write_text("{}")
    staging_suite.set_aside_proofs(tmp_path)
    assert not list(tmp_path.glob("*-proof.json"))
    assert (tmp_path / "attempt-2" / "s5-x-websocket-proof.json").exists()
    staging_suite.set_aside_proofs(tmp_path)
    assert not (tmp_path / "attempt-3").exists()


def test_log_matches_greps_on_the_host_and_quotes_the_text(staging):
    staging.runner.ssm = lambda instance, command, timeout=900: (
        staging.runner.calls.append(("ssm", instance, command))
        or 'msg="controller joined" epoch=3\nnoise\nmsg="controller joined" epoch=4\n'
    )
    lines = staging.log_matches(target.CONTROLLER, "controller joined")
    assert lines == ['msg="controller joined" epoch=3', 'msg="controller joined" epoch=4']
    command = staging.runner.calls[-1][2]
    assert "grep -F -- 'controller joined'" in command and "tail -n 5000" not in command
    staging.log_matches(target.CONTROLLER, "it's; rm -rf /")
    assert "'it'\"'\"'s; rm -rf /'" in staging.runner.calls[-1][2]


class Cloud:
    """The runner's command runner: STS answers as told."""

    def __init__(self, replies):
        self.replies, self.calls = list(replies), []

    def run(self, argv, *, stdin=None, timeout=600):
        self.calls.append(argv)
        reply = self.replies.pop(0) if self.replies else "{}"
        if isinstance(reply, Exception):
            raise reply
        return reply


def test_online_moves_the_operator_rules_before_trying_the_api(staging, monkeypatch):
    import staging_target

    runner = staging.runner
    runner.cloud = Cloud(["{}"])
    runner.tf = lambda *args: runner.calls.append(("tf", *args)) or ""
    staging.operator_cidr = "198.51.100.1/32"
    monkeypatch.setattr(staging_target, "public_address", lambda: "203.0.113.9")
    opened = []

    class Reply:
        def close(self):
            pass

    monkeypatch.setattr(
        staging_target.urllib.request, "urlopen", lambda url, timeout: opened.append(url) or Reply()
    )
    assert staging.online() is None
    applied = next(c for c in runner.calls if c[0] == "tf")
    assert "-var=operator_cidr=203.0.113.9/32" in applied
    assert all(f"-target={rule}" in applied for rule in staging_target.OPERATOR_RULES)
    assert opened == ["https://api.example.test/v1/auth/session"]
    # The move is reported once, with the next workload.
    assert staging.before_workload()["operator_cidr"][0]["to"] == "203.0.113.9/32"
    assert staging.before_workload() == {}
    # Expired credentials and no network are told apart; the API is not tried without AWS.
    runner.cloud = Cloud([RuntimeError("aws sts failed: ExpiredToken")])
    assert staging.online() == "AWS credentials expired"
    runner.cloud = Cloud([RuntimeError("aws sts failed: Could not connect to the endpoint URL")])
    assert staging.online() == "AWS unreachable"
    assert len(opened) == 1


def test_resuming_suspends_only_this_runs_leftover_apps(staging, monkeypatch):
    import staging_target

    monkeypatch.setattr(staging_target, "LEFTOVER_RELEASE_S", 1)
    asked = []
    replies = {
        ("org", "list"): [
            {"id": "org_a", "name": "s5-test"},
            {"id": "org_b", "name": "s5-test-outsider"},
            {"id": "org_x", "name": "someone-else"},
        ],
        ("app", "list", "--org", "org_a"): [{"app": "tenants", "admission_mode": "open"}],
        ("app", "list", "--org", "org_b"): {
            "items": [{"app": "done", "admission_mode": "suspended"}]
        },
    }

    def api(*args, env=None):
        asked.append(args)
        if args[:2] == ("app", "suspend"):
            return {}
        return replies[args]

    monkeypatch.setattr(staging, "api", api)
    ledger = iter([[{"allocation_id": "a1", "state": "running"}], []])
    monkeypatch.setattr(staging, "allocations", lambda: next(ledger, []))
    monkeypatch.setattr(staging_target.time, "sleep", lambda s: None)
    result = staging.release_leftovers()
    assert result == {"suspended": ["org_a/tenants"], "failed": [], "still_live": []}
    assert ("app", "list", "--org", "org_x") not in asked


def test_the_suite_reads_the_auth0_secret_once_from_the_environment(monkeypatch):
    import staging_suite

    asked = []
    monkeypatch.setenv(staging_suite.AUTH0_SECRET, "from-keychain")
    assert staging_suite.auth0_secret(prompt=asked.append) == "from-keychain"
    assert staging_suite.AUTH0_SECRET not in __import__("os").environ and not asked


def test_the_suite_prompts_for_the_auth0_secret_without_the_environment(monkeypatch):
    import staging_suite

    monkeypatch.delenv(staging_suite.AUTH0_SECRET, raising=False)
    assert staging_suite.auth0_secret(prompt=lambda _text: "typed") == "typed"


def test_a_failed_apply_is_still_torn_down_by_the_runner(staging):
    """R3 attempts 1 and 2 (2026-11-21): the apply failed part-way, the target skipped the
    runner's teardown because up() never finished, and reported verified_empty with 141 and
    126 resources still in Terraform state. The runner decides what to remove and verify."""

    def partial_apply():
        staging.runner.apply_started = True
        raise RuntimeError("terraform apply failed: ExpiredToken")

    torn = []
    staging.runner.stage = lambda _name, action: action()
    staging.metrics.check_backend = lambda: None
    staging.runner.infrastructure = partial_apply
    staging.runner.teardown = lambda: torn.append(True) or {"verified_empty": False}
    with pytest.raises(RuntimeError, match="ExpiredToken"):
        staging.up()
    result = staging.down()
    assert torn == [True]
    assert result["verified_empty"] is False


def test_unresponsive_docker_fails_before_provisioning(staging, monkeypatch):
    staging.runner.stage = lambda _name, action: action()
    created = []
    staging.runner.infrastructure = lambda: created.append(True)

    def hung(args, *, timeout, **_kwargs):
        assert args[:2] == ["docker", "version"]
        raise subprocess.TimeoutExpired(args, timeout)

    monkeypatch.setattr(staging_target.subprocess, "run", hung)
    with pytest.raises(RuntimeError, match="Docker version timed out"):
        staging.up()
    assert not created


def test_unresponsive_docker_does_not_report_empty_metrics(staging, monkeypatch):
    def hung(args, *, timeout, **_kwargs):
        raise subprocess.TimeoutExpired(args, timeout)

    monkeypatch.setattr(staging_target.subprocess, "run", hung)
    staging.metrics.stop()
    assert (
        "unverified: staging metrics: Docker ps timed out"
        in staging.metrics.left()["prometheus"][0]
    )


def test_comparison_scrapes_require_each_role_and_no_gap():
    def series(role, points):
        return {"metric": {"component": role}, "values": points}

    good = [(100, "1"), (105, "1"), (110, "1"), (115, "1")]
    expected = {"api", "controller"}
    api = series("api", good)
    cover = staging_target.scrape_coverage
    assert cover([api, series("controller", good)], expected, 102, 113, 8)["api"]["samples"] == 4
    assert cover([api], expected, 102, 113, 8) is None
    assert cover([api, series("controller", good[:1] + good[2:])], expected, 102, 113, 8) is None
    failed = [(100, "1"), (105, "0"), (110, "1"), (115, "1")]
    assert cover([api, series("controller", failed)], expected, 102, 113, 8) is None


def test_observer_resume_is_once_and_before_client_start(tmp_path):
    from staging_suite import claim_observer_resume

    pin = "f" * 64
    plan = {
        "inputs": {"run_id": "s5-test"},
        "plan_sha256": pin,
        "plan28_dispatch": {"phases": [{"workloads": [{"name": "bench-echo"}]}]},
    }
    receipt = {
        "run_id": "s5-test",
        "plan_sha256": pin,
        "status": "interrupted",
        "stages": [{"stage": "role_startup", "ok": True}],
        "teardown": {"kept": True},
    }
    (tmp_path / "result.json").write_text(json.dumps(receipt))
    (tmp_path / "authorization-claim.json").write_text(
        json.dumps({"plan_sha256": pin, "claim": "a"})
    )
    client = tmp_path / "terraform" / "bench-client"
    client.mkdir(parents=True)
    with pytest.raises(ValueError, match="before load-client startup"):
        claim_observer_resume(tmp_path, plan)
    client.rmdir()
    claim_observer_resume(tmp_path, plan)
    with pytest.raises(FileExistsError):
        claim_observer_resume(tmp_path, plan)


def test_rebound_domain_resumes_only_the_previous_interrupted_run(tmp_path):
    from staging_boot import digest
    from staging_suite import claim_observer_resume

    pin = "f" * 64
    plan = {
        "inputs": {"run_id": "s5-test", "terraform": {"region": "eu-north-1"}},
        "plan_sha256": pin,
        "plan28_dispatch": {"phases": [{"workloads": [{"name": "bench-echo"}]}]},
    }
    prior = {
        "run_id": "s5-test",
        "plan_sha256": pin,
        "status": "interrupted",
        "stages": [],
        "teardown": {"kept": True},
    }
    first = tmp_path / "result.json"
    first.write_text(json.dumps({**prior, "stages": [{"stage": "role_startup", "ok": True}]}))
    (tmp_path / "authorization-claim.json").write_text(
        json.dumps({"plan_sha256": pin, "claim": "a"})
    )
    claim_observer_resume(tmp_path, plan)
    previous = tmp_path / "result-resumed-000000.json"
    previous.write_text(json.dumps(prior))
    variables = tmp_path / "terraform/staging/w0.tfvars.json"
    variables.parent.mkdir(parents=True)
    variables.write_text(
        json.dumps(
            {
                "api_hostname": "api.semafore.app",
                "console_hostname": "console.semafore.app",
                "turn_hostname": "turn.semafore.app",
                "public_zone_id": "Z06024132R0KMFOQNJFVG",
                "region": "eu-north-1",
            }
        )
    )
    proof = {
        "status": "verified",
        "parent_plan_sha256": pin,
        "run_id": "s5-test",
        "interrupted_result_sha256": digest(previous),
        "api_origin": "https://api.semafore.app",
        "console_origin": "https://console.semafore.app",
        "worker_origin": "https://api.semafore.app:8443",
        "turn_hostname": "s5-test.turn.semafore.app",
        "working_tfvars_sha256": digest(variables),
    }
    rebound = tmp_path / "domain-rebind.json"
    rebound.write_text(json.dumps({**proof, "worker_origin": "https://old.example:8443"}))
    with pytest.raises(ValueError, match="verified rebind"):
        claim_observer_resume(tmp_path, plan, rebound_domain=True)
    rebound.write_text(json.dumps(proof))
    (tmp_path / "campaign-progress.json").touch()
    with pytest.raises(ValueError, match="before load-client startup"):
        claim_observer_resume(tmp_path, plan, rebound_domain=True)
    (tmp_path / "campaign-progress.json").unlink()
    claim_observer_resume(tmp_path, plan, rebound_domain=True)
    with pytest.raises(FileExistsError):
        claim_observer_resume(tmp_path, plan, rebound_domain=True)


def test_a_fleet_run_offers_placements_and_reads_each_clusters_ledger(tmp_path):
    # R6: with Nebius in the plan the target offers the fleet features; the ledger is read per
    # placement cluster (<run>-<placement>) and each row names its placement.
    runner = Runner(tmp_path)
    runner.inputs["worker_hourly_cost_micros"] = 23000
    runner.inputs["nebius"] = {
        "price_micros": 30000,
        "cap": 2,
        "refusing": {"project": "project-e00x"},
    }
    calls = []

    def operator(*args):
        calls.append(args)
        if args[:2] == ("call", "GET") and args[2].startswith("/v1/operator/allocations?cluster="):
            cluster = args[2].split("=", 1)[1]
            return json.dumps(
                {"ok": True, "data": [{"allocation_id": f"{cluster}-a1", "app": "x"}]}
            )
        if args[2].endswith("/placement-copy"):
            return json.dumps(
                {"ok": True, "data": {"placement": "nebius-cpu", "copy": {"revision_id": "r"}}}
            )
        return json.dumps({"ok": True, "data": {}})

    runner.operator = operator
    staging = StagingTarget(runner)
    assert {target.PLACEMENTS, target.PLACEMENT_COPIES} <= staging.faults
    assert target.REFUSE_PLACEMENT not in staging.faults
    # R6 (2026-11-22): a fleet's worker cap is every placement that can create workers
    # (aws-cpu 2 + nebius-cpu 2), not the AWS peak alone that clamped MC-06's warm pool.
    assert staging.max_workers == 4
    assert set(staging.placements) == {"aws-cpu", "nebius-cpu", "nebius-refusing"}
    assert staging.placements["nebius-refusing"]["refusing"]
    assert staging.copy_placement == "nebius-cpu"
    rows = staging.allocations()
    assert {r["placement"] for r in rows} == {"aws-cpu", "nebius-cpu", "nebius-refusing"}
    assert all(r["allocation_id"].startswith(f"s5-test-{r['placement']}") for r in rows)
    assert staging.placement_copy_of("s5-test-nebius-cpu-a1")["copy"]["revision_id"] == "r"


def test_a_run_without_nebius_keeps_the_single_cluster_ledger(staging):
    assert target.PLACEMENTS not in staging.faults and not staging.placements
    assert staging.max_workers == 3  # no fleet: the AWS peak stays the target's cap


def test_worker_evidence_wiring_r7_failed_run_captures():
    """The suite captures worker evidence for a failed R7 run, before teardown."""
    import staging_suite

    captured = []

    class FakeRunner:
        def capture_worker_evidence(self):
            captured.append(True)

    outcome = {"status": "failed", "workloads": {"gpu-echo": {"status": "failed"}}}
    assert staging_suite.capture_worker_evidence(FakeRunner(), ["gpu-echo"], outcome) is True
    assert captured == [True]


def test_worker_evidence_wiring_skips_cpu_suites_and_complete_runs():
    """CPU-only suites and complete runs capture nothing."""
    import staging_suite

    class FakeRunner:
        def capture_worker_evidence(self):
            raise AssertionError("must not capture")

    failed = {"status": "failed", "workloads": {"steady-reuse": {"status": "failed"}}}
    assert staging_suite.capture_worker_evidence(FakeRunner(), ["steady-reuse"], failed) is False
    complete = {"status": "complete", "workloads": {"gpu-echo": {"status": "complete"}}}
    assert staging_suite.capture_worker_evidence(FakeRunner(), ["gpu-echo"], complete) is False


def test_final_work_captures_evidence_before_teardown_and_survives_capture_failure(monkeypatch):
    """Evidence capture runs first, is shielded with teardown, and never blocks teardown."""
    import staging_suite

    order = []

    def fake_capture(runner, names, outcome):
        order.append("capture")
        raise RuntimeError("capture broke")

    def fake_teardown(*args, **kwargs):
        order.append("teardown")
        return {"verified_empty": True}

    monkeypatch.setattr(staging_suite, "capture_worker_evidence", fake_capture)
    monkeypatch.setattr(staging_suite, "teardown_until_verified", fake_teardown)
    result = staging_suite.final_work(None, None, ["gpu-echo"], {"status": "failed"})
    assert result == {"verified_empty": True}
    assert order == ["capture", "teardown"]


def test_final_work_survives_a_signal_during_capture(monkeypatch):
    """A SIGTERM landing inside the capture is ignored by the shield; teardown still runs."""
    import signal

    import staging_suite

    order = []

    def fake_capture(runner, names, outcome):
        order.append("capture")
        signal.raise_signal(signal.SIGTERM)  # the shield's handler ignores it
        order.append("capture finished")

    def fake_teardown(*args, **kwargs):
        order.append("teardown")
        return {"verified_empty": True}

    monkeypatch.setattr(staging_suite, "capture_worker_evidence", fake_capture)
    monkeypatch.setattr(staging_suite, "teardown_until_verified", fake_teardown)
    result = staging_suite.final_work(None, None, ["gpu-echo"], {"status": "failed"})
    assert result == {"verified_empty": True}
    assert order == ["capture", "capture finished", "teardown"]


def test_final_work_keep_on_failure_captures_and_skips_teardown(monkeypatch):
    """With keep, a failed run captures evidence and stays live: no teardown, kept receipt."""
    from types import SimpleNamespace

    import staging_suite

    order = []

    def fake_capture(runner, names, outcome):
        order.append("capture")

    def fake_teardown(*args, **kwargs):
        order.append("teardown")  # must never run when kept
        return {"verified_empty": True}

    monkeypatch.setattr(staging_suite, "capture_worker_evidence", fake_capture)
    monkeypatch.setattr(staging_suite, "teardown_until_verified", fake_teardown)
    runner = SimpleNamespace(apply_started=True)
    result = staging_suite.final_work(None, runner, ["gpu-echo"], {"status": "failed"}, keep=True)
    assert result["verified_empty"] is False
    assert "kept" in result and "--teardown-only" in result["kept"]
    assert order == ["capture"]
    # An init or plan failure has no cloud stack to retain.
    runner.apply_started = False
    result = staging_suite.final_work(None, runner, ["gpu-echo"], {"status": "failed"}, keep=True)
    assert result == {"verified_empty": True}
    assert order == ["capture", "capture", "teardown"]
    # main() only passes keep for failed/interrupted/offline outcomes; a complete run
    # reaches final_work with keep unset and teardown verifies as usual.
    result = staging_suite.final_work(None, None, ["gpu-echo"], {"status": "complete"})
    assert result == {"verified_empty": True}
    assert order == ["capture", "capture", "teardown", "capture", "teardown"]


@pytest.mark.parametrize("status", ["complete", "partial", "interrupted"])
def test_requested_r7_hold_preserves_staging_on_any_result(monkeypatch, status):
    from types import SimpleNamespace

    import staging_suite

    calls = []
    monkeypatch.setattr(
        staging_suite, "capture_worker_evidence", lambda *_: calls.append("capture")
    )
    monkeypatch.setattr(
        staging_suite, "teardown_until_verified", lambda *_: pytest.fail("staging teardown ran")
    )
    left = {"forwards": [], "prometheus": []}
    staging = SimpleNamespace(stop_observing=lambda: calls.append("stop") or left)
    result = staging_suite.final_work(
        staging,
        SimpleNamespace(apply_started=True),
        staging_suite.R7,
        {"status": status},
        retain=True,
    )
    assert result == {"verified_empty": False, "retained": True, "local_left": left}
    assert calls == ["capture", "stop"]


def _serve_once(reply):
    """A loopback server answering one ClientHello with fixed bytes."""
    import socket
    import threading

    listener = socket.socket()
    listener.bind(("127.0.0.1", 0))
    listener.listen(1)

    def answer():
        try:
            connection, _ = listener.accept()
        except OSError:
            return  # closed before the probe connected
        with connection:
            connection.recv(4096)
            connection.sendall(reply)

    threading.Thread(target=answer, daemon=True).start()
    return listener, listener.getsockname()[1]


PORTAL = (
    b"HTTP/1.1 302 Found\r\nLocation: http://blocked.example/?token=secret\r\n"
    b"Set-Cookie: session=secret\r\n\r\n"
)


@pytest.mark.parametrize(
    "reply, expected",
    [
        (PORTAL, "NOT TLS: b'HTTP/1.1 302 Found'"),
        (b"\x16\x03\x03\x00\x02\x02\x00", "a TLS record (content type 0x16)"),
        (b"\x15\x03\x03\x00\x02\x02\x28", "a TLS record (content type 0x15)"),
        (b"", "closed without answering"),
    ],
)
def test_edge_probe_names_what_answered(monkeypatch, reply, expected):
    import socket

    import staging_target

    listener, port = _serve_once(reply)
    resolve = socket.getaddrinfo

    def fake_resolve(host, p, *rest, **options):
        if host == "api.example.test":
            return [(socket.AF_INET, 1, 6, "", ("127.0.0.1", p))]
        return resolve(host, p, *rest, **options)

    monkeypatch.setattr(staging_target.socket, "getaddrinfo", fake_resolve)
    monkeypatch.setattr(staging_target.urllib.request, "getproxies", lambda: {})
    try:
        text = staging_target.edge_probe(f"https://api.example.test:{port}")
    finally:
        listener.close()
    assert text.startswith(f"api.example.test -> ['127.0.0.1']; 127.0.0.1:{port} answered ")
    assert text.endswith(expected)
    assert "secret" not in text  # portal headers stay out of result.json


@pytest.mark.parametrize("origin", ["", "https://", "https://bad..host", "https://\u2603.test"])
def test_edge_probe_never_raises(origin, monkeypatch):
    import staging_target

    def fail(*_args, **_options):
        raise UnicodeError("label empty or too long")

    monkeypatch.setattr(staging_target.socket, "getaddrinfo", fail)  # no real DNS
    assert isinstance(staging_target.edge_probe(origin, timeout=1), str)


def test_edge_probe_names_a_proxy_it_did_not_use(monkeypatch):
    import staging_target

    def fail(*_args, **_options):
        raise OSError("nodename nor servname provided")

    monkeypatch.setattr(staging_target.socket, "getaddrinfo", fail)
    monkeypatch.setattr(
        staging_target.urllib.request, "getproxies", lambda: {"https": "http://proxy:3128"}
    )
    assert "probe failed: OSError" in staging_target.edge_probe("https://api.example.test")


def test_online_classifies_the_full_error_not_its_tail(staging, monkeypatch):
    """A long message must not lose its [SSL: ...] tag to the 120-character display cut."""
    import ssl
    import urllib.error

    import staging_target

    staging.runner.cloud = Cloud(["{}"])
    monkeypatch.setattr(staging, "ensure_operator_address", lambda: None)
    long_tail = "x" * 300

    def plain_http(url, timeout):
        raise urllib.error.URLError(
            ssl.SSLError(1, f"[SSL: RECORD_LAYER_FAILURE] record layer failure {long_tail}")
        )

    monkeypatch.setattr(staging_target.urllib.request, "urlopen", plain_http)
    monkeypatch.setattr(staging_target, "edge_probe", lambda origin: f"probe of {origin}")
    reason = staging.online()
    assert reason.startswith("API answered in plain text:") and "RECORD_LAYER_FAILURE" in reason
    assert reason.endswith("; edge probe: probe of https://api.example.test")


def test_online_keeps_ordinary_failures_as_unreachable(staging, monkeypatch):
    import urllib.error

    import staging_target

    staging.runner.cloud = Cloud(["{}"])
    monkeypatch.setattr(staging, "ensure_operator_address", lambda: None)

    def no_route(url, timeout):
        raise urllib.error.URLError(OSError(65, "No route to host"))

    monkeypatch.setattr(staging_target.urllib.request, "urlopen", no_route)
    monkeypatch.setattr(staging_target, "edge_probe", lambda origin: pytest.fail("probed"))
    assert staging.online().startswith("API unreachable:")


def test_pressing_enter_does_not_shorten_the_plain_text_window():
    import resilience

    reason = "API answered in plain text: [SSL: RECORD_LAYER_FAILURE] record layer failure"
    checks = iter([reason] * 30 + [None])
    # Every pause returns at once as if Enter was pressed: no abort within 30 checks.
    waited = resilience.wait_until_online(
        lambda: next(checks),
        seconds_left=lambda: 3600,
        log=lambda _l: None,
        pause=lambda _s: "",
    )
    assert waited >= 0


def test_a_kept_stack_rerun_gets_a_fresh_window_never_a_shorter_one(tmp_path, monkeypatch):
    """--attach --keep (user 2026-11-27): iterating on a live stack must not die on the old
    deadline, and the registration moves with it; an earlier deadline never shortens it."""
    from contextlib import nullcontext

    import staging_suite

    monkeypatch.setattr(staging_suite.harness, "locked", lambda _root: nullcontext())
    registry = tmp_path / "state.json"
    old = datetime(2026, 11, 27, 1, 0, tzinfo=UTC)
    row = {"id": "ec2-run-r", "run_id": "r", "deadline": old.isoformat()}
    registry.write_text(json.dumps({"active_resources": [row, {"id": "other"}]}))
    later = old + timedelta(hours=2)
    updated = staging_suite.extend_registration(registry, row, later)
    assert updated["deadline"] == later.isoformat()
    state = json.loads(registry.read_text())
    assert state["active_resources"][0]["deadline"] == later.isoformat()
    assert state["active_resources"][1] == {"id": "other"}
    assert staging_suite.extend_registration(registry, row, old)["deadline"] == later.isoformat()


def test_remote_load_runs_on_the_in_region_client_and_keeps_keys_out_of_ssm(staging, tmp_path):
    """Plan 23 rule 1: the load runs on the client; the keys travel only in a deleted S3 file."""
    (staging.dir / "bench-client.json").write_text(
        json.dumps(
            {
                "instance_id": "i-client",
                "bucket": "run-artifacts",
                "region": "eu-north-1",
                "binary_key": "bench/sema-app",
                "api_hostname": "api.example.test",
                "public_edge_dns": "w0pub-1.eu-north-1.elb.amazonaws.com",
                "raw_ca": "-----BEGIN CERTIFICATE-----\nraw\n-----END CERTIFICATE-----\n",
            }
        )
    )
    workload, report = staging.dir / "proxied-workload.json", staging.dir / "proxied.json"
    workload.write_text("{}")
    uploads, commands, removed = {}, [], []

    def aws(*args, **_kw):
        if args[:2] == ("s3", "cp") and args[-1].startswith("s3://"):
            uploads[args[-1].rsplit("/", 1)[1]] = Path(args[-2]).read_text()
        elif args[:2] == ("s3", "cp"):
            Path(args[-1]).write_text('{"sessions": []}')
        elif args[:2] == ("s3api", "list-object-versions"):
            return json.dumps({"Versions": [{"Key": "k/env", "VersionId": "v1"}]})
        elif args[:2] == ("s3api", "delete-object"):
            removed.append(args[args.index("--version-id") + 1])
        return ""

    staging.runner.aws = aws
    staging.runner.ssm = lambda instance, command, timeout: commands.append((instance, command))
    staging.remote_load(
        workload,
        report,
        env={"SEMA_API_KEY": "key-usage", "SEMA_LOAD_SESSION_KEY": "key-mint"},
        settle="10s",
        timeout=300,
        stop_grace=15,
    )
    instance, command = commands[0]
    assert instance == "i-client"
    assert "./sema-app load --workload workload.json --out report.json --settle 10s" in command
    assert "key-usage" not in command and "key-mint" not in command
    assert "SEMA_API_KEY=key-usage" in uploads["env"] and "api.example.test" in uploads["env"]
    assert "s3 rm" in command and "/env" in command  # the client deletes the keys on read
    assert report.read_text() == '{"sessions": []}' and removed == ["v1"]
    # Inside the VPC the API name must reach the PUBLIC edge, not the private zone's balancer.
    assert "getent ahostsv4 w0pub-1.eu-north-1.elb.amazonaws.com" in command
    assert '$ip api.example.test" >> /etc/hosts' in command
    assert "sed -i '/ api\\.example\\.test$/d' /etc/hosts" in command
    assert "curl -sS -o /dev/null -m 10 https://api.example.test/v1/auth/session" in command
    # The direct arm verifies the raw container's wss certificate through SEMA_CA_BUNDLE.
    assert "BEGIN CERTIFICATE" in uploads["raw-ca.pem"]
    assert "export SEMA_CA_BUNDLE=$PWD/raw-ca.pem" in command
    assert not list(staging.dir.glob(".*client-env"))  # the local keys file is gone too


def test_without_a_client_remote_load_refuses(staging, tmp_path):
    with pytest.raises(RuntimeError, match="no in-region load client"):
        staging.remote_load(
            tmp_path / "w.json", tmp_path / "r.json", env={}, settle="1s", timeout=1, stop_grace=1
        )
