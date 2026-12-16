"""What staging_boot stores for each role must be exactly what the host bootstrap accepts.

The 2026-11-19 rerun (s5-20261119-0012-0f6b) stopped at role startup: staging_boot sent the
controller a new variable the bootstrap's allowlist did not name. This test joins the two.
"""

import hashlib
import json
import re
import subprocess
import threading
from pathlib import Path

import pytest
import staging_boot
from ec2_run import ROOT


class Captured(Exception):
    """Raised once the role payloads are stored, before any upload or SSM call."""


def test_idle_role_readback_requires_the_role_default_not_a_client_setting(tmp_path):
    path = tmp_path / "idle-tx-default.json"
    observed = {"role": "sema", "milliseconds": 5000, "source": "client"}
    with pytest.raises(ValueError, match="Unexpected staging database idle default"):
        staging_boot.save_idle_tx_default(f"SEMA_IDLE_TX_DEFAULT={json.dumps(observed)}", path)
    assert not path.exists()
    observed["source"] = "user"
    staging_boot.save_idle_tx_default(f"SEMA_IDLE_TX_DEFAULT={json.dumps(observed)}", path)
    assert json.loads(path.read_bytes()) == observed


def bootstrap_allowlist():
    """The role -> variable sets that service-bootstrap.sh requires, parsed from the script."""
    script = (ROOT / "infra/staging/service-bootstrap.sh").read_text()
    worker = set(re.search(r'worker = set\("""(.*?)"""', script, re.S).group(1).split())
    api = set(re.search(r'"api": analytics \| set\("""(.*?)"""', script, re.S).group(1).split())
    controller = set(
        re.search(r'worker_launcher = set\("""(.*?)"""', script, re.S).group(1).split()
    )
    analytics = set(re.search(r'analytics = set\("""(.*?)"""', script, re.S).group(1).split())
    return {
        "api": worker | api | analytics,
        "gateway": set(),
        "controller": worker | controller | analytics,
    }


def fake_ingress_cli(argv, **_):
    """ingress-ca writes the PEM files the payloads carry."""
    out = Path(argv[argv.index("--dir" if "--dir" in argv else "--out-dir") + 1])
    out.mkdir(parents=True, exist_ok=True)
    for name in ("ca.pem", "ca-key.pem", "gateway.pem", "gateway-key.pem"):
        (out / name).write_text("pem")
    return subprocess.CompletedProcess(argv, 0)


class FakeRun:
    def __init__(self, tmp_path):
        self.plan = {}
        self.binary = tmp_path / "sema-linux"
        self.binary.write_bytes(b"agent")
        self.stored = {}
        self.inputs = {
            "agent_sha256": staging_boot.digest(self.binary),
            "run_id": "s5-test",
            "region": "us-east-1",
            "account_id": "123456789012",
            "worker_instance_type": "t2.small",
            "oidc_issuer": "https://idp.example.test/",
            "oidc_client_id": "client",
            "oidc_pilot_subjects": ["auth0|x"],
            "worker_app_port": 8080,
            "worker_hourly_cost_micros": 23000,
        }
        self.outputs = {
            "artifact_bucket": "bucket",
            "control_settings": {
                "worker_zone": "us-east-1a",
                "worker_subnet": "subnet-1",
                "worker_vpc": "vpc-1",
                "worker_profile": "arn:aws:iam::1:instance-profile/w",
                "worker_group": "sg-1",
                "worker_port": 18443,
                "api_origin": "https://api.example.test",
            },
            "relay_settings": {"worker_ice_port": 40000, "control_url": "http://10.0.0.5:8099"},
            "services": {"analytics": {"instance_id": "i-analytics", "private_ip": "10.0.0.9"}},
        }

    def aws(self, *args, stdin=None, **_):
        if args[:2] == ("ssm", "put-parameter"):
            name = args[args.index("--name") + 1].rsplit("/", 1)[1]
            self.stored[name] = stdin.decode()
            return "{}"
        raise Captured


