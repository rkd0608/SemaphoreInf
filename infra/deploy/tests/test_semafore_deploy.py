"""The release rollout command installs the current role script and the new agent hash."""

import hashlib
import importlib.util
import sys
from pathlib import Path

SPEC = importlib.util.spec_from_file_location(
    "semafore_deploy", Path(__file__).resolve().parents[1] / "semafore_deploy.py")
deploy = importlib.util.module_from_spec(SPEC)
sys.modules["semafore_deploy"] = deploy
SPEC.loader.exec_module(deploy)


def test_roll_command_installs_role_script_then_reruns_bootstrap():
    command = deploy.roll_command("relay", "b" * 64)
    script = (deploy.ROOT / "infra/staging/turn-bootstrap.sh").read_text().rstrip("\n")
    assert script in command
    assert command.index("cat >/opt/semaphore-boot/bootstrap.sh") < command.index("AGENT_SHA256=" + "b" * 64)
    assert command.rstrip().endswith("systemctl start sema-bootstrap.service")


def test_roll_command_uses_service_script_for_service_roles():
    script = (deploy.ROOT / "infra/staging/service-bootstrap.sh").read_text().rstrip("\n")
    for name in ("api", "controller", "gateway-a"):
        assert script in deploy.roll_command(name, "c" * 64)


# -- operator log lookup -----------------------------------------------------------------------

import json as _json

import pytest


def test_lookup_pattern_accepts_only_known_id_shapes():
    request = "req_" + "A" * 26
    job = "imp_" + "a" * 64
    assert deploy.lookup_filter_pattern(request) == f'"{request}"'
    assert deploy.lookup_filter_pattern(job) == f'"{job}"'
    for bad in ('req_" ?ERROR', "imp_short", "", "req_" + "a" * 26, "x" * 300, 'bld_abc" "x'):
        with pytest.raises(SystemExit):
            deploy.lookup_filter_pattern(bad)


def test_service_log_group_names_match_terraform():
    assert deploy.service_log_group("prod", "api") == "/semaphore/staging/prod/api"
    terraform = (deploy.ROOT / "infra/terraform/staging/observability.tf").read_text()
    assert 'name              = "/semaphore/staging/${var.run_id}/${each.key}"' in terraform
    assert set(deploy.LOGGED_ROLES) == {"api", "controller", "gateway"}


def test_find_log_lines_merges_roles_in_time_order_and_pages():
    job = "imp_" + "b" * 64
    calls = []

    def fake_aws(*args, **_kwargs):
        calls.append(args)
        group = args[args.index("--log-group-name") + 1]
        assert args[args.index("--filter-pattern") + 1] == f'"{job}"'
        assert int(args[args.index("--start-time") + 1]) == 1_000
        role = group.rsplit("/", 1)[1]
        if role == "api":
            if "--next-token" not in args:
                return _json.dumps({"events": [{"timestamp": 3_000, "logStreamName": "api-i-1",
                                                 "message": '{"msg":"public artifact import failed","job_id":"%s"}' % job}],
                                    "nextToken": "t1"})
            return _json.dumps({"events": [{"timestamp": 1_500, "logStreamName": "api-i-1", "message": "earlier"}]})
        if role == "gateway":
            raise RuntimeError("aws logs failed: ResourceNotFoundException")
        return _json.dumps({"events": [{"timestamp": 2_000, "logStreamName": "controller-i-2", "message": "mid"}]})

    lines, missing = deploy.find_log_lines(fake_aws, "prod", job, start_ms=1_000, roles=deploy.LOGGED_ROLES)
    assert [(line["role"], line["timestamp"]) for line in lines] == [("api", 1_500), ("controller", 2_000), ("api", 3_000)]
    assert missing == ["gateway"]
    assert sum(1 for c in calls if "/semaphore/staging/prod/api" in c) == 2


def test_find_log_lines_reports_credential_errors_instead_of_hiding_them():
    def denied(*_args, **_kwargs):
        raise RuntimeError("aws logs failed: An error occurred (ExpiredTokenException)")

    with pytest.raises(RuntimeError, match="ExpiredToken"):
        deploy.find_log_lines(denied, "stage", "req_" + "B" * 26, start_ms=0, roles=("api",))


def test_format_log_line_shows_time_role_stream_and_message():
    line = {"timestamp": 0, "role": "api", "stream": "api-i-1", "message": "hello\n"}
    assert deploy.format_log_line(line) == "1970-01-01T00:00:00.000Z api api-i-1 hello"


