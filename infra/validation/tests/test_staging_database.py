"""D6 budget and readback fail closed without contacting a provider."""

import json
from types import SimpleNamespace

import pytest
from staging_database import (
    database_contract,
    read_attached,
    read_provider,
    save_sql,
    validate_database,
    validate_sql,
)


def contract(wakeups=False):
    return database_contract(
        {"pool_max_conns": 10, "max_connections": 200, "headroom": 32}, "db.m6i.large", 2, wakeups
    )


def sql_settings():
    return {
        "database": "sema",
        "role": "sema",
        "max_connections": 200,
        "main_pool_max_conns": 10,
        "renewal_pool_max_conns": 2,
        "reserved_connections": 3,
        "track_activities": True,
        "track_io_timing": True,
        "statements_usable": True,
        "pending_restart": [],
        "shared_preload_libraries": ["pg_stat_statements"],
    }


def runner(tmp_path):
    db = {
        "DBInstanceIdentifier": "s5-test-db",
        "DBInstanceClass": "db.m6i.large",
        "Engine": "postgres",
        "EngineVersion": "17.10",
        "DBInstanceStatus": "available",
        "MultiAZ": True,
        "PubliclyAccessible": False,
        "PerformanceInsightsEnabled": True,
        "PerformanceInsightsRetentionPeriod": 7,
        "DatabaseInsightsMode": "standard",
        "DBParameterGroups": [
            {"DBParameterGroupName": "s5-test-db", "ParameterApplyStatus": "in-sync"}
        ],
        "PendingModifiedValues": {},
    }
    calls = []

    def aws(*args):
        calls.append(args)
        return json.dumps({"DBInstances": [db]})

    def ssm(instance, command):
        calls.append((instance, command))
        return "SEMA_DATABASE_SETTINGS=" + json.dumps(sql_settings())

    return SimpleNamespace(
        inputs={"database": contract(), "terraform": {"postgres_version": "17.10"}},
        work=tmp_path,
        run_id="s5-test",
        aws=aws,
        ssm=ssm,
        outputs={
            "services": {
                n: {"instance_id": f"i-{n}"}
                for n in ("api", "controller", "gateway-a", "gateway-b")
            }
        },
        db=db,
        calls=calls,
    )


def test_budget_counts_renewal_and_dedicated_listener_separately():
    assert contract()["service_connections"] == 48
    assert contract(True)["service_connections"] == 50
    assert contract(True)["services"]["gateway"] == {
        "count": 2,
        "main": 10,
        "renewal": 2,
        "listener": 1,
    }


@pytest.mark.parametrize(
    "key,value",
    [("pool_max_conns", True), ("pool_max_conns", 9), ("max_connections", 50), ("headroom", 15)],
)
def test_budget_refuses_invalid_or_overcommitted_limits(key, value):
    settings = {"pool_max_conns": 10, "max_connections": 200, "headroom": 32, key: value}
    with pytest.raises(ValueError):
        database_contract(settings, "db.m6i.large", 2)


def test_m0_cannot_freeze_the_legacy_database_or_drifted_runtime_budget():
    plan = {"plan31_m0": True, "inputs": {"terraform": {}, "capacity": {"gateway_count": 2}}}
    with pytest.raises(ValueError, match="M0 requires"):
        validate_database(plan)
    with pytest.raises(ValueError, match="non-burstable"):
        database_contract({}, "db.t4g.medium", 2)
    plan["inputs"].update(
        database=contract(),
        terraform={
            "postgres_instance_class": "db.m6i.large",
            "postgres_diagnostics": True,
            "postgres_max_connections": 200,
        },
    )
    validate_database(plan)
    plan["inputs"]["capacity_wakeups"] = True
    with pytest.raises(ValueError, match="differ"):
        validate_database(plan)


