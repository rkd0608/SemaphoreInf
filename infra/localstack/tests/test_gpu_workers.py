"""GPU checks require observations and keep simulated evidence explicitly labelled."""

import copy
import json
import sys
from pathlib import Path
from types import SimpleNamespace

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import gpu_workers as gpu
import pytest
from gpu_workers import judge


def evidence():
    return {
        "environment": "simulated",
        "catalog_placement": "nebius-l40s",
        "preflight": {
            "passed": True,
            "gpu_uuid": "GPU-device",
            "cdi_uuid": "GPU-device",
            "profile_sha256": "a" * 64,
            "agent_sha256": "b" * 64,
            "image_id": "image",
        },
        "pins": {"profile_sha256": "a" * 64, "agent_sha256": "b" * 64, "image_id": "image"},
        "worker": {
            "placement": "project-e00fixture/eu-north1/vpcsubnet-e00fixture",
            "id": "worker",
            "gpu": {"gpus": [{"name": "NVIDIA L40S", "mem_total_mib": 46068}]},
        },
        "speech": {
            "transcript": "This is a recorded sentence.",
            "session_id": "session",
            "first_output_ms": 200,
            "worker_id": "worker",
            "configured_cuda": True,
            "gpu_before": {"worker": "worker", "mem_used_mib": 0},
            "gpu_during": {"worker": "worker", "mem_used_mib": 900, "util_pct": 0},
        },
        "cycles": [
            {
                "before": {"worker": "worker", "generation": n, "mem_used_mib": 200},
                "during": {"worker": "worker", "mem_used_mib": 1224},
                "after": {"worker": "worker", "generation": n + 1, "mem_used_mib": 200},
                "fresh_samples": True,
            }
            for n in range(1, 4)
        ],
        "timing_pairs": [{"session_id": "session", "client_ms": 20, "gateway_ms": 3}],
        "reconciled": True,
    }


def test_simulated_success_is_labelled_and_missing_observations_fail():
    e = evidence()
    assert all(c["pass"] for c in judge(e).values())
    assert all(c["environment"] == "simulated" for c in judge(e).values())
    assert all(not c["pass"] for c in judge({}).values())
    for field, check in (
        ("cycles", "GPU-03"),
        ("speech", "GPU-02"),
        ("timing_pairs", "GPU-04"),
        ("preflight", "GPU-01"),
    ):
        broken = copy.deepcopy(e)
        del broken[field]
        assert not judge(broken)[check]["pass"]


def test_wrong_device_stale_samples_no_restart_empty_text_and_bad_timing_fail():
    for field, mutate, check in (
        ("preflight", lambda v: v.update(cdi_uuid="other"), "GPU-01"),
        ("speech", lambda v: v.update(transcript="  "), "GPU-02"),
        ("speech", lambda v: v["gpu_during"].update(mem_used_mib=0), "GPU-02"),
        ("cycles", lambda v: v[0].update(fresh_samples=False), "GPU-03"),
        ("cycles", lambda v: v[0]["after"].update(generation=1), "GPU-03"),
        ("cycles", lambda v: v[0]["after"].update(mem_used_mib=1200), "GPU-03"),
        ("timing_pairs", lambda v: v[0].update(client_ms=50), "GPU-04"),
    ):
        e = evidence()
        mutate(e[field])
        assert not judge(e)[check]["pass"]


def test_h100_check_requires_h100_device_placement_and_bake():
    e = evidence()
    e["catalog_placement"] = "nebius-h100"
    e["pins"]["gpu_type"] = e["preflight"]["gpu_type"] = "H100"
    assert not judge(e)["GPU-01"]["pass"]
    e["worker"]["gpu"]["gpus"] = [{"name": "NVIDIA H100 80GB HBM3", "mem_total_mib": 81559}]
    assert all(check["pass"] for check in judge(e).values())
    e["preflight"]["gpu_type"] = "L40S"
    assert not judge(e)["GPU-01"]["pass"]


