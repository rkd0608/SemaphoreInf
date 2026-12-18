"""Upload the frozen W0 bootstrap inputs and start separately scoped staging roles."""

import hashlib
import json
import re
import secrets
import shlex
import subprocess
import sys
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import staging_nebius
from staging_database import read_provider, save_sql

ROOT = Path(__file__).resolve().parents[2]
IDLE_TX_EXPECTED = {"role": "sema", "milliseconds": 5000, "source": "user"}


def digest(path: Path) -> str:
    """Hash one frozen bootstrap artifact."""
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def save_idle_tx_default(output: str, path: Path) -> None:
    """Require a database-role setting on a fresh connection before saving the receipt."""
    prefix = "SEMA_IDLE_TX_DEFAULT="
    lines = [line.removeprefix(prefix) for line in output.splitlines() if line.startswith(prefix)]
    if len(lines) != 1:
        raise ValueError("The staging API did not report one fresh database role readback")
    observed = json.loads(lines[0])
    if observed != IDLE_TX_EXPECTED:
        raise ValueError(f"Unexpected staging database idle default: {observed!r}")
    path.write_text(json.dumps(observed, indent=2) + "\n")


# The console's ClickHouse (ADR-101) on its own staging host: the user the API and controller
# use, the database they create, and the HTTP port reachable only from those two roles.
CLICKHOUSE_USER = "sema"
CLICKHOUSE_DATABASE = "sema"
CLICKHOUSE_PORT = 8123


BOOT_ENV = "/etc/semaphore/bootstrap.env"
BOOT_SCRIPT = "/opt/semaphore-boot/bootstrap.sh"
BOOT_UNIT = "sema-bootstrap.service"
# Public model sources customers may import from by URL. Hugging Face serves large files from
# CDN hosts it redirects to; every file is still checked against its pinned SHA-256.
PUBLIC_ARTIFACT_HOSTS = ",".join((
    "huggingface.co",
    "us.aws.cdn.hf.co",
    "eu.aws.cdn.hf.co",
    "cdn-lfs.hf.co",
    "cdn-lfs-us-1.hf.co",
    "cdn-lfs-eu-1.hf.co",
    "cas-bridge.xethub.hf.co",
))


def persistent_boot(env: dict, script: str) -> str:
    """Install a host's bootstrap so it reruns at every boot and on each release, then run it.

    A permanent environment's host keeps its non-secret bootstrap inputs in a root-only file and
    a oneshot unit that reruns the role script, which reads its secrets from SSM and Secrets
    Manager again. A release rewrites AGENT_SHA256 in that file and starts the unit. One-time
    verification flags are passed to this first run only.
    """
    delimiter = "SEMAFORE_BOOT_SCRIPT_END"
    if delimiter in script:
        raise ValueError("bootstrap script contains the persistence delimiter")
    kept = {k: v for k, v in env.items() if not k.startswith("VERIFY_")}
    once = {k: v for k, v in env.items() if k.startswith("VERIFY_")}
    exports = "".join(f"export {k}={shlex.quote(str(v))}\n" for k, v in kept.items())
    unit = (
        "[Unit]\nDescription=Semafore host bootstrap\n"
        "After=network-online.target\nWants=network-online.target\n"
        "[Service]\nType=oneshot\n"
        f"ExecStart=/bin/sh -c '. {BOOT_ENV} && exec /bin/sh {BOOT_SCRIPT}'\n"
        "TimeoutStartSec=900\n[Install]\nWantedBy=multi-user.target\n"
    )
    return "\n".join(
        [
            "set -eu",
            "umask 077",
            f"install -d -m 0700 /etc/semaphore {Path(BOOT_SCRIPT).parent}",
            f"printf '%s' {shlex.quote(exports)} >{BOOT_ENV}",
            f"cat >{BOOT_SCRIPT} <<'{delimiter}'",
            script.rstrip("\n"),
            delimiter,
            f"printf '%s' {shlex.quote(unit)} >/etc/systemd/system/{BOOT_UNIT}",
            "chmod 0644 /etc/systemd/system/" + BOOT_UNIT,
            "systemctl daemon-reload",
            f"systemctl enable {BOOT_UNIT} >/dev/null 2>&1",
            f". {BOOT_ENV}",
            *(f"export {k}={shlex.quote(str(v))}" for k, v in once.items()),
            f"/bin/sh {BOOT_SCRIPT}",
        ]
    )