def test_every_role_payload_matches_the_bootstrap_allowlist(tmp_path, monkeypatch):
    run = FakeRun(tmp_path)
    cli, rds = tmp_path / "sema-cli", tmp_path / "rds.pem"
    cli.write_bytes(b"cli")
    rds.write_bytes(b"ca")
    clickhouse = tmp_path / "clickhouse.tar"
    clickhouse.write_bytes(b"image")
    run.inputs.update(
        cli_sha256=staging_boot.digest(cli),
        rds_ca_sha256=staging_boot.digest(rds),
        clickhouse_sha256=staging_boot.digest(clickhouse),
    )

    monkeypatch.setattr(staging_boot.subprocess, "run", fake_ingress_cli)
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    allowed = bootstrap_allowlist()
    for role in ("api", "gateway", "controller"):
        environment = json.loads(run.stored[f"{role}-runtime"])["environment"]
        assert set(environment) == allowed[role], (role, set(environment) ^ allowed[role])

    # ClickHouse (ADR-101 on staging): the analytics host holds only the password's hash; the
    # API and controller hold the password and the private URL.
    analytics = json.loads(run.stored["analytics-runtime"])
    assert set(analytics) == {"password_sha256"}
    assert re.fullmatch(r"[a-f0-9]{64}", analytics["password_sha256"])
    for role in ("api", "controller"):
        payload = json.loads(run.stored[f"{role}-runtime"])
        assert payload["clickhouse_url"] == "http://10.0.0.9:8123"
        password = payload["environment"]["SEMA_CLICKHOUSE_PASSWORD"]
        assert payload["environment"]["SEMA_CLICKHOUSE_USER"] == "sema"
        assert hashlib.sha256(password.encode()).hexdigest() == analytics["password_sha256"]
        assert password not in run.stored["analytics-runtime"]
    assert "clickhouse_url" not in json.loads(run.stored["gateway-runtime"])
    # Plan 24 A1: Server-Timing is opt-in, only for a benchmark plan's gateways.
    assert "server_timing" not in json.loads(run.stored["gateway-runtime"])
    assert json.loads(run.stored["gateway-runtime"])["admission_mode"] == "go"
    run.inputs["admission_mode"] = "function"
    run.plan = {"plan31_m0": True}
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    assert json.loads(run.stored["gateway-runtime"])["server_timing"] is True
    assert json.loads(run.stored["gateway-runtime"])["admission_mode"] == "function"
    del run.inputs["admission_mode"]
    run.inputs["database"] = {"pool_max_conns": 17}
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    for role in ("api", "gateway", "controller"):
        assert json.loads(run.stored[f"{role}-runtime"])["database_pool_max_conns"] == 17
    del run.inputs["database"]
    run.plan = {}
    run.inputs["benchmark"] = {"raw_endpoint": "wss://192.0.2.7:8765/echo"}
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    assert json.loads(run.stored["gateway-runtime"])["server_timing"] is True
    run.plan = {"plan28_dispatch": {"window": "cpu-product-load"}}
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    assert json.loads(run.stored["api-runtime"])["environment"]["SEMA_PUBLIC_ARTIFACT_HOSTS"] == (
        staging_boot.PUBLIC_ARTIFACT_HOSTS
    )
    assert "us.aws.cdn.hf.co" in staging_boot.PUBLIC_ARTIFACT_HOSTS.split(",")
    for role in ("gateway", "controller"):
        assert (
            "SEMA_PUBLIC_ARTIFACT_HOSTS"
            not in json.loads(run.stored[f"{role}-runtime"])["environment"]
        )
    # A split deployment: sign-in on the console host, the API host named separately.
    run.outputs["control_settings"]["console_origin"] = "https://console.example.test"
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    split_env = json.loads(run.stored["api-runtime"])["environment"]
    assert split_env["SEMA_PUBLIC_ORIGIN"] == "https://console.example.test"
    assert split_env["SEMA_API_ORIGIN"] == "https://api.example.test"
    for role in ("gateway", "controller"):
        assert "SEMA_API_ORIGIN" not in json.loads(run.stored[f"{role}-runtime"])["environment"]
    del run.outputs["control_settings"]["console_origin"]
    run.inputs["oidc_connections"] = {
        "google": "google-oauth2",
        "github": "github",
        "email": "email",
    }
    run.inputs["oidc_open_signup"] = True
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    api_environment = json.loads(run.stored["api-runtime"])["environment"]
    assert json.loads(api_environment["SEMA_OIDC_CONNECTIONS"]) == run.inputs["oidc_connections"]
    assert api_environment["SEMA_OIDC_OPEN_SIGNUP"] == "true"
    assert set(api_environment) == allowed["api"] | {
        "SEMA_PUBLIC_ARTIFACT_HOSTS",
        "SEMA_OIDC_CONNECTIONS",
        "SEMA_OIDC_OPEN_SIGNUP",
    }
    del run.inputs["oidc_connections"], run.inputs["oidc_open_signup"]
    run.inputs["terraform"] = {"central_service_logs": True}
    run.outputs["service_log_groups"] = {
        role: f"/semaphore/staging/s5-test/{role}" for role in ("api", "controller", "gateway")
    }
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )
    run.outputs["service_log_groups"]["api"] = "/semaphore/production/api"
    with pytest.raises(ValueError, match="log groups differ from the frozen staging run"):
        staging_boot.bootstrap_staging(
            run, cli=cli, rds_ca=rds, clickhouse=clickhouse, worker_ami="ami-1", oidc_secret="s"
        )


