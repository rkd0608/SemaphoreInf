"""Plan 25 D6: frozen database limits and credential-free effective-setting receipts."""

import json
import re
import tempfile

# The parameters infra/terraform/staging/data.tf sets in the run's parameter group.
CONTRACT_PARAMETERS = frozenset(
    {"max_connections", "shared_preload_libraries", "track_activities", "track_io_timing"}
)


def database_contract(settings, database_class, gateway_count, wakeups=False):
    """Count all appdir pools and optional dedicated LISTEN connections."""
    if not isinstance(database_class, str) or not re.fullmatch(
        r"db\.[mr][a-z0-9]+\.[a-z0-9]+", database_class
    ):
        raise ValueError("D6 requires an explicit non-burstable db.m* or db.r* database_class")
    if not isinstance(settings, dict) or set(settings) != {
        "pool_max_conns",
        "max_connections",
        "headroom",
    }:
        raise ValueError("topology.database requires pool_max_conns, max_connections and headroom")
    for key, lower, upper in (
        ("pool_max_conns", 10, 100),
        ("max_connections", 50, 1000),
        ("headroom", 16, 500),
    ):
        if type(settings[key]) is not int or not lower <= settings[key] <= upper:
            raise ValueError(f"D6 {key} must be an integer from {lower} to {upper}")
    services = {
        role: {
            "count": count,
            "main": settings["pool_max_conns"],
            "renewal": 2,
            "listener": int(role == "gateway" and wakeups),
        }
        for role, count in (("api", 1), ("controller", 1), ("gateway", gateway_count))
    }
    total = sum(s["count"] * (s["main"] + s["renewal"] + s["listener"]) for s in services.values())
    if total + settings["headroom"] > settings["max_connections"]:
        raise ValueError("D6 service connections plus headroom exceed max_connections")
    return {
        "schema_version": 1,
        **settings,
        "database_class": database_class,
        "services": services,
        "service_connections": total,
        "diagnostics": {
            "database_insights_mode": "standard",
            "performance_insights": True,
            "retention_days": 7,
            "shared_preload_libraries": "pg_stat_statements",
            "track_io_timing": True,
        },
    }


def validate_database(plan):
    """Recompute the budget and refuse drift between runtime, topology and Terraform."""
    inputs = plan["inputs"]
    contract = inputs.get("database")
    if contract is None:
        if plan.get("plan31_m0") is True:
            raise ValueError("M0 requires the D6 topology.database freeze contract")
        if inputs.get("terraform", {}).get("postgres_diagnostics"):
            raise ValueError("D6 Terraform settings require a database contract")
        return
    tf = inputs["terraform"]
    expected = database_contract(
        {k: contract.get(k) for k in ("pool_max_conns", "max_connections", "headroom")},
        tf.get("postgres_instance_class"),
        inputs["capacity"]["gateway_count"],
        inputs.get("capacity_wakeups", False),
    )
    if (
        contract != expected
        or tf.get("postgres_diagnostics") is not True
        or tf.get("postgres_max_connections") != contract["max_connections"]
    ):
        raise ValueError("D6 database budget and Terraform settings differ")


def validate_sql(observed, contract):
    """Require server settings and an actual readable extension, never defaults alone."""
    required = {
        "database": "sema",
        "role": "sema",
        "max_connections": contract["max_connections"],
        "main_pool_max_conns": contract["pool_max_conns"],
        "renewal_pool_max_conns": 2,
        "track_activities": True,
        "track_io_timing": True,
        "statements_usable": True,
    }
    if any(
        observed.get(k) != v or type(observed.get(k)) is not type(v) for k, v in required.items()
    ):
        raise ValueError("D6 effective PostgreSQL settings differ from the frozen contract")
    pending = observed.get("pending_restart")
    if type(pending) is not list or any(type(name) is not str for name in pending):
        raise ValueError("D6 requires the pending-restart parameter list")
    # Only a parameter this contract sets must already be in effect. RDS may report its own
    # parameters as pending (17.12: unix_socket_permissions on a fresh instance); those stay
    # in the receipt but are not judged.
    if waiting := sorted(CONTRACT_PARAMETERS.intersection(pending)):
        raise ValueError(f"D6 contract parameters await a database restart: {waiting}")
    if "pg_stat_statements" not in observed.get("shared_preload_libraries", []):
        raise ValueError("D6 pg_stat_statements is not preloaded")
    reserved = observed.get("reserved_connections")
    if type(reserved) is not int or reserved < 0 or reserved + 16 > contract["headroom"]:
        raise ValueError(
            "D6 headroom must cover reserved connections plus 16 operator/diagnostic connections"
        )
    return observed


