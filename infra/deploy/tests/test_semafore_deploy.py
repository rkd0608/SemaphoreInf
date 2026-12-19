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
        self.run_id = "test"
        self.outputs = {"artifact_bucket": "bucket"}
        self.files, self.parameters = files, parameters

    def aws(self, service, verb, *args, **kwargs):
        assert (service, verb) == ("s3", "cp")
        source, target = args[-2], args[-1]
        if source.startswith("s3://"):
            name = source.rsplit("/", 1)[1]
            if name not in self.files:
                raise RuntimeError(f"An error occurred (404) when calling HeadObject: Not Found ({name})")
            if target == "-":
                return self.files[name]
            Path(target).write_text(self.files[name])
        elif source == "-":
            self.files[target.rsplit("/", 1)[1]] = kwargs["stdin"].decode()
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


# -- GPU worker images and catalog CUDA facts (ADR-148) -----------------------------------------

import json as _json

import pytest
import worker_images

R575 = "fb85f3d4b8757346d7168440c9aebb49b77711368ee1c3324bc89d769ae0de8b"
R595 = "d33a0aab91cac2d421a658bfce58240bc4ad1ce21befae8799507893b3029309"


def h100(sha=R575, image="computeimage-e00q00k3ynmtj8rs8k"):
    return {"gpu": {"type": "H100", "count": 1}, "gpu_profile_sha256": sha, "image_id": image,
            "agent_sha256": "a" * 64, "agent_url": "https://old"}


def fleet(cuda=None):
    profile = {"name": "nebius-h100", "provider": "nebius", "config": h100()}
    if cuda:
        profile["cuda"] = cuda
    return {"profiles": [profile]}


def baked_images():
    images = worker_images.load_images()
    images["h100-r595"] = dict(images["h100-r595"], image_id="computeimage-e00new595img", status="baked")
    return images


def test_pin_fleet_checks_declared_facts_and_derives_missing_ones():
    # A Nebius GPU profile without a fact gets its pinned driver's, so the ADR-145 preflight
    # stays on (main ad0e7b3); a driver this checkout does not hold falls back to the current
    # worker image's NEBIUS_DRIVER_CUDA_MAX.
    catalog, nebius, saved = deploy.pin_fleet(fleet(), h100(), "b" * 64, "https://new",
                                              features=deploy.CATALOG_FEATURES, saved_cuda={})
    assert catalog["profiles"][0]["cuda"] == {"driver_max": "12.9"} and saved == {}
    unknown, _, _ = deploy.pin_fleet({"profiles": [{"name": "n", "provider": "nebius", "config": h100(sha="0" * 64)}]},
                                     h100(), "b" * 64, "u", features=deploy.CATALOG_FEATURES, saved_cuda={})
    assert unknown["profiles"][0]["cuda"] == {"driver_max": deploy.NEBIUS_DRIVER_CUDA_MAX}
    cpu, _, _ = deploy.pin_fleet({"profiles": [{"name": "c", "provider": "aws-cpu", "config": {"agent_sha256": "a" * 64}}]},
                                 h100(), "b" * 64, "u", features=deploy.CATALOG_FEATURES, saved_cuda={})
    assert "cuda" not in cpu["profiles"][0]
    assert catalog["profiles"][0]["config"]["agent_sha256"] == "b" * 64 and nebius["agent_url"] == "https://new"
    catalog, _, _ = deploy.pin_fleet(fleet({"driver_max": "12.9"}), h100(), "b" * 64, "u",
                                     features=deploy.CATALOG_FEATURES, saved_cuda={})
    assert catalog["profiles"][0]["cuda"] == {"driver_max": "12.9"}
    with pytest.raises(worker_images.WorkerImageMismatch):
        deploy.pin_fleet(fleet({"driver_max": "13.2"}), h100(), "b" * 64, "u",
                         features=deploy.CATALOG_FEATURES, saved_cuda={})


def test_rollback_to_an_older_binary_sets_facts_aside_and_the_next_release_restores_them():
    catalog, _, saved = deploy.pin_fleet(fleet({"driver_max": "12.9"}), h100(), "c" * 64, "u",
                                         features=("disk_type",), saved_cuda={})
    assert "cuda" not in catalog["profiles"][0]
    assert saved == {"nebius-h100": {"driver_max": "12.9"}}
    restored, _, left = deploy.pin_fleet(catalog, h100(), "d" * 64, "u",
                                         features=deploy.CATALOG_FEATURES, saved_cuda=saved)
    assert restored["profiles"][0]["cuda"] == {"driver_max": "12.9"} and left == {}


