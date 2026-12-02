"""Execute paired arms against a simulated native target and real evidence joins."""

import copy
import gzip
import hashlib
import json
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from capacity_execution import (
    SuiteCapacityDriver,
    bind_controls,
    execute,
    ready_floor,
    stamp,
    validate_template,
)
from capacity_experiments import digest, encoded, make_plan
from test_capacity_experiments import controls


def plan():
    value = controls()
    value["base_workload"]["org"] = "org"
    value["base_spec"]["recycle"] = "reuse"
    value["cohorts"] = [{"name": "short", "duration_ms": 1, "sessions": 2, "interval_ms": 1}]
    value["observation_tail_ms"] = 0
    value["clock_policy"] = {"max_drift_ppm": 100, "max_distance_ms": 1000, "max_wall_error_ms": 10}
    return make_plan(value)


def template(tmp_path):
    value = controls()
    value["execution_order"] = "floor_grouped"
    value["cohorts"] = [{"name": "short", "duration_ms": 1, "sessions": 2, "interval_ms": 1}]
    value["observation_tail_ms"] = 0
    value["clock_policy"] = {"max_drift_ppm": 100, "max_distance_ms": 5000, "max_wall_error_ms": 10}
    value["base_spec"]["recycle"] = "reuse"
    (tmp_path / "websocket-spec.json").write_bytes(encoded(value["base_spec"]))
    value["base_spec"].update(name="$APP", image="$IMAGE")
    value["base_workload"].update(app="$APP", org="$ORG", gateway_url="$GATEWAY")
    return {"fixture": "websocket", "controls": value}


def test_template_expands_identities_and_retains_all_offered_controls(tmp_path):
    config = template(tmp_path)
    assert len(validate_template(config, tmp_path, 2, 7200)["arms"]) == 4
    expanded = bind_controls(
        config,
        app="echo",
        org="org",
        gateway="ws://owned/ws",
        image="example.invalid/fixture@sha256:" + "a" * 64,
    )
    assert expanded["cohorts"] == config["controls"]["cohorts"]
    assert config["controls"]["base_spec"]["name"] == "$APP"
    with pytest.raises(ValueError, match="topology"):
        validate_template(config, tmp_path, 1, 7200)
    with pytest.raises(ValueError, match="budget"):
        validate_template(config, tmp_path, 2, 1)
    config["controls"]["base_spec"]["command"] = ["changed"]
    with pytest.raises(ValueError, match="pinned fixture"):
        validate_template(config, tmp_path, 2, 7200)


