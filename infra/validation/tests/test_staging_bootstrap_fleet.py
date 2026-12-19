"""The host bootstrap's fleet mode, run for real against fake inputs (R6).

infra/staging/service-bootstrap.sh embeds a Python step that turns the role's runtime settings
into the service's environment, credential files and systemd unit. This test extracts that step
and runs it in a temporary directory, so the fleet decisions (catalog digests, Nebius
credentials as systemd credentials, the fleet controller command) are checked before any host.
"""

import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
SCRIPT = ROOT / "infra/staging/service-bootstrap.sh"
CATALOG = ROOT / "infra/validation/testdata/staging-fleet-catalog.json"


def embedded_step():
    text = SCRIPT.read_text()
    return re.search(r"python3 - \"\$scratch\" \"\$role\" <<'PY'\n(.*?)\nPY\n", text, re.S).group(1)


WORKER = {
    "SEMA_WORKER_EC2_REGION": "us-east-1",
    "SEMA_WORKER_EC2_ACCOUNT": "1",
    "SEMA_WORKER_EC2_AMI": "ami-1",
    "SEMA_WORKER_EC2_ZONE": "us-east-1a",
    "SEMA_WORKER_EC2_TYPE": "t2.small",
    "SEMA_WORKER_EC2_SUBNET": "subnet-1",
    "SEMA_WORKER_EC2_VPC": "vpc-1",
    "SEMA_WORKER_EC2_INSTANCE_PROFILE": "arn:aws:iam::1:instance-profile/w",
    "SEMA_WORKER_EC2_SECURITY_GROUP": "sg-1",
    "SEMA_EC2_INGRESS_PORT": "18443",
    "SEMA_EC2_ICE_UDP_PORT": "40000",
}
CLICKHOUSE = {"SEMA_CLICKHOUSE_USER": "sema", "SEMA_CLICKHOUSE_PASSWORD": "c" * 64}
CONTROLLER = {
    **WORKER,
    **CLICKHOUSE,
    "SEMA_EC2_CONTROL_URL": "https://api.example.test",
    "SEMA_EC2_AGENT_PATH": "/opt/semaphore/sema-app",
    "SEMA_EC2_AGENT_SHA256": "a" * 64,
    "SEMA_EC2_APP_PORT": "18080",
    "SEMA_EC2_DETAILED_MONITORING": "1",
}
API = {
    **WORKER,
    **CLICKHOUSE,
    "SEMA_APP_ADMIN_TOKEN": "t",
    "SEMA_APP_SECRET_KEY": "k",
    "SEMA_APP_ORG_SECRET_KEY": "o",
    "SEMA_OIDC_ISSUER": "https://idp.example.test/",
    "SEMA_OIDC_CLIENT_ID": "client",
    "SEMA_OIDC_CLIENT_SECRET": "secret",
    "SEMA_OIDC_PILOT_SUBJECTS": '["auth0|x"]',
    "SEMA_PUBLIC_ORIGIN": "https://api.example.test",
}
NEBIUS_SECRET = {
    "service_account": json.dumps({"subject-credentials": {"private-key": "PEM", "kid": "k"}}),
    "launch_key": "b" * 64,
    "store_access_key": "NAKIA",
    "store_secret_key": "store-secret",
}


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def run_step(tmp_path, role, settings, *, fleet_files=False, node="controller", catalog=CATALOG):
    root = tmp_path / "scratch"
    root.mkdir()
    (root / "role.json").write_text(json.dumps(settings))
    (root / "db.json").write_text(json.dumps({"username": "sema", "password": "db"}))
    if role == "gateway":
        (root / "token").write_text("a" * 64 + "\n")
    if fleet_files:
        (root / "nebius.json").write_text(json.dumps(NEBIUS_SECRET))
        (root / "providers.json").write_bytes(catalog.read_bytes())
        catalog_profiles = json.loads(catalog.read_text())["profiles"]
        profile = next(
            p for p in catalog_profiles if p["name"] == "nebius-cpu" or p["name"] == "nebius-l40s"
        )
        (root / "nebius-profile.json").write_text(json.dumps(profile["config"]))
    env = {
        **os.environ,
        "DB_ADDRESS": "db.example.internal",
        "RUN_ID": "s5-test",
        "SERVICE_IP": "10.42.1.10",
        "BUCKET": "bucket",
        "REGION": "us-east-1",
        "NODE_NAME": node,
    }
    result = subprocess.run(
        [sys.executable, "-", str(root), role],
        input=embedded_step(),
        text=True,
        capture_output=True,
        env=env,
    )
    return root, result