@pytest.mark.parametrize("missing_during", [False, True])
def test_simulated_lifecycle_drives_three_recycles_and_labels_every_check(
    tmp_path, monkeypatch, missing_during
):
    e = evidence()
    observations = []

    def sample(generation, used):
        return {
            "worker": "worker",
            "generation": generation,
            "mem_used_mib": used,
            "detail": e["worker"],
        }

    observations.append(sample(1, 200))
    for generation in range(1, 4):
        observations += [sample(generation, 1224), sample(generation + 1, 200)]
    if missing_during:
        observations[1] = None
    observed = iter(observations)

    def observe(*args, **kwargs):
        sample = next(observed)
        if sample is None:
            raise TimeoutError("GPU observation was missing")
        return sample

    monkeypatch.setattr(gpu, "snapshot", observe)
    monkeypatch.setattr(gpu.time, "sleep", lambda _: None)
    reader = SimpleNamespace(get=lambda path: (200, {"timing": {"first_response_ms": 3}}))
    monkeypatch.setattr(gpu, "reader_for", lambda run: reader)
    stack = SimpleNamespace(
        gpu_evidence_environment="simulated",
        allocations=lambda: [{"allocation_id": "worker", "placement": "nebius-l40s"}],
        integrity=lambda: {"open_sessions": 0, "held_slots": 0, "duplicate_live_refs": 0},
        runner=SimpleNamespace(
            inputs={
                "r7_preflight": e["preflight"],
                "agent_sha256": "b" * 64,
                "nebius": {"gpu_profile_sha256": "a" * 64, "image_id": "image"},
            }
        ),
    )
    run = SimpleNamespace(
        stack=stack, outcome={"steps": {}}, dir=tmp_path, observation_only=missing_during
    )
    run.deploy = lambda **kw: None
    run.begin = run.end = lambda: None

    def load(label, **kw):
        path = tmp_path / (label + ".json")
        path.write_text(
            json.dumps(
                {
                    "sessions": [
                        {"session_id": label, "outcome": "ok", "timing": {"matched_echo_ms": 20}}
                    ],
                    "usage": {},
                }
            )
        )
        run.outcome.setdefault("load_reports", []).append(str(path))

    run.load = load
    gpu.echo_lifecycle(run)
    assert len(run.outcome["gpu_evidence"]["cycles"]) == 3
    assert len(run.outcome["gpu_evidence"]["timing_pairs"]) == 3
    assert set(run.outcome["checks"]) >= {"GPU-01", "GPU-03", "GPU-04"}
    for name in ("GPU-01", "GPU-03", "GPU-04"):
        assert run.outcome["checks"][name] == {
            "pass": name != "GPU-03" or not missing_during,
            "environment": "simulated",
        }


def test_r7_stops_after_release_failure_before_the_next_gpu_fixture(tmp_path, monkeypatch):
    import workloads

    calls = []

    class FakeRun:
        def __init__(self, suite, name, result, **kwargs):
            self.dir = tmp_path
            self.outcome = result

        checkpoint = workloads.Run.checkpoint

        def release(self):
            raise RuntimeError("worker remained live")

    stack = SimpleNamespace(sampler=lambda: None, reset_database_statistics=lambda: None)
    monkeypatch.setattr(workloads, "Run", FakeRun)
    monkeypatch.setattr(workloads, "prepare_workload", lambda stack: {})
    monkeypatch.setitem(workloads.WORKLOADS, "gpu-echo", lambda run: calls.append("echo"))
    monkeypatch.setitem(workloads.WORKLOADS, "gpu-speaches", lambda run: calls.append("speech"))
    stack.faults = frozenset()
    outcome = {}
    workloads.run_suite(stack, ["gpu-echo", "gpu-speaches"], outcome)
    assert calls == ["echo"]
    assert outcome["aborted_after"] == "gpu-echo"
    assert outcome["workloads"]["gpu-echo"]["status"] == "failed"


def test_weightless_streaming_deploy_does_not_upload_an_absent_artifact(tmp_path):
    from workloads import Run

    spec = tmp_path / "spec.json"
    spec.write_text(json.dumps({"protocol": "http_stream"}))
    calls = []

    def api(*args):
        calls.append(args)
        return {"active_revision_id": "revision", "token": "fixture-token"}

    def cli(*args):
        raise AssertionError("an artifact-free spec must not request artifact upload")

    def prepare(*args):
        raise AssertionError("an artifact-free spec must not enroll artifact preparation")

    stack = SimpleNamespace(api=api, cli=cli, assets=tmp_path, prepare=prepare)
    run = SimpleNamespace(
        org="org",
        app="app",
        fixture=None,
        kind="http_stream",
        stack=stack,
        suite=SimpleNamespace(publish=lambda kind: ("proof", "image")),
        spec=lambda **kwargs: spec,
        outcome={"steps": {}},
        keys={},
    )
    Run.deploy(run, warm=1, max_replicas=1, wait=False)
    assert "--artifact" not in calls[0]