@pytest.mark.parametrize(
    "key,value",
    [
        ("max_connections", 100),
        ("main_pool_max_conns", 11),
        ("renewal_pool_max_conns", 1),
        ("track_activities", False),
        ("track_io_timing", False),
        ("statements_usable", False),
        ("pending_restart", ["max_connections"]),
        ("reserved_connections", 20),
        ("shared_preload_libraries", []),
        ("role", "other"),
    ],
)
def test_effective_settings_must_match_the_contract(key, value):
    observed = sql_settings()
    observed[key] = value
    with pytest.raises(ValueError):
        validate_sql(observed, contract())


@pytest.mark.parametrize(
    "pending",
    [["shared_preload_libraries"], ["track_io_timing", "unix_socket_permissions"]],
)
def test_pending_restart_of_a_contract_parameter_still_fails(pending):
    observed = {**sql_settings(), "pending_restart": pending}
    with pytest.raises(ValueError, match="restart"):
        validate_sql(observed, contract())


def test_provider_managed_pending_restart_is_recorded_not_fatal():
    # RDS PostgreSQL 17.12 reports its own unix_socket_permissions as pending a restart on a
    # fresh instance (M0 2026-12-14); the contract never sets it, so its value is not judged.
    observed = {**sql_settings(), "pending_restart": ["unix_socket_permissions"]}
    receipt = validate_sql(observed, contract())
    assert receipt["pending_restart"] == ["unix_socket_permissions"]


def test_missing_or_duplicate_marker_never_writes_a_receipt(tmp_path):
    path = tmp_path / "receipt.json"
    marker = "SEMA_DATABASE_SETTINGS=" + json.dumps(sql_settings())
    for output in ("", marker + "\n" + marker):
        with pytest.raises(ValueError, match="exactly one"):
            save_sql(output, path, contract())
        assert not path.exists()
    save_sql("boot\n" + marker, path, contract())
    assert json.loads(path.read_text()) == sql_settings()


@pytest.mark.parametrize(
    "key,value",
    [
        ("DBInstanceClass", "db.t4g.medium"),
        ("DatabaseInsightsMode", "advanced"),
        ("PerformanceInsightsEnabled", False),
        ("DBInstanceStatus", "modifying"),
        (
            "DBParameterGroups",
            [{"DBParameterGroupName": "s5-test-db", "ParameterApplyStatus": "pending-reboot"}],
        ),
        ("PendingModifiedValues", {"DBInstanceClass": "db.t4g.medium"}),
    ],
)
def test_provider_readback_cannot_substitute_desired_settings(tmp_path, key, value):
    run = runner(tmp_path)
    run.db[key] = value
    with pytest.raises(ValueError):
        read_provider(run)
    assert not (tmp_path / "database-provider.json").exists()


def test_attach_refreshes_both_receipts_from_the_same_stack(tmp_path):
    run = runner(tmp_path)
    read_attached(run)
    assert run.calls[0] == (
        "rds",
        "describe-db-instances",
        "--db-instance-identifier",
        "s5-test-db",
    )
    assert run.calls[1][0] == "i-api" and "db-settings" in run.calls[1][1]
    assert len(run.calls) == 5
    assert (tmp_path / "database-settings-gateway-b.json").is_file()
    assert json.loads((tmp_path / "database-settings.json").read_text()) == sql_settings()
    saved = json.loads((tmp_path / "database-provider.json").read_text())
    assert saved["DBInstanceClass"] == "db.m6i.large"
    assert saved["DatabaseInsightsMode"] == "standard"


def test_failed_refresh_archives_old_receipts_instead_of_reusing_them(tmp_path):
    run = runner(tmp_path)
    (tmp_path / "database-provider.json").write_text('{"old":true}')
    (tmp_path / "database-settings.json").write_text('{"old":true}')
    run.db["DBInstanceStatus"] = "modifying"
    with pytest.raises(ValueError):
        read_attached(run)
    assert not (tmp_path / "database-provider.json").exists()
    assert not (tmp_path / "database-settings.json").exists()
    assert len(list(tmp_path.glob("previous-database-readback-*/database-settings.json"))) == 1
