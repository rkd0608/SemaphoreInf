"""Hosted CPU run orchestrator on a simulated cloud: ordering, failures, teardown and secrets."""

import hashlib
import json
import time

import pytest

from infra.validation import ec2_run
from infra.validation.ec2_run_simulated import SimulatedCloud

SECRET = "oidc-client-secret-sentinel-value"


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


@pytest.fixture
def plan(tmp_path, monkeypatch):
    monkeypatch.setenv("SEMA_OIDC_CLIENT_SECRET", SECRET)
    binary = tmp_path / "sema-app-linux-amd64"
    binary.write_bytes(b"agent")
    sources = {
        name: sha(ec2_run.ROOT / name)
        for name in (*ec2_run.CONTROL_SCRIPTS, ec2_run.WORKER_AMI_SCRIPT)
    }
    value = {
        "kind": "ec2-cpu-prepared-worker",
        "no_retries": True,
        "agent_sha256": sha(binary),
        "sources": sources,
        "inputs": {
            "region": "us-east-1",
            "run_id": "cpu-run-1",
            "api_domain": "api.run.example.com",
            "public_zone_id": "Z0123456789ABCDEFGHIJ",
            "operator_cidr": "203.0.113.7/32",
            "oidc_issuer": "https://accounts.example.com",
            "oidc_client_id": "client-123",
        },
        "images": {
            "postgres_image": "postgres@sha256:" + "1" * 64,
            "proxy_image": "caddy@sha256:" + "2" * 64,
            "worker_base_ami": "ami-0123456789abcdef0",
        },
        "app_port": 18080,
        "release": {"organization": "org_1", "app": "echo", "revision": "rev_1"},
        "release_commands": [
            ["sema-app", "app", "deploy", "--org", "org_1", "--spec", "apps/examples/echo.json"]
        ],
        "session_commands": [["sema-app", "session", "grant", "--org", "org_1", "--app", "echo"]],
        "budget": {"prior_reserved_usd": 254.309999, "envelope_usd": 5.0},
        "max_wall_clock_s": 4 * 3600,
    }
    value["plan_sha256"] = ec2_run.plan_digest(value)
    return value, binary


def run(plan, binary, **cloud):
    simulated = SimulatedCloud(plan, **cloud)
    report = ec2_run.Run(plan, binary, simulated, sign_in=lambda origin: None, poll_s=0).execute()
    return report, simulated


def test_dry_run_passes_every_stage_and_tears_down_verified(plan):
    value, binary = plan
    ec2_run.validate(value, binary)
    report, cloud = run(value, binary)
    assert report["status"] == "pass", report["failure"]
    assert [s["stage"] for s in report["stages"]] == [
        "infrastructure",
        "upload",
        "ami",
        "control_plane",
        "release",
        "worker",
        "enroll",
        "session",
        "egress",
    ]
    assert report["teardown"]["verified_empty"] and not report["cleanup_uncertain"]
    # ADR-091: the worker enrolls itself; the run only waits for it and never relays.
    commands = [
        json.loads(argv[argv.index("--parameters") + 1])["commands"][0]
        for argv in cloud.calls
        if "send-command" in argv
    ]
    assert not any("relay" in command for command in commands)
    assert any("control-admin.sh status" in command for command in commands)
    assert (
        not cloud.images
        and not cloud.snapshots
        and not cloud.parameter
        and not cloud.infrastructure
    )
    assert all(i["state"] == "terminated" for i in cloud.instances.values())
    # The one user secret travels only on stdin, never in any argv.
    assert all(SECRET not in arg for argv in cloud.calls for arg in argv)
    assert any(SECRET.encode() in payload for payload in cloud.stdins)
    # Infrastructure precedes every other create; teardown destroys it last.
    first = next(
        i for i, argv in enumerate(cloud.calls) if argv[:1] == ["terraform"] and "apply" in argv
    )
    assert all(argv[0] == "terraform" for argv in cloud.calls[:first])
    destroy = max(i for i, argv in enumerate(cloud.calls) if "destroy" in argv)
    assert any(
        argv[1:2] == ["--region"] and "resourcegroupstaggingapi" in argv
        for argv in cloud.calls[destroy:]
    )