class _StarvedPlacementStack:
    """A stack whose required placement never offers a slot (R7 s5-20261123-1556-a3bc).

    The controller log holds the slot-bound warning the scaler emits since 2026-11-23;
    the app status never reaches one slot.
    """

    def __init__(
        self,
        log_lines=(
            'level=WARN msg="revision or app slot bound fully held; '
            'demand waiting for a live worker" cluster=fleet-nebius app=gpuecho '
            "revision=rev_875d679c",
        ),
        fail=False,
    ):
        self.lines, self.fail = list(log_lines), fail
        self.boot_allowance_s = 0

    def status(self):
        return {"available_slots": 0, "runtime": {}}

    def api(self, *args):
        return {"available_slots": 0, "runtime": {}}

    def log_matches(self, component, text):
        if self.fail:
            raise TimeoutError("ssm")
        return [line for line in self.lines if text in line]

    def allocations(self):
        return []


def _starved_run(stack):
    from workloads import Run

    run = Run.__new__(Run)
    run.stack = stack
    run.suite = SimpleNamespace(org="org_gpuecho")
    run.app = "gpuecho"
    run._org = "org_gpuecho"
    return run


def test_a_starved_gpu_echo_run_names_the_controllers_slot_bound_reason():
    """The starved warm start self-diagnoses: the timeout carries the controller's warn."""

    run = _starved_run(_StarvedPlacementStack())
    pattern = r"gpuecho did not reach 1 slots.*slot bound fully held.*app=gpuecho"
    with pytest.raises(TimeoutError, match=pattern):
        run.wait_slots(1, timeout=0)


def test_starved_failure_snapshot_includes_the_slot_bound_journal():
    """failure_evidence keeps the warn lines, instead of R7's three empty arrays."""
    run = _starved_run(_StarvedPlacementStack())
    journal = run.failure_snapshot()["controller_journal"]
    assert "slot bound fully held" in journal
    assert "app=gpuecho" in journal["slot bound fully held"][0]


def test_a_starved_run_without_a_readable_journal_keeps_the_plain_timeout():
    """A log read failure must not change the workload's own error."""
    run = _starved_run(_StarvedPlacementStack(fail=True))
    with pytest.raises(TimeoutError, match="gpuecho did not reach 1 slots in 0s$"):
        run.wait_slots(1, timeout=0)


@pytest.mark.parametrize("name", ("gpu-echo", "mc-03-confined"))
def test_observation_keeps_waiting_beyond_the_fixture_slot_timeout(monkeypatch, name):
    import workloads

    now = 0

    def sleep(seconds):
        nonlocal now
        now += seconds

    monkeypatch.setattr(workloads.time, "monotonic", lambda: now)
    monkeypatch.setattr(workloads.time, "sleep", sleep)
    run = _starved_run(_StarvedPlacementStack())
    run.name = name
    run.observation_only = True
    run.stack.seconds_left = lambda: 6 - now
    run.status = lambda: {"available_slots": int(now >= 4)}
    assert run.wait_slots(1, timeout=1) == {"available_slots": 1}
    assert now == 4

    run.status = lambda: {"available_slots": 0}
    with pytest.raises(TimeoutError, match="before the observation window ended"):
        run.wait_slots(1, timeout=1)
    assert now == 6


def test_r7_deploys_wait_long_enough_for_the_first_artifact_copy(tmp_path):
    """The R7 wait carries the placement copy (ADR-112): 1800s, not the 600s default."""
    from workloads import Run

    recorded = {}

    def wait_slots(slots, timeout):
        recorded["wait"] = (slots, timeout)
        return {}

    spec = tmp_path / "spec.json"
    spec.write_text("{}")  # no artifacts: nothing uploaded, nothing prepared

    def publish(_kind):
        return "proof", "image"

    def api_stub(*args, **kwargs):
        return {}

    def make():
        return SimpleNamespace(
            org="org", fixture=None, kind="websocket", app="app", keys={},
            outcome={"steps": {}}, spec=lambda **kw: spec, suite=SimpleNamespace(publish=publish),
            effective_scaling=lambda warm, max_replicas: (warm, max_replicas),
            wait_slots=wait_slots,
            stack=SimpleNamespace(cli=api_stub, prepare=api_stub, assets=None,
                                  api=lambda *a, **k: {"active_revision_id": "rev", "token": "t"}),
        )

    fake = make()
    fake.app, fake.fixture = "gpuecho", "gpu_echo"
    Run.deploy(fake, warm=1, max_replicas=1, placement=["nebius"], wait_timeout_s=1800)
    assert recorded["wait"][1] == 1800
    # The default stays 600 for every other workload.
    Run.deploy(make(), warm=1, max_replicas=1)
    assert recorded["wait"][1] == 600
