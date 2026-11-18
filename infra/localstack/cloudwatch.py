"""CloudWatch metrics for a staging run window: RDS, the load balancer, every instance.

One GetMetricData call per group, at 60 s, summarised as average and maximum over the window.
EC2 basic monitoring reports every 5 minutes, so short windows may have no instance points;
the summary then says so rather than inventing a value.
"""

from __future__ import annotations

import json
from datetime import timedelta

RDS = (
    ("CPUUtilization", "Average"),
    ("DatabaseConnections", "Maximum"),
    ("ReadLatency", "Average"),
    ("WriteLatency", "Average"),
    ("FreeableMemory", "Minimum"),
)
LOAD_BALANCER = (
    ("TargetResponseTime", "Average"),
    ("RequestCount", "Sum"),
    ("HTTPCode_ELB_5XX_Count", "Sum"),
    ("HTTPCode_Target_5XX_Count", "Sum"),
    ("ActiveConnectionCount", "Sum"),
)
INSTANCE = (("CPUUtilization", "Average"), ("CPUCreditBalance", "Minimum"))


def query(namespace, metric, stat, dimensions):
    """One GetMetricData query for a metric and statistic at 60 s."""
    return {
        "MetricStat": {
            "Metric": {
                "Namespace": namespace,
                "MetricName": metric,
                "Dimensions": [{"Name": k, "Value": v} for k, v in dimensions.items()],
            },
            "Period": 60,
            "Stat": stat,
        },
        "ReturnData": True,
    }


def fetch(runner, labelled, start, end):
    """Run labelled queries; return {label: {avg, max, points}}."""
    queries = []
    for index, (label, body) in enumerate(labelled.items()):
        queries.append({"Id": f"m{index}", "Label": label, **body})
    out = {}
    for offset in range(0, len(queries), 400):
        reply = json.loads(
            runner.aws(
                "cloudwatch",
                "get-metric-data",
                "--start-time",
                (start - timedelta(minutes=1)).isoformat(),
                "--end-time",
                (end + timedelta(minutes=1)).isoformat(),
                "--metric-data-queries",
                json.dumps(queries[offset : offset + 400]),
            )
        )
        for result in reply["MetricDataResults"]:
            values = result.get("Values") or []
            out[result["Label"]] = (
                {
                    "avg": round(sum(values) / len(values), 4),
                    "max": round(max(values), 4),
                    "points": len(values),
                }
                if values
                else "no data points in the window"
            )
    return out


def load_balancer_dimension(runner):
    """The public load balancer's CloudWatch dimension (app/<name>/<id>)."""
    group = runner.outputs["target_groups"]["public-gateway"]
    described = json.loads(
        runner.aws("elbv2", "describe-target-groups", "--target-group-arns", group)
    )
    arn = described["TargetGroups"][0]["LoadBalancerArns"][0]
    return arn.split(":loadbalancer/", 1)[1]


def collect(runner, staging, start, end):
    """Every group's metrics; a group that fails is reported, not raised."""
    labelled = {}
    database = {"DBInstanceIdentifier": f"{runner.run_id}-db"}
    for metric, stat in RDS:
        labelled[f"rds {metric} ({stat})"] = query("AWS/RDS", metric, stat, database)
    try:
        balancer = {"LoadBalancer": load_balancer_dimension(runner)}
        for metric, stat in LOAD_BALANCER:
            labelled[f"alb {metric} ({stat})"] = query("AWS/ApplicationELB", metric, stat, balancer)
    except (RuntimeError, KeyError, IndexError) as error:
        balancer_error = str(error)[-200:]
    else:
        balancer_error = None
    instances = {name: node["instance_id"] for name, node in runner.outputs["services"].items()}
    instances["turn"] = runner.outputs["turn_instance_id"]
    for row in staging.enroller.handled.values():
        if row.get("instance_id"):
            instances[f"worker {row['allocation_id'][-8:]}"] = row["instance_id"]
    for name, instance in instances.items():
        for metric, stat in INSTANCE:
            labelled[f"ec2 {name} {metric} ({stat})"] = query(
                "AWS/EC2", metric, stat, {"InstanceId": instance}
            )
    try:
        out = fetch(runner, labelled, start, end)
    except RuntimeError as error:
        return {"error": str(error)[-300:]}
    if balancer_error:
        out["alb"] = f"unavailable: {balancer_error}"
    return out