def worker_link_addresses(outputs):
    """Validate the applied stack's deterministic gateway listeners before boot."""
    block = outputs.get("worker_link_settings") or {}
    addresses = block.get("addresses")
    if not isinstance(addresses, list) or not addresses or len(addresses) != len(set(addresses)):
        raise ValueError("Private workers require distinct applied gateway link addresses")
    for address in addresses:
        if not isinstance(address, str) or not re.fullmatch(
            r"[a-z0-9][a-z0-9.-]*\.elb\.[a-z]{2}-[a-z]+-[0-9]\.amazonaws\.com:1844[45]", address
        ):
            raise ValueError("Invalid applied worker link listener")
    if len(addresses) != sum(
        node.get("role") == "gateway" for node in outputs.get("services", {}).values()
    ):
        raise ValueError("Worker link listener count differs from gateway count")
    return addresses


def bootstrap_staging(
    run,
    *,
    cli: Path,
    rds_ca: Path,
    clickhouse: Path,
    worker_ami: str | None,
    oidc_secret: str,
    fleet: dict | None = None,
) -> None:
    """Bootstrap the role hosts via the runner's AWS and SSM interfaces.

    The caller owns approval, deadline, run registration, and teardown. Secrets
    travel on stdin. SSH and Terraform state are outside this handoff.

    With fleet ({"catalog": ..., "secret": ...}, R6) the controller places workers on AWS and
    Nebius: the credential-free catalog and the Nebius worker profile go to the bootstrap bucket
    and are pinned by digest in the API and controller settings; the Nebius secrets get their
    own SecureString, which only those two roles read.
    """
    inputs, outputs = run.inputs, run.outputs
    for path, expected in (
        (run.binary, inputs["agent_sha256"]),
        (cli, inputs["cli_sha256"]),
        (rds_ca, inputs["rds_ca_sha256"]),
        (clickhouse, inputs["clickhouse_sha256"]),
    ):
        if digest(path) != expected:
            raise ValueError(f"staging artifact digest mismatch: {path.name}")
    if not oidc_secret:
        raise ValueError("staging Auth0 client secret is required")

    bucket = outputs["artifact_bucket"]
    control = outputs["control_settings"]
    relay = outputs["relay_settings"]
    private_workers = inputs.get("nebius", {}).get("private", False)
    link_addresses = worker_link_addresses(outputs) if private_workers else []
    run_id, region = inputs["run_id"], inputs["region"]
    log_groups = outputs.get("service_log_groups", {})
    if inputs.get("terraform", {}).get("central_service_logs", False):
        expected = {
            role: f"/semaphore/staging/{run_id}/{role}" for role in ("api", "controller", "gateway")
        }
        if log_groups != expected:
            raise ValueError("Applied service log groups differ from the frozen staging run")
    elif log_groups:
        raise ValueError("Applied service log groups were not enabled in the frozen staging run")
    analytics = outputs["services"]["analytics"]
    # The analytics host stores only the hash; the two clients hold the password itself.
    clickhouse_password = secrets.token_hex(32)
    clickhouse_client = {
        "SEMA_CLICKHOUSE_USER": CLICKHOUSE_USER,
        "SEMA_CLICKHOUSE_PASSWORD": clickhouse_password,
    }
    clickhouse_url = f"http://{analytics['private_ip']}:{CLICKHOUSE_PORT}"
    aws_workers = fleet is None or any(p["provider"] == "ec2" for p in fleet["catalog"]["profiles"])
    if aws_workers and not worker_ami:
        raise ValueError("an AWS worker placement requires the prepared AMI")
    worker = (
        {
            "SEMA_WORKER_EC2_REGION": region,
            "SEMA_WORKER_EC2_ACCOUNT": inputs["account_id"],
            "SEMA_WORKER_EC2_AMI": worker_ami,
            "SEMA_WORKER_EC2_ZONE": control["worker_zone"],
            "SEMA_WORKER_EC2_TYPE": inputs["worker_instance_type"],
            "SEMA_WORKER_EC2_SUBNET": control["worker_subnet"],
            "SEMA_WORKER_EC2_VPC": control["worker_vpc"],
            "SEMA_WORKER_EC2_INSTANCE_PROFILE": control["worker_profile"],
            "SEMA_WORKER_EC2_SECURITY_GROUP": control["worker_group"],
            "SEMA_EC2_INGRESS_PORT": str(control["worker_port"]),
            "SEMA_EC2_ICE_UDP_PORT": str(relay["worker_ice_port"]),
        }
        if aws_workers
        else {}
    )
    launcher = (
        {
            "SEMA_EC2_CONTROL_URL": control["api_origin"],
            "SEMA_EC2_AGENT_PATH": "/opt/semaphore/sema-app",
            "SEMA_EC2_AGENT_SHA256": inputs["agent_sha256"],
            "SEMA_EC2_APP_PORT": str(inputs["worker_app_port"]),
            "SEMA_EC2_DETAILED_MONITORING": "1",
        }
        if aws_workers
        else {}
    )
    api = {
        **worker,
        "SEMA_APP_ADMIN_TOKEN": secrets.token_hex(32),
        "SEMA_APP_SECRET_KEY": secrets.token_hex(32),
        "SEMA_APP_ORG_SECRET_KEY": secrets.token_hex(32),
        "SEMA_OIDC_ISSUER": inputs["oidc_issuer"],
        "SEMA_OIDC_CLIENT_ID": inputs["oidc_client_id"],
        "SEMA_OIDC_CLIENT_SECRET": oidc_secret,
        "SEMA_OIDC_PILOT_SUBJECTS": json.dumps(inputs["oidc_pilot_subjects"]),
        # Sign-in and browser pages live on the console origin when it is separate.
        "SEMA_PUBLIC_ORIGIN": control.get("console_origin", control["api_origin"]),
        **clickhouse_client,
    }
    if control.get("console_origin", control["api_origin"]) != control["api_origin"]:
        api["SEMA_API_ORIGIN"] = control["api_origin"]
    if inputs.get("oidc_connections"):
        api["SEMA_OIDC_CONNECTIONS"] = json.dumps(inputs["oidc_connections"], sort_keys=True)
    if inputs.get("oidc_open_signup"):
        api["SEMA_OIDC_OPEN_SIGNUP"] = "true"
    # Permanent environments let customers import public models (e.g. Hugging Face) by URL.
    if getattr(run, "persistent", False) or getattr(run, "plan", {}).get("plan28_dispatch", {}).get("window") == "cpu-product-load":
        api["SEMA_PUBLIC_ARTIFACT_HOSTS"] = PUBLIC_ARTIFACT_HOSTS

    fleet_files, fleet_settings = {}, {}
    if fleet is not None:
        catalog = fleet["catalog"]
        # Select the working Nebius profile for worker identity verification at enrollment.
        nebius = next(
            p
            for p in catalog["profiles"]
            if p["name"]
            in (
                staging_nebius.NEBIUS_PROFILE,
                staging_nebius.L40S_PROFILE,
                staging_nebius.H100_PROFILE,
            )
        )
        fleet_files = {
            "providers.json": (json.dumps(catalog, indent=2) + "\n").encode(),
            "nebius-profile.json": (json.dumps(nebius["config"], indent=2) + "\n").encode(),
        }
        fleet_settings = {
            "catalog_sha256": hashlib.sha256(fleet_files["providers.json"]).hexdigest(),
            "profiles": staging_nebius.profile_names(catalog),
        }

    def with_fleet(settings: dict, role: str) -> dict:
        if inputs.get("database"):
            settings = {**settings, "database_pool_max_conns": inputs["database"]["pool_max_conns"]}
        if not fleet_settings:
            return settings
        block = dict(fleet_settings)
        if role == "api":
            block["nebius_profile_sha256"] = hashlib.sha256(
                fleet_files["nebius-profile.json"]
            ).hexdigest()
        return {**settings, "fleet": block}

    def put_secret(name: str, value: str) -> None:
        if len(value.encode()) > 4096:
            raise ValueError(f"staging parameter exceeds the standard tier limit: {name}")
        try:
            run.aws(
                "ssm",
                "put-parameter",
                "--name",
                f"/semaphore/{run_id}/{name}",
                "--type",
                "SecureString",
                "--no-overwrite",
                "--tags",
                f"Key=semaphore:run,Value={run_id}",
                "--value",
                "file:///dev/stdin",
                stdin=value.encode(),
            )
        except Exception:
            raise RuntimeError(f"failed to store staging parameter: {name}") from None

    def pem(path: Path, *names: str) -> dict:
        return {name: (path / name).read_text() for name in names}

    with tempfile.TemporaryDirectory(prefix="sema-w0-ingress-") as directory:
        ca, gateway = Path(directory) / "ca", Path(directory) / "gateway"
        for cmd in (
            ["init", "--dir", str(ca), "--days", str(getattr(run, "ca_days", 1))],
            [
                "gateway-cert",
                "--ca-dir",
                str(ca),
                "--out-dir",
                str(gateway),
                "--days",
                str(getattr(run, "gateway_cert_days", 1)),
            ],
        ):
            subprocess.run(
                [str(cli.resolve()), "ingress-ca", *cmd],
                check=True,
                stdout=subprocess.DEVNULL,
                timeout=15,
            )
        put_secret(
            "api-runtime",
            json.dumps(
                with_fleet(
                    {
                        "environment": api,
                        "clickhouse_url": clickhouse_url,
                        "files": pem(ca, "ca.pem", "ca-key.pem"),
                        **({"worker_link_gateways": link_addresses} if private_workers else {}),
                        # CORE-02e: new secret versions are sealed through this KMS key; the
                        # organization key then only opens versions sealed before it.
                        **(
                            {"secret_kms_key_arn": outputs["org_secret_kms_key_arn"]}
                            if "org_secret_kms_key_arn" in outputs
                            else {}
                        ),
                    },
                    "api",
                )
            ),
        )
        put_secret(
            "gateway-runtime",
            json.dumps(
                {
                    "environment": {},
                    # Every relay, one per zone (hardening E15).
                    "turn_control_url": ",".join(
                        r["control_url"] for r in outputs.get("relays", {"relay": relay}).values()
                    ),
                    "files": pem(gateway, "ca.pem", "gateway.pem", "gateway-key.pem"),
                    **(
                        {"database_pool_max_conns": inputs["database"]["pool_max_conns"]}
                        if inputs.get("database")
                        else {}
                    ),
                    # Plan 24 A1: benchmark and M0 stacks answer with Server-Timing setup
                    # stages (they expose internal hop timings).
                    **(
                        {"server_timing": True}
                        if (
                            "benchmark" in inputs
                            or getattr(run, "plan", {}).get("plan31_m0") is True
                        )
                        else {}
                    ),
                    **({"capacity_wakeups": True} if inputs.get("capacity_wakeups") else {}),
                    "admission_mode": inputs.get("admission_mode", "go"),
                    **({"worker_links": True} if private_workers else {}),
                }
            ),
        )
    put_secret(
        "controller-runtime",
        json.dumps(
            with_fleet(
                {
                    "environment": {
                        **worker,
                        **launcher,
                        **clickhouse_client,
                    },
                    "clickhouse_url": clickhouse_url,
                    "instance_hourly_cost_micros": inputs["worker_hourly_cost_micros"],
                },
                "controller",
            )
        ),
    )
    put_secret("turn-control-token", secrets.token_hex(32))
    if fleet is not None:
        put_secret("nebius-runtime", fleet["secret"])
    put_secret(
        "analytics-runtime",
        json.dumps({"password_sha256": hashlib.sha256(clickhouse_password.encode()).hexdigest()}),
    )

    if fleet_files:
        with tempfile.TemporaryDirectory(prefix="sema-fleet-") as directory:
            for name, data in fleet_files.items():
                local = Path(directory) / name
                local.write_bytes(data)
                run.aws(
                    "s3", "cp", "--only-show-errors", str(local), f"s3://{bucket}/bootstrap/{name}"
                )
    for path, key in (
        (run.binary, "sema-app"),
        (rds_ca, "rds-ca.pem"),
        (clickhouse, "clickhouse.tar"),
    ):
        run.aws("s3", "cp", "--only-show-errors", str(path), f"s3://{bucket}/bootstrap/{key}")
    run.aws(
        "s3",
        "cp",
        "--only-show-errors",
        "--recursive",
        str(ROOT / "infra/migrations"),
        f"s3://{bucket}/bootstrap/migrations/",
    )

    def start(role: str, instance: str, script: str, env: dict) -> None:
        assignments = [f"export {key}={shlex.quote(str(value))}" for key, value in env.items()]
        body = (ROOT / "infra/staging" / script).read_text()
        if getattr(run, "persistent", False):
            command = persistent_boot(env, body)
        else:
            command = "\n".join([*assignments, body])
        started = time.monotonic()
        print(f"staging: booting {role}", file=sys.stderr, flush=True)
        output = run.ssm(instance, command)
        if env.get("VERIFY_IDLE_TX_DEFAULT") == "1":
            save_idle_tx_default(output, run.work / "idle-tx-default.json")
        if env.get("VERIFY_DATABASE_SETTINGS") == "1":
            filename = (
                "database-settings.json" if role == "api" else f"database-settings-{role}.json"
            )
            save_sql(output, run.work / filename, inputs["database"])
        print(
            f"staging: {role} booted in {time.monotonic() - started:.1f}s",
            file=sys.stderr,
            flush=True,
        )

    common = {
        "RUN_ID": run_id,
        "REGION": region,
        "BUCKET": bucket,
        "AGENT_SHA256": inputs["agent_sha256"],
    }
    if inputs.get("database"):
        read_provider(run)
    turn_env = {
        **common,
        "TURN_HOSTNAME": relay["hostname"],
        "TURN_PRIVATE_IP": relay["private_ip"],
        "TURN_PORT_RANGE": relay["port_range"],
        "TURN_ZONE_ID": relay["zone_id"],
    }
    analytics_env = {
        **common,
        "CLICKHOUSE_SHA256": inputs["clickhouse_sha256"],
        "SERVICE_IP": analytics["private_ip"],
    }
    gateways = sorted(name for name in outputs["services"] if name.startswith("gateway-"))
    if len(gateways) != inputs["capacity"]["gateway_count"]:
        raise ValueError("provisioned gateway count differs from the frozen staging capacity")

    def start_service(name):
        host = outputs["services"][name]
        role = outputs["services"][name].get("role") or ("gateway" if name.startswith("gateway-") else name)
        start(
            name,
            host["instance_id"],
            "service-bootstrap.sh",
            {
                **common,
                "RDS_CA_SHA256": inputs["rds_ca_sha256"],
                "DB_ADDRESS": control["db_address"],
                "DB_SECRET_ARN": control["db_secret_arn"],
                "NODE_NAME": name,
                "SERVICE_IP": host["private_ip"],
                **({"SERVICE_LOG_GROUP": log_groups[role]} if role in log_groups else {}),
                **({"VERIFY_DATABASE_SETTINGS": "1"} if inputs.get("database") else {}),
                **(
                    {"VERIFY_IDLE_TX_DEFAULT": "1"}
                    if name == "api" and getattr(run, "plan", {}).get("plan28_dispatch")
                    else {}
                ),
            },
        )

    # Analytics must be up before its clients and the API must migrate before the other roles.
    # Wait for sent commands even if one fails so teardown cannot race sibling bootstrap work.
    with ThreadPoolExecutor(max_workers=len(gateways) + 1) as pool:
        relay_ready = pool.submit(
            start, "relay", outputs["turn_instance_id"], "turn-bootstrap.sh", turn_env
        )
        second_relays = [
            pool.submit(start, name, r["instance_id"], "turn-bootstrap.sh", {
                **turn_env,
                "TURN_HOSTNAME": r["hostname"],
                "TURN_PRIVATE_IP": r["private_ip"],
            })
            for name, r in outputs.get("relays", {}).items() if name != "relay"
        ]
        pool.submit(
            start, "analytics", analytics["instance_id"], "analytics-bootstrap.sh", analytics_env
        ).result()
        start_service("api")
        relay_ready.result()
        for task in second_relays:
            task.result()
        # The API's second host (if any) starts after the first has migrated the schema.
        followers = sorted(n for n in outputs["services"] if n in ("api-b", "controller-b"))
        for task in [pool.submit(start_service, name) for name in (*gateways, "controller", *followers)]:
            task.result()
