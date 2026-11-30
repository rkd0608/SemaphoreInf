"""Admission-pin joins, uncertainty bounds and private read-only capture without listeners."""

import copy
import json
import os
import stat
import subprocess
import sys
import urllib.error
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import capacity_experiments as experiments
import capacity_observations as observations


def stamp(seconds):
    return (datetime(2026, 11, 30, tzinfo=UTC) + timedelta(seconds=seconds)).isoformat()


def fixture():
    scope = {
        "organization": "org",
        "app": "echo",
        "app_id": "app-id",
        "revision_id": "revision",
        "spec_sha256": "a" * 64,
    }
    replica = {
        "replica_id": "r",
        "revision_id": "revision",
        "agent_id": "allocation",
        "agent_epoch": 1,
        "generation": 2,
        "state": "ready",
        "capacity": 1,
        "held": 0,
        "gateway_path_healthy": True,
        "lease_live": True,
    }
    pin = {
        "session_id": "session",
        "revision_id": "revision",
        "replica_id": "r",
        "allocation_id": "allocation",
        "generation": 1,
        "state": "ended",
        "admitted_at": stamp(114),
        "started_at": stamp(115),
        "ended_at": stamp(118),
    }

    def event(seq, at, kind, name, generation=1):
        return {
            "seq": seq,
            "replica_id": "r",
            "agent_epoch": 1,
            "generation": generation,
            "kind": kind,
            "name": name,
            "at": stamp(at),
        }

    snapshot = {
        "schema_version": 1,
        **scope,
        "observed_at": stamp(130.001),
        "from": stamp(90),
        "to": stamp(200),
        "sessions": [pin],
        "replicas": [replica],
        "truncated": False,
        "events": [
            event(1, 108, "state", "starting"),
            event(2, 109, "state", "ready"),
            event(3, 110, "gateway_path", "healthy"),
            event(4, 119, "state", "recycling"),
            event(5, 121, "state", "ready", 2),
            event(6, 122, "gateway_path", "healthy", 2),
        ],
    }
    pre = copy.deepcopy(snapshot)
    pre.update(observed_at=stamp(100.001), events=[], sessions=[])
    pre["replicas"][0].update(generation=1, state="starting", gateway_path_healthy=False)
    samples = [
        {
            "client_sent_at": stamp(0),
            "client_received_at": stamp(0.002),
            "elapsed_monotonic_ms": 2,
            "evidence": pre,
        },
        {
            "client_sent_at": stamp(30),
            "client_received_at": stamp(30.002),
            "elapsed_monotonic_ms": 2,
            "evidence": snapshot,
        },
    ]
    load = {
        "started_at": stamp(10),
        "ended_at": stamp(20),
        "sessions": [
            {
                "index": 0,
                "attempt": 1,
                "session_id": "session",
                "requested_at": stamp(12),
                "ended_at": stamp(20),
            }
        ],
    }
    policy = {"max_drift_ppm": 0, "max_distance_ms": 60000, "max_wall_error_ms": 0.1}
    return load, samples, scope, policy


def result(data):
    return observations.join_readiness(*data)


def test_join_uses_admission_pin_not_current_replica_generation():
    report = result(fixture())
    assert report["ready_before_request_rate"] == 1 and report["unknown"] == 0
    row = report["sessions"][0]
    assert row["generation"] == 1 and row["agent_epoch"] == 1
    assert row["database_request_lower"] == stamp(111.999)
    assert row["database_request_upper"] == stamp(112.001)
    assert report["warm_hit_rate"] is None
    assert "slot/lease" in report["warm_hit_limit"]


def test_cold_and_boundary_samples_do_not_become_warm_hits():
    data = fixture()
    data[1][-1]["evidence"]["events"][2]["at"] = stamp(113)
    report = result(data)
    assert report["ready_after_request"] == 1 and report["ready_before_request_rate"] == 0
    data[1][-1]["evidence"]["events"][2]["at"] = stamp(112)
    report = result(data)
    assert report["unknown"] == 1 and report["ready_before_request_rate"] is None
    assert report["sessions"][0]["classification"] == "unknown_clock_overlap"


