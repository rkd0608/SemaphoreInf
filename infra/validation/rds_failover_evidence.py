"""Join an RDS PostgreSQL Multi-AZ primary transition to its staged fault window."""

import hashlib
import json
from datetime import datetime, timedelta

# DescribeEvents exposes the message and categories, without the EventBridge EventID.
COMPLETION_MESSAGES = frozenset(
    {
        "multi-az instance failover completed.",
        "a multi-az failover has completed.",
        "multi-az failover to standby complete - dns propagation may take a few minutes.",
    }
)


def _utc(value):
    instant = datetime.fromisoformat(value)
    if instant.utcoffset() != timedelta(0):
        raise ValueError("RDS failover timestamps must use UTC")
    return instant


def verify_primary_transition(raw, *, inputs, fault):
    """Require a newly recorded completion event and the planned standby becoming primary."""
    try:
        receipt = json.loads(raw)
        before, after = (receipt[name] for name in ("before", "after"))
        requested, available = (_utc(fault[key]) for key in ("requested_at", "available_at"))
        observed_before, observed_after = (_utc(row["observed_at"]) for row in (before, after))
        instance = inputs["run_id"] + "-db"
        expected_arn = f"arn:aws:rds:{inputs['region']}:{inputs['account_id']}:db:{instance}"
        arn, resource = before["DBInstanceArn"], before["DbiResourceId"]
        old_zone, standby, new_zone = (
            before["AvailabilityZone"],
            before["SecondaryAvailabilityZone"],
            after["AvailabilityZone"],
        )
        if (
            not observed_before <= requested < available <= observed_after
            or not all(
                row["DBInstanceIdentifier"] == instance
                and row["DBInstanceArn"] == arn
                and row["DbiResourceId"] == resource
                and row["Engine"] == "postgres"
                and row["MultiAZ"] is True
                and row["DBInstanceStatus"] == "available"
                for row in (before, after)
            )
            or not all(
                isinstance(value, str) and value for value in (arn, resource, old_zone, standby)
            )
            or arn != expected_arn
            or old_zone == standby
            or new_zone != standby
        ):
            raise ValueError("RDS snapshots do not show the pinned instance moving to its standby")
        events = [
            (event, _utc(event["Date"]))
            for event in receipt["events"]
            if (
                event.get("SourceIdentifier") == instance
                and event.get("SourceArn") == arn
                and event.get("SourceType") == "db-instance"
                and "failover" in event.get("EventCategories", [])
                and event.get("Message", "").strip().casefold() in COMPLETION_MESSAGES
            )
        ]
        completed = [event for event, date in events if requested <= date <= observed_after]
        if not completed:
            raise ValueError("RDS has no matching failover completion event in the fault window")
    except (TypeError, KeyError, AttributeError) as error:
        raise ValueError("Malformed RDS failover evidence") from error
    return {
        "status": "verified",
        "instance": instance,
        "previous_primary_az": old_zone,
        "new_primary_az": new_zone,
        "completion_events": completed,
        "receipt_sha256": hashlib.sha256(raw).hexdigest(),
    }