def test_switch_worker_image_moves_image_profile_and_cuda_together_and_back():
    images = baked_images()
    catalog, nebius, summary = deploy.switch_worker_image(fleet({"driver_max": "12.9"}), h100(),
                                                                   "nebius-h100", "h100-r595", images)
    config = catalog["profiles"][0]["config"]
    assert config["image_id"] == "computeimage-e00new595img" and config["gpu_profile_sha256"] == R595
    assert catalog["profiles"][0]["cuda"] == {"driver_max": "13.2"}
    assert nebius == config and summary["nebius_profile_file"] == "updated"
    assert config["agent_sha256"] == "a" * 64  # nothing else moves
    back, nebius_back, _ = deploy.switch_worker_image(catalog, nebius, "nebius-h100", "h100-r575", images)
    assert back == fleet({"driver_max": "12.9"}) and nebius_back == h100()


def test_switch_worker_image_refuses_unbaked_unknown_or_ambiguous_targets():
    with pytest.raises(worker_images.WorkerImageMismatch, match="pending_bake"):
        deploy.switch_worker_image(fleet(), h100(), "nebius-h100", "h100-r595")
    with pytest.raises(SystemExit):
        deploy.switch_worker_image(fleet(), h100(), "nebius-l40s", "h100-r575", baked_images())
    forward = fleet({"driver_max": "12.9", "forward_compatible_major": 13})
    with pytest.raises(SystemExit, match="forward-compatible"):
        deploy.switch_worker_image(forward, h100(), "nebius-h100", "h100-r595", baked_images())


def test_fleet_image_subcommand_is_registered_and_dry_run_by_default():
    args = deploy.build_parser().parse_args(
        ["fleet-image", "--env", "stage", "--placement", "nebius-h100", "--image", "h100-r595"])
    assert args.func is deploy.cmd_fleet_image and not args.apply
    _json.dumps(vars(args), default=str)


def test_fleet_image_record_keeps_the_release_features_and_other_placements():
    live = {"version": "v1", "agent_sha256": "a" * 64, "deployed_at": "t",
            "catalog_features": [], "worker_image": {"nebius-h100": "h100-r595", "nebius-l40s": "l40s"}}
    extra = deploy.fleet_image_record(live, "nebius-h100", "h100-r575")
    assert extra["catalog_features"] == [] and "version" not in extra
    assert extra["worker_image"] == {"nebius-h100": "h100-r575", "nebius-l40s": "l40s"}
    # A second switch merges instead of passing worker_image twice.
    again = deploy.fleet_image_record({**live, **extra}, "nebius-h100", "h100-r595")
    assert again["worker_image"]["nebius-h100"] == "h100-r595"
    # An old record without features gets none: the gate then refuses a cuda catalog.
    assert deploy.fleet_image_record({"version": "v0"}, "p", "i")["catalog_features"] == []


def test_rollback_records_the_previous_release_features(monkeypatch):
    written = {}
    monkeypatch.setattr(deploy.release_gate, "write_json", lambda env, key, body: written.update(body))
    env = type("E", (), {"config": type("C", (), {"name": "stage"})()})()
    release = deploy.Release(Path("/x"), "v-old", "b" * 64, "")
    deploy.record(env, release, catalog_features=[])
    assert written["catalog_features"] == []
    deploy.record(env, release)
    assert written["catalog_features"] == ["disk_type", "cuda", "prepared_runtime"]


def test_cpu_runtime_image_and_agent_are_independent():
    config = {"image": "stock", "agent_url": "https://example.test/agent", "agent_sha256": "a" * 64}
    catalog = fleet()
    other = _json.dumps(catalog["profiles"])
    catalog["profiles"].append({"name": "aws-cpu", "provider": "ec2", "config": config})
    deploy.pin_cpu_runtime(catalog, "private", "stock", deploy.CATALOG_FEATURES)
    assert config["prepared_runtime"] and config["image"] == "private"
    assert config["agent_sha256"] == "a" * 64
    deploy.pin_cpu_runtime(catalog, "private", "stock", ("cuda",))
    assert "prepared_runtime" not in config and config["image"] == "stock"
    assert _json.dumps(catalog["profiles"][:-1]) == other


def test_cpu_release_aligns_enrollment_image_on_upgrade_and_rollback():
    catalog = {"profiles": [{"name": "aws-cpu", "provider": "ec2",
                             "config": {"agent_sha256": "a" * 64, "image": "stock"}}]}
    settings = {"fleet": {}, "environment": {"SEMA_WORKER_EC2_AMI": "stock"}}
    env = FakeBucketEnv(
        {"providers.json": _json.dumps(catalog), "nebius-profile.json": _json.dumps(h100())},
        {key: _json.dumps(settings) for key in ["api-runtime", "controller-runtime"]})
    env.run_id, env.worker_image = "stage", "stock"

    class Release:
        agent_sha256, agent_url = "b" * 64, "https://get.example.test/agent"

    for features, expected in [(deploy.CATALOG_FEATURES, deploy.CPU_RUNTIME_IMAGES["stage"]), ((), "stock")]:
        deploy.update_fleet_catalog(env, Release(), features=features)
        assert _json.loads(env.files["providers.json"])["profiles"][0]["config"]["image"] == expected
        for raw in env.parameters.values():
            assert _json.loads(raw)["environment"]["SEMA_WORKER_EC2_AMI"] == expected