@pytest.mark.parametrize(
    "change,reason",
    [
        (lambda d: d[1][-1]["evidence"].update(truncated=True), "truncated"),
        (lambda d: d[1][-1]["evidence"].update(sessions=[]), "admission pin"),
        (lambda d: d[1][-1]["evidence"]["sessions"][0].update(generation=0), "pin is incomplete"),
        (
            lambda d: d[1][-1]["evidence"]["sessions"][0].update(revision_id="foreign"),
            "pin is incomplete",
        ),
        (lambda d: d[1][-1]["evidence"]["sessions"][0].update(allocation_id="other"), "lineage"),
        (lambda d: d[1][-1]["evidence"]["sessions"][0].update(state="connected"), "not settled"),
        (lambda d: d[1][-1]["evidence"].update(events=[]), "missing readiness"),
        (lambda d: d[1][-1]["evidence"]["events"].pop(1), "readiness transition"),
        (lambda d: d[1][-1]["evidence"]["events"][1].update(at=stamp(111)), "timeline ordering"),
        (
            lambda d: d[1][-1]["evidence"]["events"].insert(
                3,
                {
                    "seq": 4,
                    "replica_id": "r",
                    "agent_epoch": 1,
                    "generation": 1,
                    "kind": "state",
                    "name": "draining",
                    "at": stamp(113),
                },
            ),
            "invalidated",
        ),
        (lambda d: d[1][-1]["evidence"].update({"from": stamp(112)}), "inventory window"),
        (lambda d: d[0]["sessions"][0].update(requested_at=stamp(16)), "times disagree"),
    ],
)
def test_missing_stale_or_ambiguous_evidence_stays_unknown(change, reason):
    data = fixture()
    change(data)
    report = result(data)
    assert report["unknown"] == 1 and report["ready_before_request_rate"] is None
    assert reason in report["sessions"][0]["reason"], report


def test_reused_generation_in_another_epoch_is_not_guessed():
    data = fixture()
    events = data[1][-1]["evidence"]["events"]
    events.insert(
        3,
        {
            "seq": 4,
            "replica_id": "r",
            "agent_epoch": 2,
            "generation": 1,
            "kind": "gateway_path",
            "name": "healthy",
            "at": stamp(111),
        },
    )
    for i, event in enumerate(events):
        event["seq"] = i + 1
    report = result(data)
    assert "ambiguous worker epoch" in report["sessions"][0]["reason"]


@pytest.mark.parametrize(
    "change,reason",
    [
        (lambda d: d[1].pop(0), "before-and-after"),
        (lambda d: d[1].pop(), "post-load"),
        (lambda d: d[1][-1]["evidence"].update(app_id="new-incarnation"), "scope or revision"),
        (lambda d: d[1][0].update(elapsed_monotonic_ms=200), "client clock stepped"),
        (lambda d: d[1][-1]["evidence"].update(observed_at=stamp(131)), "clock bounds disagree"),
        (lambda d: d[3].update(max_distance_ms=1000), "before-and-after"),
    ],
)
def test_clock_uncertainty_is_explicit(change, reason):
    data = fixture()
    change(data)
    report = result(data)
    assert report["ready_before_request_rate"] is None
    assert reason in json.dumps(report)


def test_initial_capacity_comes_from_preload_scoped_snapshot():
    data = fixture()
    pre = data[1][0]["evidence"]
    pre["replicas"][0].update(state="ready", gateway_path_healthy=True)
    initial = result(data)["observed_initial_capacity"]
    assert initial["ready_idle_replicas"] == 1
    assert (
        initial["busy_replicas"]
        == initial["recycling_replicas"]
        == initial["foreign_replicas"]
        == 0
    )
    assert initial["evidence_ref"].startswith("sha256:")
    pre["replicas"][0]["lease_live"] = False
    assert result(data)["observed_initial_capacity"]["ready_idle_replicas"] == 0
    pre["truncated"] = True
    assert result(data)["observed_initial_capacity"] is None