def env_file(root):
    out = {}
    for line in (root / "service.env").read_text().splitlines():
        key, value = line.split("=", 1)
        out[key] = value.strip('"')
    return out


def controller_settings(fleet=None):
    settings = {
        "environment": dict(CONTROLLER),
        "clickhouse_url": "http://10.0.0.9:8123",
        "instance_hourly_cost_micros": 23000,
    }
    if fleet:
        settings["fleet"] = fleet
    return settings


def fleet(**extra):
    return {"catalog_sha256": sha(CATALOG), "profiles": ["aws-cpu", "nebius-cpu"], **extra}


def test_without_a_fleet_the_controller_runs_the_single_ec2_provider(tmp_path):
    root, result = run_step(tmp_path, "controller", controller_settings())
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "--provider ec2" in unit and "--instance-hourly-cost-micros 23000" in unit
    assert "nebius" not in unit.lower()


def test_d6_pool_limit_reaches_the_runtime_dsn(tmp_path):
    settings = {**controller_settings(), "database_pool_max_conns": 17}
    root, result = run_step(tmp_path, "controller", settings)
    assert result.returncode == 0, result.stderr
    dsn = env_file(root)["SEMA_APP_DSN"]
    assert "pool_max_conns=17" in dsn and "application_name=sema-controller" in dsn


def test_d6_pool_limit_refuses_a_boolean(tmp_path):
    _, result = run_step(
        tmp_path, "controller", {**controller_settings(), "database_pool_max_conns": True}
    )
    assert result.returncode != 0 and "database pool connection limit" in result.stderr


def test_a_fleet_controller_reads_the_catalog_and_its_nebius_credentials(tmp_path):
    root, result = run_step(tmp_path, "controller", controller_settings(fleet()), fleet_files=True)
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "--provider-catalog /opt/semaphore/providers.json" in unit
    assert "--provider-profile aws-cpu,nebius-cpu" in unit
    assert "--provider ec2" not in unit and "--instance-hourly-cost-micros" not in unit
    # The key file is a systemd credential, never an environment value.
    assert "LoadCredential=nebius-sa.json:/run/semaphore-service/nebius-sa.json" in unit
    assert "Environment=SEMA_NEBIUS_SERVICE_ACCOUNT_FILE=%d/nebius-sa.json" in unit
    assert json.loads((root / "nebius-sa.json").read_text()) == json.loads(
        NEBIUS_SECRET["service_account"]
    )
    env = env_file(root)
    assert env["SEMA_NEBIUS_LAUNCH_KEY"] == "b" * 64
    assert env["SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY"] == "NAKIA"
    assert env["SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY"] == "store-secret"
    assert env["SEMA_EC2_LAUNCHER_CREDENTIALS"] == "instance-role"
    assert "PEM" not in (root / "service.env").read_text()


def test_a_fleet_api_verifies_nebius_workers_and_signs_from_the_placement_copy(tmp_path):
    profile = tmp_path / "profile.json"
    catalog = json.loads(CATALOG.read_text())
    config = next(p for p in catalog["profiles"] if p["name"] == "nebius-cpu")["config"]
    profile.write_text(json.dumps(config))
    settings = {
        "environment": dict(API),
        "clickhouse_url": "http://10.0.0.9:8123",
        "files": {"ca.pem": "pem", "ca-key.pem": "pem"},
        "fleet": fleet(nebius_profile_sha256=sha(profile)),
    }
    root, result = run_step(tmp_path, "api", settings, fleet_files=True, node="api")
    assert result.returncode == 0, result.stderr
    env = env_file(root)
    assert env["SEMA_ARTIFACT_PLACEMENT_CATALOG"] == "/opt/semaphore/providers.json"
    assert env["SEMA_WORKER_NEBIUS_PROFILE_FILE"] == "/opt/semaphore/nebius-profile.json"
    assert env["SEMA_NEBIUS_LAUNCH_KEY"] == "b" * 64
    assert env["SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY"] == "NAKIA"
    unit = (root / "sema-stage.service").read_text()
    assert "Environment=SEMA_NEBIUS_SERVICE_ACCOUNT_FILE=%d/nebius-sa.json" in unit