class Driver:
    """Keep exact controls and synthesize only native timing/replica responses."""

    def __init__(self, fault=None):
        """Choose one failure boundary for cleanup tests."""
        self.fault = fault
        self.calls, self.pins = [], []
        self.active = False

    def validate(self, arm, spec, workload, output):
        """Mirror the CLI's exact-file digest binding."""
        self.calls.append("validate")
        assert spec.read_bytes() == encoded(arm["spec"])
        assert workload.read_bytes() == encoded(arm["workload"])
        result = {
            key: arm[key] for key in ("workload_sha256", "arrival_sha256", "spec_file_sha256")
        }
        result["native_spec_sha256"] = digest(arm["spec"])
        if self.fault == "validation":
            result["workload_sha256"] = "wrong"
        output.write_bytes(encoded(result))
        return result

    def empty(self):
        """Require release before the next application."""
        self.calls.append("empty")
        assert not self.active
        return []

    def apply(self, arm, path):
        """Advance the revision while preserving app identity."""
        self.calls.append("apply")
        self.arm, self.active, self.pins = arm, True, []
        self.ready = stamp()
        if self.fault == "apply":
            raise RuntimeError("lost response")

    def identity(self, evidence):
        """Return an observed artifact and placement shared by the arms."""
        return {"artifact_digest": "none", "placement": ["local"]}

    def sample(self, start):
        """Bracket a complete, scoped native snapshot."""
        if self.fault == "sample":
            raise RuntimeError("snapshot unavailable")
        sent = stamp()
        replicas, events = [], []
        for i in range(self.arm["spec"]["scaling"]["min_warm"]):
            rid = "r" + str(i)
            replicas.append(
                {
                    "replica_id": rid,
                    "revision_id": self.arm["id"],
                    "agent_id": "a" + str(i),
                    "agent_epoch": 1,
                    "generation": 1,
                    "state": "ready",
                    "capacity": 1,
                    "held": 0,
                    "gateway_path_healthy": True,
                    "lease_live": True,
                }
            )
            for seq, kind, name in ((1, "state", "ready"), (2, "gateway_path", "healthy")):
                events.append(
                    {
                        "seq": seq,
                        "replica_id": rid,
                        "agent_epoch": 1,
                        "generation": 1,
                        "kind": kind,
                        "name": name,
                        "at": self.ready,
                    }
                )
        if self.fault == "floor":
            replicas[0]["held"] = 1
        evidence = {
            "schema_version": 1,
            "organization": "org",
            "app": "echo",
            "app_id": "same-app",
            "revision_id": self.arm["id"],
            "spec_sha256": digest(self.arm["spec"]),
            "observed_at": stamp(),
            "from": start,
            "to": stamp(),
            "sessions": copy.deepcopy(self.pins),
            "replicas": replicas,
            "events": events,
            "truncated": False,
        }
        if self.fault == "incarnation" and self.arm["extra_warm_floor"]:
            evidence["app_id"] = "recreated-app"
        return {
            "client_sent_at": sent,
            "client_received_at": stamp(),
            "elapsed_monotonic_ms": 0.1,
            "evidence": evidence,
        }

    def load(self, arm, path, output):
        """Return all offered attempts with settled usage and native pins."""
        self.calls.append("load")
        if self.fault == "load":
            raise RuntimeError("generator failed")
        start = datetime.now(UTC)
        sessions = []
        for i, arrival in enumerate(arm["workload"]["arrivals"]):
            time.sleep(0.003)
            requested = stamp()
            time.sleep(0.001)
            admitted = stamp()
            time.sleep(0.001)
            ended = stamp()
            sid = arm["id"] + "-s" + str(i)
            sessions.append(
                {
                    "index": i,
                    "attempt": 1,
                    "session_id": sid,
                    "outcome": "ok",
                    "scheduled_at": (
                        start + timedelta(milliseconds=arrival["offset_ms"])
                    ).isoformat(),
                    "requested_at": requested,
                    "admitted_at": admitted,
                    "planned_seconds": arrival["duration_ms"] / 1000,
                    "arrival_lateness_ms": 0,
                }
            )
            self.pins.append(
                {
                    "session_id": sid,
                    "revision_id": arm["id"],
                    "replica_id": "r0",
                    "allocation_id": "a0",
                    "generation": 1,
                    "state": "ended",
                    "admitted_at": admitted,
                    "ended_at": ended,
                }
            )
        result = {
            "sessions": sessions,
            "workload_sha256": arm["workload_sha256"],
            "arrival_sha256": arm["arrival_sha256"],
            "started_at": start.isoformat(),
            "ended_at": stamp(),
            "usage": {"clean": self.fault != "usage"},
            "generator": {
                "generator_bound": False,
                "skipped_arrivals": 0,
                "arrival_samples": len(sessions),
                "arrival_lateness_p99_ms": 0,
            },
        }
        output.write_bytes(encoded(result))
        return result

    def release(self):
        """Release even when load/application raised."""
        self.calls.append("release")
        self.active = False
        if self.fault == "release":
            raise RuntimeError("unverified release")
        return {"verified_at": stamp(), "last_status": {"verified": True}}


def test_execute_joins_all_four_arms_without_inventing_costs(tmp_path):
    driver = Driver()
    result = execute(plan(), driver, tmp_path / "run", sample_interval_s=0.001)
    assert all(row["waiting_comparable"] for row in result["pairs"])
    assert not any(row["comparable"] for row in result["pairs"])
    assert driver.calls[:4] == ["validate"] * 4
    assert driver.calls.count("release") == 4
    assert not driver.active
    observations = json.loads((tmp_path / "run/observations.json").read_text())
    for row in observations:
        archive = tmp_path / "run" / row["raw_snapshot_archive"]["file"]
        assert (
            hashlib.sha256(archive.read_bytes()).hexdigest()
            == row["raw_snapshot_archive"]["sha256"]
        )
        with gzip.open(archive, "rt") as records:
            raw = [json.loads(line) for line in records]
        assert len(raw) >= 2 and all(record["evidence"]["events"] for record in raw)
        assert any(record.get("clock_only") for record in row["capacity_samples"])


