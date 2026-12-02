"""RDS primary transition proof against recorded API response shapes."""

import json

import pytest
from rds_failover_evidence import read_database, read_events, verify_primary_transition

INPUTS = {"run_id": "s5-fixture", "region": "us-east-1", "account_id": "012345678901"}
FAULT = {"requested_at": "2026-11-30T19:00:00Z", "available_at": "2026-11-30T19:01:00Z"}
ARN = "arn:aws:rds:us-east-1:012345678901:db:s5-fixture-db"


@pytest.fixture
def failover():
    snapshot = {
        "DBInstanceIdentifier": "s5-fixture-db",
        "DBInstanceArn": ARN,
        "DbiResourceId": "db-FIXTURE",
        "DBInstanceStatus": "available",
        "Engine": "postgres",
        "MultiAZ": True,
    }
    return {
        "before": {
            **snapshot,
            "observed_at": "2026-11-30T18:59:00Z",
            "AvailabilityZone": "us-east-1a",
            "SecondaryAvailabilityZone": "us-east-1b",
        },
        "after": {
            **snapshot,
            "observed_at": "2026-11-30T19:02:00Z",
            "AvailabilityZone": "us-east-1b",
            "SecondaryAvailabilityZone": "us-east-1a",
        },
        "events": [
            {
                "Date": "2026-11-30T19:00:45Z",
                "SourceIdentifier": "s5-fixture-db",
                "SourceArn": ARN,
                "SourceType": "db-instance",
                "EventCategories": ["failover"],
                "Message": "Multi-AZ instance failover completed.",
            }
        ],
    }


def test_rds_failover_identifies_the_standby_that_became_primary(failover):
    result = verify_primary_transition(json.dumps(failover).encode(), inputs=INPUTS, fault=FAULT)
    assert result["previous_primary_az"] == "us-east-1a"
    assert result["new_primary_az"] == "us-east-1b"
    assert result["completion_events"] == failover["events"]


def test_collector_preserves_provider_fields_and_reads_the_exact_event_window(failover):
    instance = "s5-fixture-db"
    database = {**failover["before"], "Endpoint": {"Address": "fixture.invalid"}}
    events = failover["events"]

    def aws(*args, timeout):
        assert timeout == 10
        if args[1] == "describe-db-instances":
            assert args[2:] == ("--db-instance-identifier", instance)
            return json.dumps({"DBInstances": [database]})
        assert args[2:] == (
            "--source-type",
            "db-instance",
            "--source-identifier",
            instance,
            "--start-time",
            FAULT["requested_at"],
            "--end-time",
            "2026-11-30T19:03:00Z",
        )
        return json.dumps({"Events": events})

    assert read_database(aws, instance, timeout=10)["Endpoint"] == database["Endpoint"]
    failover["events_through"] = "2026-11-30T19:03:00Z"
    events[0]["Date"] = "2026-11-30T19:02:30Z"
    assert (
        read_events(
            aws, instance, start=FAULT["requested_at"], end=failover["events_through"], timeout=10
        )
        == events
    )
    assert (
        verify_primary_transition(json.dumps(failover).encode(), inputs=INPUTS, fault=FAULT)[
            "completion_events"
        ]
        == events
    )


@pytest.mark.parametrize(
    "defect",
    [
        "wrong_resource",
        "wrong_arn",
        "same_zone",
        "stale",
        "reboot",
        "no_events",
        "wrong_event_source",
        "early_snapshot",
    ],
)
def test_rds_available_is_insufficient_without_an_independent_transition(failover, defect):
    if defect == "wrong_resource":
        failover["after"]["DbiResourceId"] = "db-DIFFERENT"
    if defect == "wrong_arn":
        failover["before"]["DBInstanceArn"] = failover["after"]["DBInstanceArn"] = ARN.replace(
            "012345678901", "000000000000"
        )
    if defect == "same_zone":
        failover["after"]["AvailabilityZone"] = failover["before"]["AvailabilityZone"]
    if defect == "stale":
        failover["events"][0]["Date"] = "2026-11-30T18:59:59Z"
    if defect == "reboot":
        failover["events"][0]["Message"] = "DB instance restarted."
    if defect == "no_events":
        failover["events"] = []
    if defect == "wrong_event_source":
        failover["events"][0]["SourceArn"] = ARN + "-other"
    if defect == "early_snapshot":
        failover["after"]["observed_at"] = "2026-11-30T19:00:15Z"
    with pytest.raises(ValueError):
        verify_primary_transition(json.dumps(failover).encode(), inputs=INPUTS, fault=FAULT)