def save_sql(output, path, contract):
    """Save one verified numeric setting receipt from bounded bootstrap output."""
    prefix = "SEMA_DATABASE_SETTINGS="
    lines = [line[len(prefix) :] for line in output.splitlines() if line.startswith(prefix)]
    if len(lines) != 1:
        raise ValueError("D6 requires exactly one effective database readback")
    observed = validate_sql(json.loads(lines[0]), contract)
    path.write_text(json.dumps(observed, indent=2) + "\n")


def read_provider(run):
    """Validate the actual instance and attached parameter group, not desired inputs."""
    previous = sorted(run.work.glob("database-settings*.json"))
    provider_path = run.work / "database-provider.json"
    if provider_path.is_file():
        previous.append(provider_path)
    if previous:
        archive = tempfile.mkdtemp(prefix="previous-database-readback-", dir=run.work)
        for path in previous:
            path.rename(f"{archive}/{path.name}")
    contract = run.inputs["database"]
    identity = f"{run.run_id}-db"
    response = json.loads(
        run.aws("rds", "describe-db-instances", "--db-instance-identifier", identity)
    )
    rows = response.get("DBInstances", [])
    if len(rows) != 1:
        raise ValueError("D6 requires one exact database instance readback")
    db = rows[0]
    expected = {
        "DBInstanceIdentifier": identity,
        "DBInstanceClass": contract["database_class"],
        "Engine": "postgres",
        "EngineVersion": run.inputs["terraform"]["postgres_version"],
        "DBInstanceStatus": "available",
        "MultiAZ": True,
        "PubliclyAccessible": False,
        "PerformanceInsightsEnabled": True,
        "PerformanceInsightsRetentionPeriod": 7,
        "DatabaseInsightsMode": "standard",
    }
    if any(db.get(k) != v for k, v in expected.items()):
        raise ValueError("D6 live RDS settings differ from the frozen database contract")
    groups = db.get("DBParameterGroups")
    if groups != [{"DBParameterGroupName": identity, "ParameterApplyStatus": "in-sync"}]:
        raise ValueError("D6 requires the frozen database parameter group in-sync")
    if db.get("PendingModifiedValues"):
        raise ValueError("D6 database has pending modifications")
    observed = {
        **expected,
        "DBParameterGroups": groups,
        "PendingModifiedValues": db.get("PendingModifiedValues", {}),
    }
    (run.work / "database-provider.json").write_text(json.dumps(observed, indent=2) + "\n")
    return observed


def read_attached(run):
    """Refresh server and provider readback before an attached M0 invocation loads."""
    read_provider(run)
    services = run.outputs["services"]
    names = sorted(n for n in services if n in ("api", "controller") or n.startswith("gateway-"))
    if (
        not {"api", "controller"} <= set(names)
        or len(names) != 2 + run.inputs["database"]["services"]["gateway"]["count"]
    ):
        raise ValueError("D6 live service count differs from the frozen budget")
    for name in names:
        output = run.ssm(
            services[name]["instance_id"],
            """set -eu
observed=$(systemd-run --quiet --pipe --wait --collect \\
  --property=EnvironmentFile=/run/semaphore-service/service.env \\
  /opt/semaphore/sema-app db-settings)
printf 'SEMA_DATABASE_SETTINGS=%s\\n' "$observed"
""",
        )
        filename = "database-settings.json" if name == "api" else f"database-settings-{name}.json"
        save_sql(output, run.work / filename, run.inputs["database"])