@pytest.mark.parametrize(
    "fault", ["validation", "apply", "floor", "load", "release", "usage", "incarnation", "sample"]
)
def test_execute_stops_and_keeps_cleanup_evidence(tmp_path, fault):
    driver = Driver(fault)
    out = tmp_path / "run"
    with pytest.raises((ValueError, RuntimeError)):
        execute(plan(), driver, out, sample_interval_s=0.001)
    if fault == "validation":
        assert "apply" not in driver.calls
    else:
        assert "release" in driver.calls
        assert driver.calls.count("apply") == (2 if fault == "incarnation" else 1)
        rows = json.loads((out / "observations.json").read_text())
        assert rows[-1]["status"] == "failed"


@pytest.mark.parametrize("artifact", [None, "manifest-digest"])
def test_native_driver_stages_while_suspended_then_resumes_and_promotes(
    tmp_path, monkeypatch, artifact
):
    from types import SimpleNamespace

    import workloads

    calls = []
    suspended = [False]

    def api(*args):
        calls.append(args[:2])
        if args[:2] == ("app", "resume"):
            suspended[0] = False
        if args[:2] == ("deployment", "stage"):
            return {"id": "op", "revision_id": "r2"}
        return {"active_revision_id": "r1", "token": "private-memory-key"}

    def prepare(*args):
        # The real preparation-job query excludes admission_mode='suspended'.
        assert not suspended[0], "preparation requested while suspended"
        calls.append(("artifact", "prepare"))

    monkeypatch.setattr(workloads, "promote", lambda *a: calls.append(("deployment", "promote")))
    run = SimpleNamespace(
        app="echo",
        org="org",
        keys={},
        outcome={},
        wait_slots=lambda *a, **kw: None,
        stack=SimpleNamespace(
            api=api,
            run_id="run",
            prepare=prepare,
            boot_allowance_s=0,
            seconds_left=lambda: 600,
        ),
    )
    driver = SuiteCapacityDriver(run, image_proof=tmp_path / "proof.json", artifact_id=artifact)
    state = {
        "revision_id": "r1",
        "replicas": [
            {
                "state": "ready",
                "held": 0,
                "lease_live": True,
                "gateway_path_healthy": True,
                "revision_id": "r1",
            }
        ],
    }
    monkeypatch.setattr(driver, "sample", lambda start: {"evidence": state})
    driver.apply(plan()["arms"][0], tmp_path / "one.app.json")
    suspended[0] = True
    state["revision_id"] = "r2"
    state["replicas"] = [dict(state["replicas"][0], revision_id="r2") for _ in range(2)]
    driver.apply(plan()["arms"][1], tmp_path / "two.app.json")
    assert calls.index(("deployment", "stage")) < calls.index(("app", "resume"))
    assert calls.index(("app", "resume")) < calls.index(("deployment", "promote"))
    driver.apply(plan()["arms"][1], tmp_path / "same.app.json")
    assert calls.count(("deployment", "stage")) == 1
    assert calls.count(("app", "resume")) == 2


def test_native_driver_refuses_a_foreign_gateway_before_loading(tmp_path):
    from types import SimpleNamespace

    run = SimpleNamespace(
        app="echo",
        org="org",
        stack=SimpleNamespace(
            origin="https://owned.invalid",
            max_workers=2,
        ),
    )
    with pytest.raises(ValueError, match="controls differ"):
        SuiteCapacityDriver(run, image_proof="proof").validate(
            plan()["arms"][0], tmp_path / "spec", tmp_path / "workload", tmp_path / "validation"
        )


def test_native_driver_reserves_release_time_before_starting_load(tmp_path):
    from types import SimpleNamespace

    run = SimpleNamespace(outcome={}, stack=SimpleNamespace(seconds_left=lambda: 100))
    with pytest.raises(TimeoutError, match="release"):
        SuiteCapacityDriver(run, image_proof="proof").load(
            plan()["arms"][0], tmp_path / "workload", tmp_path / "result"
        )


@pytest.mark.parametrize("state", ["terminated", "failed", "absent", "ready", "terminating"])
def test_native_empty_guard_uses_runtime_terminal_states_and_fresh_release(state):
    from types import SimpleNamespace

    rows = [{"allocation_id": "old", "app": "echo", "state": state}]
    run = SimpleNamespace(
        app="echo",
        stack=SimpleNamespace(allocations=lambda: rows),
        status=lambda: {},
        release_status=lambda _: {"verified": True},
    )
    driver = SuiteCapacityDriver(run, image_proof="proof")
    driver.deployed = True
    if state not in ("terminated", "failed", "absent"):
        with pytest.raises(RuntimeError, match="fleet"):
            driver.empty()
    else:
        assert driver.empty() == rows
        run.release_status = lambda _: {"verified": False}
        with pytest.raises(RuntimeError, match="release"):
            driver.empty()