def test_a_fleet_boot_pins_the_catalog_and_stores_the_nebius_secret_apart(
    tmp_path, monkeypatch, gpu_name="nebius-cpu"
):
    # R6: the API and controller get a pinned catalog and the Nebius secrets in their own
    # SecureString; the gateways get neither. The GPU fleet's profile is nebius-l40s (R7):
    # boot must upload that profile's config, not look up nebius-cpu and crash.
    import staging_nebius

    run = FakeRun(tmp_path)
    cli, rds = tmp_path / "sema-cli", tmp_path / "rds.pem"
    cli.write_bytes(b"cli")
    rds.write_bytes(b"ca")
    clickhouse = tmp_path / "clickhouse.tar"
    clickhouse.write_bytes(b"image")
    run.inputs.update(
        cli_sha256=staging_boot.digest(cli),
        rds_ca_sha256=staging_boot.digest(rds),
        clickhouse_sha256=staging_boot.digest(clickhouse),
    )
    uploads = {}

    def aws(*args, stdin=None, **_):
        if args[:2] == ("ssm", "put-parameter"):
            name = args[args.index("--name") + 1].rsplit("/", 1)[1]
            run.stored[name] = stdin.decode()
            return "{}"
        if args[:2] == ("s3", "cp") and args[-1].endswith((".json",)):
            uploads[args[-1].rsplit("/", 1)[1]] = Path(args[-2]).read_bytes()
            return ""
        raise Captured

    run.aws = aws
    monkeypatch.setattr(staging_boot.subprocess, "run", fake_ingress_cli)
    catalog = json.loads(
        (ROOT / "infra/validation/testdata/staging-fleet-catalog.json").read_text()
    )
    for row in catalog["profiles"]:
        if row["name"] == staging_nebius.NEBIUS_PROFILE:
            row["name"] = gpu_name
    if gpu_name != staging_nebius.NEBIUS_PROFILE:
        # The real GPU catalog carries only the L40S placement (fleet_catalog drops aws-cpu).
        catalog["profiles"] = [p for p in catalog["profiles"] if p["name"] == gpu_name]
    secret = staging_nebius.runtime_secret(
        service_account='{"subject-credentials": {"kid": "k"}}',
        launch_key="b" * 64,
        access_key={"id": "a", "access_key_id": "NAKIA", "secret_key": "s"},
    )
    with pytest.raises(Captured):
        staging_boot.bootstrap_staging(
            run,
            cli=cli,
            rds_ca=rds,
            clickhouse=clickhouse,
            worker_ami="ami-1" if gpu_name == staging_nebius.NEBIUS_PROFILE else None,
            oidc_secret="s",
            fleet={"catalog": catalog, "secret": secret},
        )
    assert json.loads(uploads["providers.json"]) == catalog
    profile = json.loads(uploads["nebius-profile.json"])
    assert profile == next(p for p in catalog["profiles"] if p["name"] == gpu_name)["config"]
    assert run.stored["nebius-runtime"] == secret
    for role in ("api", "controller"):
        runtime = json.loads(run.stored[f"{role}-runtime"])
        assert ("SEMA_WORKER_EC2_AMI" in runtime["environment"]) == (
            gpu_name == staging_nebius.NEBIUS_PROFILE
        )
        block = runtime["fleet"]
        assert block["catalog_sha256"] == hashlib.sha256(uploads["providers.json"]).hexdigest()
        assert block["profiles"] == [p["name"] for p in catalog["profiles"]]
    api = json.loads(run.stored["api-runtime"])["fleet"]
    assert (
        api["nebius_profile_sha256"] == hashlib.sha256(uploads["nebius-profile.json"]).hexdigest()
    )
    assert "nebius_profile_sha256" not in json.loads(run.stored["controller-runtime"])["fleet"]
    assert "fleet" not in json.loads(run.stored["gateway-runtime"])
    for role in ("api", "controller", "gateway"):
        assert "NAKIA" not in run.stored[f"{role}-runtime"]