@pytest.mark.parametrize(
    "fail_at",
    [
        "apply",
        "put-parameter",
        "create-image",
        "control-boot.sh",
        "control-admin.sh prepare",
        "control-admin.sh status",
        "session grant",
        "docker exec",
    ],
)
def test_any_stage_failure_stops_reports_and_still_tears_down(plan, fail_at):
    value, binary = plan
    report, cloud = run(value, binary, fail_at=fail_at)
    assert report["status"] == "fail" and fail_at in report["failure"]
    assert report["teardown"]["verified_empty"], report["teardown"]
    assert not cloud.images and not cloud.parameter and not cloud.infrastructure


def test_reaching_a_denied_path_or_a_second_worker_fails(plan):
    value, binary = plan
    report, _ = run(value, binary, egress_reached=["169.254.169.254"])
    assert report["status"] == "fail" and "denied paths" in report["failure"]
    report, cloud = run(value, binary, extra_workers=1)
    assert report["status"] == "fail" and "more than one worker" in report["failure"]
    assert all(i["state"] == "terminated" for i in cloud.instances.values())


def test_leftover_tagged_resources_mark_cleanup_uncertain(plan):
    value, binary = plan
    report, _ = run(value, binary, leak_after_teardown=True)
    assert report["cleanup_uncertain"] and not report["teardown"]["verified_empty"]


def test_detached_worker_child_is_deleted_before_verified_teardown(plan):
    value, binary = plan
    report, cloud = run(value, binary, leak_worker_child="available")
    assert report["teardown"]["verified_empty"] and not report["cleanup_uncertain"]
    assert cloud.children == {}
    assert any("delete-volume" in call for call in cloud.calls)


def test_stuck_worker_child_marks_cleanup_uncertain(plan):
    value, binary = plan
    report, _ = run(value, binary, leak_worker_child="in-use")
    assert report["cleanup_uncertain"] and not report["teardown"]["verified_empty"]
    assert [c["kind"] for c in report["teardown"]["listings"]["worker_children"]] == ["volume"]


def test_wall_clock_limit_stops_the_run_and_tears_down(plan):
    value, binary = plan
    cloud = SimulatedCloud(value)
    attempt = ec2_run.Run(value, binary, cloud, sign_in=lambda origin: None, poll_s=0)
    attempt.deadline = time.monotonic() - 1
    report = attempt.execute()
    assert report["status"] == "fail" and "max_wall_clock_exceeded" in report["failure"]
    assert report["teardown"]["verified_empty"]


@pytest.mark.parametrize(
    "edit,error",
    [
        (lambda p: p["inputs"].update(run_id="Bad_Run"), "invalid_run_id"),
        (lambda p: p["images"].update(proxy_image="caddy:latest"), "unpinned_image"),
        (lambda p: p["release_commands"].append(["aws", "s3", "rm"]), "safe_sema_app_argv"),
        (
            lambda p: p["release_commands"].append(["sema-app", "--key", "sk_live"]),
            "must_not_carry_secrets",
        ),
        (lambda p: p["inputs"].update(api_domain="api.example.com; rm -rf /"), "invalid_input"),
        (lambda p: p["budget"].update(envelope_usd=500), "bounded_envelope"),
    ],
)
def test_plan_drift_is_refused_before_anything_runs(plan, edit, error):
    value, binary = plan
    edit(value)
    value["plan_sha256"] = ec2_run.plan_digest(value)
    with pytest.raises(ValueError, match=error):
        ec2_run.validate(value, binary)


def test_digest_binary_and_source_drift_are_refused(plan, tmp_path):
    value, binary = plan
    with pytest.raises(ValueError, match="plan_digest_mismatch"):
        ec2_run.validate({**value, "app_port": 1}, binary)
    other = tmp_path / "other"
    other.write_bytes(b"different agent")
    with pytest.raises(ValueError, match="agent_binary_digest_mismatch"):
        ec2_run.validate(value, other)
    drifted = json.loads(json.dumps(value))
    drifted["sources"][ec2_run.WORKER_AMI_SCRIPT] = "0" * 64
    drifted["plan_sha256"] = ec2_run.plan_digest(drifted)
    with pytest.raises(ValueError, match="source_digest_mismatch"):
        ec2_run.validate(drifted, binary)