@pytest.mark.parametrize("fault", [None, "load"])
def test_registered_capacity_handler_executes_and_records_bound_template(
    tmp_path, monkeypatch, fault
):
    from types import SimpleNamespace

    import capacity_execution
    import gpu_workers

    config = template(tmp_path)
    driver = Driver(fault)
    monkeypatch.setattr(capacity_execution, "SuiteCapacityDriver", lambda *a, **kw: driver)
    run = SimpleNamespace(
        dir=tmp_path,
        app="echo",
        org="org",
        outcome={},
        stack=SimpleNamespace(
            assets=tmp_path,
            max_workers=2,
            origin="http://127.0.0.1:9999",
            seconds_left=lambda: 7200,
            runner=SimpleNamespace(plan={"plan28_capacity": config}),
        ),
        suite=SimpleNamespace(
            publish=lambda fixture: ("proof", "example.invalid/f@sha256:" + "a" * 64)
        ),
        begin=lambda: None,
        end=lambda: None,
        checkpoint=lambda: None,
    )
    if fault:
        with pytest.raises(RuntimeError):
            gpu_workers.GPU_WORKLOADS["bench-capacity"](run)
        assert run.outcome["capacity_comparison"]["status"] == "failed"
        assert driver.calls.count("release") == 1
        return
    gpu_workers.GPU_WORKLOADS["bench-capacity"](run)
    assert run.outcome["capacity_comparison"]["template_sha256"] == digest(config)
    assert all(pair["waiting_comparable"] for pair in run.outcome["capacity_comparison"]["pairs"])
    assert driver.calls.count("release") == 4


def test_staging_entry_point_requires_frozen_capacity_controls(tmp_path, monkeypatch, capsys):
    import staging_suite

    path = tmp_path / "plan.json"
    path.write_text(json.dumps({"kind": "aws-staging-suite"}))
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "suite",
            "--plan",
            str(path),
            "--artifacts",
            str(tmp_path),
            "--workload",
            "bench-capacity",
        ],
    )
    with pytest.raises(SystemExit) as error:
        staging_suite.main()
    assert error.value.code == 2
    assert "frozen capacity controls" in capsys.readouterr().err


def test_archive_finalization_error_still_releases_the_fleet(tmp_path, monkeypatch):
    import capacity_execution

    real_open = gzip.open

    class BrokenClose:
        def __init__(self, *args, **kwargs):
            self.stream = real_open(*args, **kwargs)

        def write(self, value):
            return self.stream.write(value)

        def close(self):
            self.stream.close()
            raise OSError("simulated archive finalization failure")

    monkeypatch.setattr(capacity_execution.gzip, "open", BrokenClose)
    driver = Driver()
    with pytest.raises(RuntimeError, match="archive"):
        execute(plan(), driver, tmp_path / "run", sample_interval_s=0.001)
    assert driver.calls.count("release") == 1
    assert not driver.active


def test_floor_refuses_old_revision_capacity_until_rollout_converges():
    arm = plan()["arms"][0]
    evidence = {"revision_id": "new", "replicas": []}
    replica = {
        "state": "ready",
        "held": 0,
        "lease_live": True,
        "gateway_path_healthy": True,
        "revision_id": "old",
    }
    evidence["replicas"] = [replica]
    assert not ready_floor(evidence, arm)
    replica["revision_id"] = "new"
    assert ready_floor(evidence, arm)
    evidence["replicas"].append(dict(replica, revision_id="old"))
    assert not ready_floor(evidence, arm)


def test_floor_grouped_schedule_retains_exact_paired_controls():
    value = controls()
    paired = make_plan(value)
    value["execution_order"] = "floor_grouped"
    grouped = make_plan(value)
    assert [arm["extra_warm_floor"] for arm in grouped["arms"]] == sorted(
        arm["extra_warm_floor"] for arm in paired["arms"]
    )
    assert {arm["id"]: arm for arm in grouped["arms"]} == {arm["id"]: arm for arm in paired["arms"]}
    value["execution_order"] = "unknown"
    with pytest.raises(ValueError, match="execution_order"):
        make_plan(value)