def test_a_catalog_that_does_not_match_its_digest_is_refused(tmp_path):
    root, result = run_step(
        tmp_path,
        "controller",
        controller_settings(fleet(catalog_sha256="0" * 64)),
        fleet_files=True,
    )
    assert result.returncode != 0 and "provider catalog" in result.stderr


def test_a_gateway_never_takes_fleet_settings(tmp_path):
    settings = {
        "environment": {},
        "turn_control_url": "http://10.0.0.5:8099",
        "files": {"ca.pem": "p", "gateway.pem": "p", "gateway-key.pem": "p"},
        "fleet": fleet(),
    }
    root, result = run_step(tmp_path, "gateway", settings, node="gateway-a")
    assert result.returncode != 0 and "fleet" in result.stderr


def test_a_fleet_controller_may_include_the_refusing_placement(tmp_path):
    catalog = json.loads(CATALOG.read_text())
    # fleet_catalog appends the refusing placement when nebius.refusing is set (R6).
    catalog["profiles"].append({"name": "nebius-refusing", "provider": "nebius"})
    refusing_catalog = tmp_path / "refusing-catalog.json"
    refusing_catalog.write_text(json.dumps(catalog))
    settings = controller_settings(
        fleet(
            profiles=["aws-cpu", "nebius-cpu", "nebius-refusing"],
            catalog_sha256=sha(refusing_catalog),
        )
    )
    root, result = run_step(
        tmp_path, "controller", settings, fleet_files=True, catalog=refusing_catalog
    )
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "--provider-profile aws-cpu,nebius-cpu,nebius-refusing" in unit
    other = controller_settings(fleet(profiles=["aws-cpu", "gcp-cpu"]))
    (tmp_path / "other").mkdir()
    _, refused = run_step(tmp_path / "other", "controller", other, fleet_files=True)
    assert refused.returncode != 0 and "fleet settings" in refused.stderr


def test_the_gpu_fleets_catalog_is_admitted(tmp_path):
    """R7 regression: the real GPU catalog is nebius-l40s ALONE (fleet_catalog drops aws-cpu).

    The first two GPU boots were rejected by a literal allowlist that assumed aws-cpu was
    present; the bootstrap now requires the profiles list to equal the pinned catalog's names.
    """
    catalog = json.loads(CATALOG.read_text())
    catalog["profiles"] = [p for p in catalog["profiles"] if p["name"] == "nebius-cpu"]
    catalog["profiles"][0]["name"] = "nebius-l40s"
    gpu_catalog = tmp_path / "gpu-catalog.json"
    gpu_catalog.write_text(json.dumps(catalog))
    settings = controller_settings(fleet(profiles=["nebius-l40s"], catalog_sha256=sha(gpu_catalog)))
    settings["environment"] = dict(CLICKHOUSE)
    root, result = run_step(tmp_path, "controller", settings, fleet_files=True, catalog=gpu_catalog)
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "--provider-profile nebius-l40s" in unit
    assert "SEMA_WORKER_EC2_AMI" not in env_file(root)
    # The image mirror needs the region to authenticate to ECR (M0 401 on every copy).
    assert env_file(root)["SEMA_WORKER_EC2_REGION"]