def test_logs_subcommand_is_registered():
    parser = deploy.build_parser()
    args = parser.parse_args(["logs", "--env", "prod", "--id", "req_" + "C" * 26, "--since", "6h"])
    assert args.func is deploy.cmd_logs and args.since == "6h" and args.roles == "api,controller,gateway"


# -- fleet catalog on release (ADR-150 worker boot disk) -----------------------------------------

class FakeBucketEnv:
    """An environment whose bootstrap bucket and runtime parameters live in memory."""

    def __init__(self, files, parameters):
        self.outputs = {"artifact_bucket": "bucket"}
        self.files, self.parameters = files, parameters

    def aws(self, service, verb, *args, **_kwargs):
        assert (service, verb) == ("s3", "cp")
        source, target = args[-2], args[-1]
        if source.startswith("s3://"):
            Path(target).write_text(self.files[source.rsplit("/", 1)[1]])
        else:
            self.files[target.rsplit("/", 1)[1]] = Path(source).read_text()
        return ""

    def parameter(self, name):
        return self.parameters.get(name)

    def put_parameter(self, name, value):
        self.parameters[name] = value


def test_release_applies_the_gpu_worker_boot_disk_to_an_existing_catalog():
    gpu = {"preset": deploy.NEBIUS["preset"], "disk_gib": 120, "agent_sha256": "a" * 64}
    other = {"preset": "8gpu-128vcpu-1600gb", "disk_gib": 200, "agent_sha256": "a" * 64}
    catalog = {"profiles": [{"provider": "nebius", "config": dict(gpu)},
                            {"provider": "nebius", "config": dict(other)},
                            {"provider": "aws-cpu", "config": {"agent_sha256": "a" * 64}}]}
    env = FakeBucketEnv(
        {"providers.json": _json.dumps(catalog), "nebius-profile.json": _json.dumps(gpu)},
        {"api-runtime": _json.dumps({"fleet": {}}), "controller-runtime": _json.dumps({"fleet": {}})})

    class Release:
        agent_sha256, agent_url = "b" * 64, "https://get.example.test/agent"

    deploy.update_fleet_catalog(env, Release())
    profiles = [p["config"] for p in _json.loads(env.files["providers.json"])["profiles"]]
    assert profiles[0]["disk_gib"] == deploy.NEBIUS["disk_gib"]
    assert profiles[0]["disk_type"] == deploy.NEBIUS["disk_type"] == "network_ssd_non_replicated"
    assert profiles[1]["disk_gib"] == 200 and "disk_type" not in profiles[1]
    assert all(p["agent_sha256"] == "b" * 64 for p in profiles)
    verifier = _json.loads(env.files["nebius-profile.json"])
    assert (verifier["disk_gib"], verifier["disk_type"]) == (465, "network_ssd_non_replicated")
    assert deploy.NEBIUS["disk_gib"] % 93 == 0


def test_a_binary_without_disk_type_gets_a_catalog_without_it():
    # A rollback to a release that predates ADR-150: its strict catalog decoder refuses
    # unknown fields, so disk_type is set aside and the size, which it reads, stays.
    gpu = {"preset": deploy.NEBIUS["preset"], "disk_gib": 465, "disk_type": "network_ssd_non_replicated",
           "agent_sha256": "a" * 64}
    env = FakeBucketEnv(
        {"providers.json": _json.dumps({"profiles": [{"provider": "nebius", "config": dict(gpu)}]}),
         "nebius-profile.json": _json.dumps(gpu)},
        {"api-runtime": _json.dumps({"fleet": {}}), "controller-runtime": _json.dumps({"fleet": {}})})

    class Release:
        agent_sha256, agent_url = "c" * 64, "https://get.example.test/old-agent"

    deploy.update_fleet_catalog(env, Release(), features=())
    profile = _json.loads(env.files["providers.json"])["profiles"][0]["config"]
    verifier = _json.loads(env.files["nebius-profile.json"])
    for config in (profile, verifier):
        assert "disk_type" not in config and config["disk_gib"] == 465 and config["agent_sha256"] == "c" * 64
    pinned = _json.loads(env.parameters["api-runtime"])["fleet"]
    assert pinned["nebius_profile_sha256"] == hashlib.sha256(env.files["nebius-profile.json"].encode()).hexdigest()