def test_claim_is_single_use_and_plan_pinned(plan, tmp_path):
    value, _ = plan
    key = "campaign_ec2_cpu_worker_authorization"
    ledger = tmp_path / "ledger.json"
    ledger.write_text(
        json.dumps(
            {
                "entries": [{"reserved_usd": 254.309999}],
                "approved_compute_allowance_usd": 259.309999,
                key: {
                    "plan_sha256": value["plan_sha256"],
                    "maximum_attempts": 1,
                    "no_retries": True,
                    "user_instruction": "approve the frozen hosted CPU run",
                    "additional_reserved_compute_cap_usd": 5.0,
                },
            }
        )
    )
    with pytest.raises(ValueError):
        ec2_run.claim(ledger, "campaign_other_authorization", value, 259.309999)
    identity = ec2_run.claim(ledger, key, value, 259.309999)
    state = json.loads(ledger.read_text())
    assert state[key]["claimed_by"] == identity and state["entries"][-1]["reserved_usd"] == 5.0
    with pytest.raises(ValueError):
        ec2_run.claim(ledger, key, value, 259.309999)


def test_registration_precedes_creation_and_clears_only_when_resolved(plan, tmp_path):
    value, _ = plan
    registry = tmp_path / "state.json"
    registry.write_text(json.dumps({"active_resources": [], "safe_to_handoff": True}))
    ec2_run.register(registry, value, "owner-1")
    state = json.loads(registry.read_text())
    assert (
        not state["safe_to_handoff"] and state["active_resources"][0]["id"] == "ec2-run-cpu-run-1"
    )
    assert "semaphore:cluster=cpu-run-1" in state["active_resources"][0]["cleanup"]
    ec2_run.register(registry, value, "owner-1", resolved=True)
    assert json.loads(registry.read_text()) == {"active_resources": [], "safe_to_handoff": True}


def test_teardown_queries_include_fleet_cluster_suffixes(plan):
    value, binary = plan
    report, cloud = run(value, binary, leak_worker_child="available")
    expected = "Name=tag:semaphore:cluster,Values=cpu-run-1,cpu-run-1-*"
    child_reads = [
        call
        for call in cloud.calls
        if "describe-volumes" in call or "describe-network-interfaces" in call
    ]
    assert child_reads and all(expected in call for call in child_reads)
    assert any("describe-instances" in call and expected in call for call in cloud.calls)
    assert report["teardown"]["verified_empty"] and cloud.children == {}


def test_a_long_ssm_command_gets_its_full_execution_timeout(monkeypatch):
    """M0 pl-12-soak: AWS-RunShellScript stops the shell at 3600 s unless executionTimeout says otherwise."""
    import ec2_run

    sent = {}

    class Runner:
        poll_s = 0
        deadline = float("inf")
        check_clock = ec2_run.Ec2Run.check_clock if hasattr(ec2_run, "Ec2Run") else (lambda self: None)

        def aws(self, *args, timeout=None):
            if "send-command" in args:
                sent["parameters"] = json.loads(args[args.index("--parameters") + 1])
                return json.dumps({"Command": {"CommandId": "c-1"}})
            return json.dumps({"Status": "Success", "StandardOutputContent": "ok"})

    runner = Runner()
    runner.check_clock = lambda: None
    owner = next(v for v in vars(ec2_run).values() if isinstance(v, type) and "ssm" in vars(v))
    assert owner.ssm(runner, "i-1", "true", timeout=7500) == "ok"
    assert sent["parameters"]["executionTimeout"] == ["7500"]
    owner.ssm(runner, "i-1", "true", timeout=60)
    assert sent["parameters"]["executionTimeout"] == ["3600"]
