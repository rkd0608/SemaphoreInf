"""R8 records comparison misses and limits gateway rules to owned workers."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import gpu_workers
import workloads
from r8_observation import R8_WORKLOADS, sync_worker_routes, validate_lane, worker_routes


@pytest.mark.parametrize("campaign", ("r8-observation-20261124", "r8-observation-20261125"))
def test_fresh_campaign_preserves_the_bounded_gpu_lane(campaign):
    workloads = R8_WORKLOADS["gpu"]
    plan = {
        "r8_observation": {"campaign": campaign, "lane": "gpu", "workloads": list(workloads)},
        "maximum_attempts": 1,
        "no_retries": True,
        "budget": {"envelope_usd": 20},
        "max_wall_clock_s": 14400,
        "inputs": {"nebius": {"gpu": {"type": "L40S", "count": 1}}},
    }
    validate_lane(plan, "gpu", workloads)
    plan["r8_observation"]["campaign"] = "../different-campaign"
    with pytest.raises(ValueError, match="one frozen"):
        validate_lane(plan, "gpu", workloads)


def test_gpu_timing_miss_stays_in_the_observation(monkeypatch):
    """The same check still fails in a qualification run."""
    monkeypatch.setattr(gpu_workers, "judge", lambda evidence: {"GPU-04": {"pass": False}})
    run = SimpleNamespace(observation_only=True, outcome={})
    gpu_workers.finalize(run, {"timing_pairs": [1]}, ("GPU-04",))
    assert run.outcome["checks"]["GPU-04"]["pass"] is False
    run.observation_only = False
    with pytest.raises(RuntimeError, match="GPU-04"):
        gpu_workers.finalize(run, {}, ("GPU-04",))


def test_observation_continues_after_blocked_gpu_case_without_retry(monkeypatch):
    """Keep independent cases after a blocked case and preserve partial status."""
    calls = []

    def attempt(suite, stack, name, result, **kwargs):
        calls.append(name)
        assert kwargs["observation_only"] and kwargs["attempt"] == 1
        result["status"] = "blocked" if name == "gpu-echo" else "observed"

    monkeypatch.setattr(workloads, "prepare_workload", lambda stack: {})
    monkeypatch.setattr(workloads, "run_workload", attempt)
    outcome = {}
    workloads.run_suite(
        SimpleNamespace(faults=frozenset()),
        ("gpu-echo", "gpu-speaches"),
        outcome,
        observation_only=True,
    )
    assert calls == ["gpu-echo", "gpu-speaches"]
    assert outcome["status"] == "partial"


def test_routes_require_matching_run_security_group_and_public_host_address():
    """A replacement worker is identified by its own live run and exact NIC."""
    worker = {
        "metadata": {
            "name": "worker",
            "id": "instance",
            "labels": {"semaphore-allocation": "worker", "semaphore-cluster": "cluster"},
        },
        "status": {
            "state": "RUNNING",
            "network_interfaces": [
                {
                    "security_groups": [{"id": "owned"}],
                    "public_ip_address": {"address": "89.169.123.226/32"},
                }
            ],
        },
    }
    assert worker_routes([worker], "owned", "other") == {}
    assert worker_routes([worker], "owned", "cluster") == {"89.169.123.226/32": "instance"}
    with pytest.raises(ValueError, match="security group"):
        worker_routes([worker], "other", "cluster")
    worker["status"]["network_interfaces"][0]["public_ip_address"]["address"] = "10.0.0.1/32"
    with pytest.raises(ValueError, match="public IPv4"):
        worker_routes([worker], "owned", "cluster")


def test_route_sync_revokes_stale_and_creates_only_verified_exact_destination():
    """Confirm the exact scope sent to AWS and retain the changed rule IDs."""
    calls = []

    def aws(*args):
        calls.append(args)
        if args[1] == "describe-security-group-rules":
            return json.dumps(
                {
                    "SecurityGroupRules": [
                        {
                            "GroupId": "sg-owned",
                            "IsEgress": True,
                            "IpProtocol": "tcp",
                            "FromPort": 18443,
                            "ToPort": 18443,
                            "CidrIpv4": "89.169.123.225/32",
                            "SecurityGroupRuleId": "sgr-stale",
                        }
                    ]
                }
            )
        if args[1] == "authorize-security-group-egress":
            assert json.loads(args[args.index("--ip-permissions") + 1]) == [
                {
                    "IpProtocol": "tcp",
                    "FromPort": 18443,
                    "ToPort": 18443,
                    "IpRanges": [{"CidrIp": "89.169.123.226/32"}],
                }
            ]
            return json.dumps({"SecurityGroupRules": [{"SecurityGroupRuleId": "sgr-replacement"}]})
        return "{}"

    changes = sync_worker_routes(
        aws,
        group="sg-owned",
        run_id="r8-owned",
        port=18443,
        routes={"89.169.123.226/32": "instance"},
    )
    assert "Name=group-id,Values=sg-owned" in calls[0]
    assert "Name=tag:semaphore:run,Values=r8-owned" in calls[0]
    assert calls[1][-1] == "sgr-stale"
    assert [change["action"] for change in changes] == ["removed", "added"]