def test_clock_drift_bound_and_policy_are_not_implicit_defaults():
    data = fixture()
    data[3]["max_drift_ppm"] = 500
    report = result(data)
    assert report["sessions"][0]["database_request_lower"] < stamp(111.999)
    for bad in (
        {},
        {**data[3], "max_drift_ppm": float("nan")},
        {**data[3], "max_distance_ms": True},
    ):
        with pytest.raises(ValueError, match="clock policy"):
            observations.join_readiness(*data[:3], bad)


def test_admission_response_and_client_session_identity_are_checked():
    data = fixture()
    data[0]["sessions"][0]["admitted_at"] = stamp(13)
    report = result(data)
    assert "later than the client admission response" in report["sessions"][0]["reason"]
    data[0]["sessions"][0]["admitted_at"] = stamp(14.1)
    assert result(data)["ready_before_request_rate"] == 1
    data[0]["sessions"].append(copy.deepcopy(data[0]["sessions"][0]))
    assert result(data)["unknown"] == 1


def test_join_cli_writes_reviewable_private_output_without_credentials(tmp_path):
    load, samples, scope, policy = fixture()
    source, output = tmp_path / "join-input.json", tmp_path / "joined.json"
    source.write_text(
        json.dumps(
            {"load_report": load, "samples": samples, "scope": scope, "clock_policy": policy}
        )
    )
    run = subprocess.run(
        [
            sys.executable,
            str(Path(observations.__file__)),
            "join",
            "--input",
            str(source),
            "--out",
            str(output),
        ],
        capture_output=True,
        text=True,
        env={**os.environ, "SEMA_APP_ADMIN_TOKEN": ""},
        check=False,
    )
    assert run.returncode == 0, run.stderr
    report = json.loads(output.read_text())
    assert report["ready_before_request_rate"] == 1 and report["warm_hit_rate"] is None
    assert stat.S_IMODE(output.stat().st_mode) == 0o600


def test_capacity_report_uses_collected_initial_floor_over_manual_claim():
    load, samples, scope, policy = fixture()
    controls = json.loads(
        (Path(__file__).parent / "fixtures" / "plan28-capacity-controls.json").read_text()
    )
    controls["base_workload"]["org"] = "org"
    controls["clock_policy"] = policy
    plan = experiments.make_plan(controls)
    arm = plan["arms"][0]
    load.update(
        workload_sha256=arm["workload_sha256"],
        arrival_sha256=arm["arrival_sha256"],
        usage={"clean": True},
        generator={
            "generator_bound": False,
            "skipped_arrivals": 0,
            "arrival_samples": 4,
            "arrival_lateness_p99_ms": 0,
        },
    )
    first = load["sessions"][0]
    first.update(
        outcome="ok",
        scheduled_at=stamp(12),
        admitted_at=stamp(14.1),
        planned_seconds=30,
        arrival_lateness_ms=0,
    )
    load["sessions"].extend(
        {
            "index": i,
            "attempt": 1,
            "outcome": "refused",
            "scheduled_at": stamp(12 + i),
            "requested_at": stamp(12 + i),
            "planned_seconds": 30,
            "arrival_lateness_ms": 0,
        }
        for i in range(1, 4)
    )
    observation = {
        "arm_id": arm["id"],
        "applied_spec": arm["spec"],
        "load_report": load,
        "identity": {
            "app_id": scope["app_id"],
            "revision_id": scope["revision_id"],
            "spec_digest": scope["spec_sha256"],
            "artifact_digest": "none",
            "placement": "fixture",
            "worker_epochs": [1],
            "replica_generations": [1],
        },
        "capacity_samples": samples,
        "clock_policy": policy,
        "controls_validation": {
            "native_spec_sha256": scope["spec_sha256"],
            **{k: arm[k] for k in ("workload_sha256", "arrival_sha256", "spec_file_sha256")},
        },
        "initial_capacity": {
            "ready_idle_replicas": 1,
            "busy_replicas": 0,
            "recycling_replicas": 0,
            "foreign_replicas": 0,
            "evidence_ref": "unsupported-manual-claim",
        },
    }
    report = experiments.compare(plan, [observation])["arms"][0]
    assert report["generation_readiness"]["ready_before_request_rate"] == 1
    assert report["generation_readiness"]["observed_initial_capacity"]["ready_idle_replicas"] == 0
    assert any("initial ready-idle" in problem for problem in report["problems"])
    assert report["refusal_rate"] == 0.75 and report["warm_hit_rate"] is None
    assert not any("native spec" in p or "clock policy" in p for p in report["problems"])
    observation["controls_validation"]["spec_file_sha256"] = "wrong-file"
    observation["clock_policy"] = {**policy, "max_distance_ms": 1}
    report = experiments.compare(plan, [observation])["arms"][0]
    assert any("native spec" in p for p in report["problems"])
    assert any("clock policy" in p for p in report["problems"])
    assert report["generation_readiness"]["ready_before_request_rate"] == 1
    plan["clock_policy"] = None
    observation.pop("clock_policy")
    report = experiments.compare(plan, [observation])["arms"][0]
    assert report["generation_readiness"] is None
    assert any("clock policy" in p for p in report["problems"])
    assert any("initial ready-idle" in p for p in report["problems"])