def test_a_gpu_fleet_boot_uploads_the_l40s_profile(tmp_path, monkeypatch):
    """R7 regression: the first GPU fleet boot must not look up nebius-cpu (StopIteration)."""
    test_a_fleet_boot_pins_the_catalog_and_stores_the_nebius_secret_apart(
        tmp_path, monkeypatch, gpu_name="nebius-l40s"
    )


def test_independent_role_boots_overlap_after_their_dependencies(tmp_path, monkeypatch):
    run = FakeRun(tmp_path)
    cli, rds, analytics = [tmp_path / name for name in ("cli", "rds.pem", "analytics.tar")]
    for path in (cli, rds, analytics):
        path.write_text(path.name)
    run.inputs.update(
        cli_sha256=staging_boot.digest(cli),
        rds_ca_sha256=staging_boot.digest(rds),
        clickhouse_sha256=staging_boot.digest(analytics),
        capacity={"gateway_count": 2},
    )
    run.outputs["turn_instance_id"] = "i-turn"
    run.outputs["relay_settings"].update(
        hostname="turn.example.test", private_ip="10.0.0.5", port_range="50000:50007", zone_id="Z1"
    )
    run.outputs["control_settings"].update(db_address="db.example.test", db_secret_arn="db-secret")
    names = ("api", "gateway-a", "gateway-b", "controller")
    for index, name in enumerate(names, start=20):
        run.outputs["services"][name] = {
            "instance_id": f"i-{name}",
            "private_ip": f"10.0.0.{index}",
        }
    run.aws = lambda *_args, **_kwargs: "{}"
    infra_start = threading.Barrier(2, timeout=5)
    serving_start = threading.Barrier(3, timeout=5)
    api_finished = threading.Event()
    analytics_finished = threading.Event()

    def ssm(instance, _command):
        if instance in ("i-turn", "i-analytics"):
            infra_start.wait()
            if instance == "i-analytics":
                analytics_finished.set()
        elif instance == "i-api":
            assert analytics_finished.is_set()
            api_finished.set()
        else:
            assert api_finished.is_set()
            serving_start.wait()

    run.ssm = ssm
    monkeypatch.setattr(staging_boot.subprocess, "run", fake_ingress_cli)
    staging_boot.bootstrap_staging(
        run, cli=cli, rds_ca=rds, clickhouse=analytics, worker_ami="ami-1", oidc_secret="s"
    )


def test_private_listener_outputs_require_one_distinct_listener_per_gateway():
    output = {
        "worker_link_settings": {
            "addresses": [
                "stack.elb.eu-north-1.amazonaws.com:18444",
                "stack.elb.eu-north-1.amazonaws.com:18445",
            ]
        },
        "services": {"gateway-a": {"role": "gateway"}, "gateway-b": {"role": "gateway"}},
    }
    assert len(staging_boot.worker_link_addresses(output)) == 2
    output["worker_link_settings"]["addresses"].pop()
    with pytest.raises(ValueError, match="count"):
        staging_boot.worker_link_addresses(output)
    output["worker_link_settings"]["addresses"] = ["attacker.example:18444"] * 2
    with pytest.raises(ValueError, match="distinct"):
        staging_boot.worker_link_addresses(output)
