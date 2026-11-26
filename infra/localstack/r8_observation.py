"""Frozen workload order and evidence mapping for the R8 observation campaign."""

import ipaddress
import json
import re

CAMPAIGN = "r8-observation-20261124"
CAMPAIGN_NAME = re.compile(r"r8-observation-[0-9]{8}(?:-[a-z0-9]+)?")
R8_WORKLOADS = {
    "gpu": ("gpu-echo", "gpu-speaches", "gpu-http-llm"),
    "cpu": (
        "mc-02-fallback",
        "mc-03-confined",
        "cold-start",
        "steady-reuse",
        "gateway-restart",
        "worker-kill",
        "cost",
    ),
}

R8_EVIDENCE = {
    "MO-01": ("gpu-echo", "gpu-speaches", "gpu-http-llm"),
    "MO-02": ("mc-02-fallback", "mc-03-confined"),
    "MO-03": ("cold-start", "steady-reuse", "gpu-echo"),
    "MO-04": ("gateway-restart", "worker-kill"),
    "MO-05": ("cost",),
    "MO-06": (),
}


def validate_lane(plan, lane, names):
    """Bind the declared observation lane, workload order, and bounded approval."""
    if lane not in R8_WORKLOADS or tuple(names) != R8_WORKLOADS[lane]:
        raise ValueError("R8 requires its exact frozen workload order")
    identity = (plan.get("r8_observation") or {}).get("campaign")
    if (
        not isinstance(identity, str)
        or not CAMPAIGN_NAME.fullmatch(identity)
        or plan.get("r8_observation")
        != {
            "campaign": identity,
            "lane": lane,
            "workloads": list(names),
        }
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
        or plan.get("budget", {}).get("envelope_usd") != 20
        or plan.get("max_wall_clock_s") != 4 * 3600
    ):
        raise ValueError("R8 requires one frozen $20 observation lane with a four-hour ceiling")
    nebius = plan["inputs"].get("nebius") or {}
    if lane == "gpu" and nebius.get("gpu") != {"type": "L40S", "count": 1}:
        raise ValueError("the R8 GPU lane requires a qualified single L40S")
    if lane == "cpu" and (nebius.get("gpu") or not nebius.get("refusing")):
        raise ValueError("the R8 CPU lane requires the frozen working and refusing placements")


def summarize_lane(names, workloads, teardown, budget_claim):
    """Index recorded, blocked, and deferred evidence without grading performance."""
    return {
        "experiments": {
            row: {
                name: workloads.get(name, {}).get("status", "not run")
                for name in needed
                if name in names
            }
            for row, needed in R8_EVIDENCE.items()
            if any(name in names for name in needed)
        },
        "invoice_reconciliation": "pending provider billing evidence",
        "audit": {"claim": budget_claim, "teardown_verified": teardown["verified_empty"]},
    }


def worker_routes(workers, group, cluster):
    """Derive exact public /32 destinations from running, attached suite workers."""
    routes = {}
    for worker in workers:
        metadata, status = worker["metadata"], worker.get("status") or {}
        labels = metadata.get("labels") or {}
        if labels.get("semaphore-cluster") != cluster or status.get("state") != "RUNNING":
            continue
        if labels.get("semaphore-allocation") != metadata.get("name"):
            raise ValueError("Nebius worker allocation label does not match its name")
        interfaces = status.get("network_interfaces") or []
        if len(interfaces) != 1 or {g["id"] for g in interfaces[0]["security_groups"]} != {group}:
            raise ValueError("Nebius worker is outside the suite worker security group")
        address = (interfaces[0].get("public_ip_address") or {}).get("address")
        if not address:
            continue
        ip = ipaddress.ip_interface(address)
        if ip.version != 4 or ip.network.prefixlen != 32 or not ip.ip.is_global:
            raise ValueError("Nebius worker must advertise a public IPv4 /32")
        routes[str(ip)] = metadata["id"]
    return routes


def sync_worker_routes(aws, *, group, run_id, port, routes):
    """Reconcile only this run's tagged TCP rules in its own gateway group."""
    filters = [
        f"Name=group-id,Values={group}",
        f"Name=tag:semaphore:run,Values={run_id}",
        "Name=tag:semaphore:purpose,Values=r8-worker-route",
    ]
    result = json.loads(aws("ec2", "describe-security-group-rules", "--filters", *filters))
    if result.get("NextToken"):
        raise RuntimeError("AWS gateway rule inventory has an unconsumed page")
    known = {}
    for rule in result["SecurityGroupRules"]:
        if (
            rule["GroupId"] != group
            or not rule["IsEgress"]
            or rule["IpProtocol"] != "tcp"
            or rule["FromPort"] != port
            or rule["ToPort"] != port
            or "CidrIpv4" not in rule
        ):
            raise ValueError("unexpected shape for an R8 worker route")
        known[rule["CidrIpv4"]] = rule["SecurityGroupRuleId"]
    changes = []
    for cidr in sorted(set(known) - routes.keys()):
        aws(
            "ec2",
            "revoke-security-group-egress",
            "--group-id",
            group,
            "--security-group-rule-ids",
            known[cidr],
        )
        changes.append({"action": "removed", "cidr": cidr, "rule_id": known[cidr]})
    for cidr in sorted(routes.keys() - known.keys()):
        permission = {
            "IpProtocol": "tcp",
            "FromPort": port,
            "ToPort": port,
            "IpRanges": [{"CidrIp": cidr}],
        }
        tags = {
            "ResourceType": "security-group-rule",
            "Tags": [
                {"Key": "semaphore:run", "Value": run_id},
                {"Key": "semaphore:purpose", "Value": "r8-worker-route"},
            ],
        }
        added = json.loads(
            aws(
                "ec2",
                "authorize-security-group-egress",
                "--group-id",
                group,
                "--ip-permissions",
                json.dumps([permission]),
                "--tag-specifications",
                json.dumps([tags]),
            )
        )
        (rule,) = added["SecurityGroupRules"]
        changes.append(
            {
                "action": "added",
                "cidr": cidr,
                "rule_id": rule["SecurityGroupRuleId"],
                "instance_id": routes[cidr],
            }
        )
    return changes