def test_only_a_benchmark_gateway_reports_server_timing(tmp_path):
    """Plan 24 A1: --server-timing exposes hop timings, so it is an explicit boolean opt-in."""

    def gateway(case, **extra):
        directory = tmp_path / case
        directory.mkdir()
        settings = {
            "environment": {},
            "turn_control_url": "http://10.0.0.5:8099",
            "files": {"ca.pem": "p", "gateway.pem": "p", "gateway-key.pem": "p"},
            **extra,
        }
        return run_step(directory, "gateway", settings, node="gateway-a")

    root, result = gateway("default")
    assert result.returncode == 0, result.stderr
    assert "--server-timing" not in (root / "sema-stage.service").read_text()
    root, result = gateway("bench", server_timing=True)
    assert result.returncode == 0, result.stderr
    assert "--drain-timeout 30s --server-timing" in (root / "sema-stage.service").read_text()
    for case, bad in (("bad", "yes"), ("one", 1)):
        _, result = gateway(case, server_timing=bad)
        assert result.returncode != 0 and "server timing" in result.stderr


def test_the_api_seals_secret_versions_through_the_runs_kms_key(tmp_path):
    """CORE-02e: an optional canonical KMS key ARN, in the run's region, for the API only."""
    arn = "arn:aws:kms:us-east-1:111122223333:key/0b7e1f3c-0000-4000-8000-000000000001"

    def api(case, **extra):
        directory = tmp_path / case
        directory.mkdir()
        settings = {
            "environment": dict(API),
            "clickhouse_url": "http://10.0.0.9:8123",
            "files": {"ca.pem": "p", "ca-key.pem": "p"},
            **extra,
        }
        return run_step(directory, "api", settings, node="api")

    root, result = api("without")
    assert result.returncode == 0, result.stderr
    assert "SEMA_APP_ORG_SECRET_KMS_KEY_ARN" not in env_file(root)
    root, result = api("with", secret_kms_key_arn=arn)
    assert result.returncode == 0, result.stderr
    env = env_file(root)
    assert env["SEMA_APP_ORG_SECRET_KMS_KEY_ARN"] == arn
    assert env["SEMA_SECRET_KMS_CREDENTIALS"] == "instance-role"
    for case, bad in (
        ("alias", "arn:aws:kms:us-east-1:111122223333:alias/sema"),
        ("region", arn.replace("us-east-1", "eu-north-1")),
        ("type", 7),
        ("short", "arn:aws:kms:us-east-1:111122223333:key/x"),
    ):
        _, result = api(case, secret_kms_key_arn=bad)
        assert result.returncode != 0 and "secret KMS key ARN" in result.stderr
    directory = tmp_path / "gateway"
    directory.mkdir()
    _, result = run_step(
        directory,
        "gateway",
        {
            "environment": {},
            "turn_control_url": "http://10.0.0.5:8099",
            "files": {"ca.pem": "p", "gateway.pem": "p", "gateway-key.pem": "p"},
            "secret_kms_key_arn": arn,
        },
        node="gateway-a",
    )
    assert result.returncode != 0 and "secret KMS key outside the API" in result.stderr


def test_private_gateway_uses_outbound_link_listener(tmp_path):
    settings = {
        "environment": {},
        "turn_control_url": "http://10.0.0.5:8099",
        "files": {"ca.pem": "p", "gateway.pem": "p", "gateway-key.pem": "p"},
        "worker_links": True,
        "capacity_wakeups": True,
    }
    root, result = run_step(tmp_path, "gateway", settings, node="gateway-a")
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "--worker-path link --worker-link-listen 10.42.1.10:18444" in unit
    assert "--capacity-wakeups" in unit


def test_api_supplies_only_validated_gateway_link_addresses(tmp_path):
    settings = {
        "environment": dict(API),
        "clickhouse_url": "http://10.0.0.9:8123",
        "files": {"ca.pem": "p", "ca-key.pem": "p"},
        "worker_link_gateways": ["stack.elb.eu-north-1.amazonaws.com:18444"],
    }
    root, result = run_step(tmp_path, "api", settings)
    assert result.returncode == 0, result.stderr
    assert env_file(root)["SEMA_WORKER_LINK_GATEWAYS"] == settings["worker_link_gateways"][0]