class FakeResponse:
    status = 200

    def __init__(self, raw):
        self.raw = raw

    def read(self, bound):
        return self.raw[:bound]

    def __enter__(self):
        return self

    def __exit__(self, *_):
        pass


class FakeOpener:
    def __init__(self, data):
        self.data = data
        self.requests = []

    def open(self, request, timeout):
        self.requests.append((request, timeout))
        return FakeResponse(json.dumps(self.data).encode())


def test_capture_reads_only_the_named_operator_route_without_persisting_token(tmp_path):
    _, samples, _, _ = fixture()
    opener = FakeOpener({"ok": True, "data": samples[-1]["evidence"]})
    record = observations.capture(
        "https://example.test",
        "org",
        "echo",
        stamp(90),
        stamp(200),
        "process-only-secret",
        opener=opener,
    )
    request, timeout = opener.requests[0]
    assert timeout == 10 and request.get_method() == "GET"
    assert request.full_url.startswith(
        "https://example.test/v1/operator/orgs/org/apps/echo/capacity-evidence?"
    )
    assert request.headers["Authorization"] == "Bearer process-only-secret"
    old = os.umask(0o700)
    try:
        observations.write_record(tmp_path / "sample.json", record)
    finally:
        os.umask(old)
    assert stat.S_IMODE((tmp_path / "sample.json").stat().st_mode) == 0o600
    assert "process-only-secret" not in (tmp_path / "sample.json").read_text()
    with pytest.raises(FileExistsError):
        observations.write_record(tmp_path / "sample.json", {})


@pytest.mark.parametrize(
    "api",
    [
        "http://example.test",
        "http://localhost",
        "https://user:pass@example.test",
        "https://example.test?token=x",
        "https://example.test/prefix",
        "file:///tmp/x",
    ],
)
def test_capture_rejects_unsafe_origins_before_auth_is_sent(api):
    opener = FakeOpener({})
    with pytest.raises(ValueError):
        observations.capture(api, "org", "echo", stamp(90), stamp(200), "secret", opener=opener)
    assert opener.requests == []


def test_transport_failures_and_redirects_do_not_echo_sensitive_urls():
    class Failing:
        def open(self, request, timeout):
            raise urllib.error.HTTPError(
                "https://example.test?token=secret", 403, "secret", {}, None
            )

    with pytest.raises(ValueError, match="HTTP status 403") as error:
        observations.capture(
            "https://example.test", "org", "echo", stamp(90), stamp(200), "secret", opener=Failing()
        )
    assert "secret" not in str(error.value)
    with pytest.raises(ValueError, match="redirects are refused"):
        observations._NoRedirect().redirect_request(None, None, 302, "", {}, "https://evil.test")