def api_settings(**extra):
    return {
        "environment": {**API, **extra},
        "clickhouse_url": "http://10.0.0.9:8123",
        "files": {"ca.pem": "pem", "ca-key.pem": "pem"},
    }


def test_api_imports_stage_model_shards_on_disk(tmp_path):
    root, result = run_step(tmp_path, "api", api_settings(), node="api")
    assert result.returncode == 0, result.stderr
    unit = (root / "sema-stage.service").read_text()
    assert "StateDirectory=sema-artifact-preparation sema-artifact-import\n" in unit
    assert "StateDirectoryMode=0700\n" in unit
    assert "Environment=TMPDIR=/var/lib/sema-artifact-import\n" in unit


def test_the_api_takes_auth0_sign_in_connections(tmp_path):
    connections = json.dumps({"google": "google-oauth2", "github": "github", "email": "email"})
    root, result = run_step(
        tmp_path, "api", api_settings(SEMA_OIDC_CONNECTIONS=connections), node="api"
    )
    assert result.returncode == 0, result.stderr
    assert json.loads(env_file(root)["SEMA_OIDC_CONNECTIONS"].replace('\\"', '"')) == json.loads(
        connections
    )


def test_malformed_sign_in_connections_are_refused(tmp_path):
    for i, bad in enumerate(['{"Google": "google-oauth2"}', '{"google": "google oauth"}', "{}"]):
        (tmp_path / str(i)).mkdir()
        _, result = run_step(
            tmp_path / str(i), "api", api_settings(SEMA_OIDC_CONNECTIONS=bad), node="api"
        )
        assert result.returncode != 0 and "sign-in connections" in result.stderr, bad


def test_the_api_takes_open_sign_up_and_refuses_other_values(tmp_path):
    root, result = run_step(tmp_path, "api", api_settings(SEMA_OIDC_OPEN_SIGNUP="true"), node="api")
    assert result.returncode == 0, result.stderr
    assert env_file(root)["SEMA_OIDC_OPEN_SIGNUP"].strip('"') == "true"
    (tmp_path / "bad").mkdir()
    _, result = run_step(
        tmp_path / "bad", "api", api_settings(SEMA_OIDC_OPEN_SIGNUP="yes"), node="api"
    )
    assert result.returncode != 0 and "open sign-up" in result.stderr


def test_the_api_takes_a_separate_api_origin_beside_the_console(tmp_path):
    root, result = run_step(
        tmp_path,
        "api",
        api_settings(
            SEMA_PUBLIC_ORIGIN="https://console.example.test",
            SEMA_API_ORIGIN="https://api.example.test",
        ),
        node="api",
    )
    assert result.returncode == 0, result.stderr
    assert env_file(root)["SEMA_API_ORIGIN"] == "https://api.example.test"
    for i, bad in enumerate(
        ["https://console.example.test", "http://api.example.test", "https://api.example.test/"]
    ):
        (tmp_path / str(i)).mkdir()
        _, result = run_step(
            tmp_path / str(i),
            "api",
            api_settings(SEMA_PUBLIC_ORIGIN="https://console.example.test", SEMA_API_ORIGIN=bad),
            node="api",
        )
        assert result.returncode != 0 and "API origin" in result.stderr, bad


def test_function_admission_is_an_explicit_validated_gateway_choice(tmp_path):
    for mode in (None, "go", "function", "invented", True):
        directory = tmp_path / str(mode)
        directory.mkdir()
        settings = {
            "environment": {},
            "turn_control_url": "http://10.0.0.5:8099",
            "files": {"ca.pem": "p", "gateway.pem": "p", "gateway-key.pem": "p"},
        }
        if mode is not None:
            settings["admission_mode"] = mode
        root, result = run_step(directory, "gateway", settings, node="gateway-a")
        if mode in (None, "go", "function"):
            assert result.returncode == 0, result.stderr
            assert ("--admission function" in (root / "sema-stage.service").read_text()) == (
                mode == "function"
            )
        else:
            assert result.returncode != 0 and "admission mode" in result.stderr
