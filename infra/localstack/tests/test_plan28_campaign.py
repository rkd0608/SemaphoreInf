"""Check that the draft cannot promote scoped rehearsal evidence to hosted results."""

import json
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

import pytest
from database_fixture import write_database_fixture
from rs01_fixture import write_rs01_fixture

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign
from plan28_lifecycle import RECYCLE_STEPS


def write_timing_fixture(run, outcome):
    failed_phases = ["validation", "artifact_upload"]
    ready_phases = [*failed_phases, "api_deploy", "wait_for_ready"]
    identity = {
        "app": "echo",
        "app_id": "app1",
        "artifact_id": "weights1",
        "revision_id": "rev1",
        "spec_sha256": "spec1",
    }
    for name, phases, status in (
        ("deploy-transfer-failed.json", failed_phases, "failed"),
        ("deploy-ready.json", ready_phases, "ready"),
        ("deploy-unchanged.json", ready_phases, "ready"),
    ):
        trace = {
            "schema_version": 1,
            "attempt_id": "deploy_" + status,
            "org_id": "org1",
            "app": "echo",
            "outcome": status,
            "elapsed_seconds": 2.1,
            "phases": [
                {
                    "name": phase,
                    "started_seconds": index / 2,
                    "seconds": 0.5,
                    "outcome": "failed" if status == "failed" and index == 1 else "complete",
                }
                for index, phase in enumerate(phases)
            ],
        }
        if status == "ready":
            trace.update(identity, ready_seconds=2.0, attempt_id="deploy_" + name)
            if name == "deploy-ready.json":
                trace["phases"][1:1] = [
                    {
                        "name": phase,
                        "started_seconds": started,
                        "seconds": duration,
                        "outcome": "complete",
                        **({"parent": "image_prepare"} if child else {}),
                    }
                    for phase, started, duration, child in (
                        ("registry_credential", 0.125, 0.125, False),
                        ("image_prepare", 0.25, 0.25, False),
                        ("image_build", 0.25, 0.125, True),
                        ("image_publish", 0.375, 0.125, True),
                    )
                ]
                trace["phases"][0]["seconds"] = 0.125
        elif outcome == "timing_failed_ready":
            trace["ready_seconds"] = 2.0
        (run / name).write_text(json.dumps(trace))
    sample = {
        **identity,
        "cohort": "build_publish_local_weights",
        "image": "127.0.0.1:1234/sema/org1/echo@sha256:fixture",
        "base_image": "fixture-image",
        "registry": "127.0.0.1:1234",
        "upload_parts": 2,
        "upload_bytes": 48,
        "placement": "local_process",
        "organization": "org1",
        "allocation_id": "deploy-worker",
        "session_id": "deploy-session",
        "preparation_job_id": "job1",
        "replica_id": "deploy-replica",
        "generation": 1,
        "agent_epoch": 1,
        "rejected_transfer_bytes": 23,
        "fixture_delay_s": 0.2,
        "acceptance_s": 1.5,
        "preparation_start_s": 1.5,
        "preparation_end_s": 1.8,
        "image_prefetch_end_s": 1.9,
        "serving_observed_s": 2.0,
        "cli_exit_s": 2.2,
        "probe_start_s": 2.3,
        "probe_send_s": 2.4,
        "first_useful_s": 2.5 if outcome == "timing_too_fast" else 2.7,
        "acceptance_to_first_useful_s": 1.0 if outcome == "timing_too_fast" else 1.2,
        "worker": {
            "allocation_id": "deploy-worker",
            "organization": "org1",
            "app": "echo",
            "revision": "other" if outcome == "timing_unrelated_worker" else "rev1",
            "agent_epoch": 1,
            "artifact_verified_epoch": 1,
            "launch": {"milestones": [{"name": "admittable"}], "admittable_seconds": 0.1},
            "replicas": [
                {
                    "replica_id": "deploy-replica",
                    "generation": 1,
                    "agent_epoch": 1,
                    "gateway_path_healthy": True,
                    "native_probe_verified": True,
                    "starts": [
                        {
                            "kind": "cold_start",
                            "generation": 1,
                            "outcome": "admittable",
                            "ready_seconds": 0.1,
                            "admittable_seconds": 0.2,
                            "steps": [
                                {"name": "application_startup", "seconds": 0.1},
                                {"name": "gateway_path_probe", "seconds": 0.1},
                            ],
                        }
                    ],
                }
            ],
        },
    }
    (run / "deploy-to-useful.json").write_text(json.dumps(sample))
    for name, data in {
        "deploy-redeployments.json": {
            "app_id": "app1",
            "image": sample["image"],
            "changed_file_size": 36,
            "unchanged": {
                "allocation_id": "deploy-worker",
                "revision_id": "rev1",
                "artifact_id": "weights1",
                "generation": 2,
                "session_id": "repeat",
                "upload_bytes": 0,
                "upload_parts": 0,
                "cli_exit_s": 2.2,
                "first_useful_s": 2.5,
            },
            "changed": {
                "allocation_id": "changed-worker",
                "revision_id": "rev2",
                "artifact_id": "weights2",
                "session_id": "changed",
                "upload_parts": 1,
                "upload_bytes": 72 if outcome == "timing_reuploaded_unchanged_file" else 36,
                "upload_end_s": 0.1,
                "stage_end_s": 0.2,
                "promotion_end_s": 5,
                "first_useful_s": 5.3,
            },
        },
        "deploy-changed-upload.json": {"artifact_id": "weights2", "complete": True},
        "deploy-changed-stage.json": {
            "data": {"id": "op1", "state": "staged", "revision_id": "rev2"}
        },
        "deploy-changed-promote.json": {
            "data": {"id": "op1", "state": "promoted", "revision_id": "rev2"}
        },
    }.items():
        (run / name).write_text(json.dumps(data))


def write_fault_fixture(run):
    (run / "controller-resources.jsonl").write_text(
        "\n".join(json.dumps({"pid": pid}) for pid in (125, 126))
    )
    (run / "gateway-resources.jsonl").write_text(
        "\n".join(json.dumps({"pid": pid}) for pid in (123, 124))
    )
    (run / "worker-path-faults.jsonl").write_text(
        "\n".join(
            json.dumps({"Test": "TestPgDockerWorkerPathFaults" + suffix, "Action": "pass"})
            for suffix in ("", "/dial", "/link")
        )
    )
    for mode in ("dial", "link"):
        worker = {
            "allocation_id": "fault-" + mode,
            "revision": "fault-rev",
            "agent_epoch": 1,
            "artifact_verified_epoch": 1,
        }
        row = {
            "mode": mode,
            "organization": "org1",
            "app": "echo",
            "app_id": "fault-app",
            "revision_id": "fault-rev",
            "artifact_id": "artifact",
            "image": "image",
            "spec_sha256": "spec",
            "allocation_id": worker["allocation_id"],
            "replica_id": "fault-replica-" + mode,
            "generation": 1,
            "worker": worker,
            "replacement_allocation_id": "replacement-" + mode,
            "replacement_replica_id": "replacement-replica-" + mode,
            "replacement_generation": 1,
            "replacement_worker": {**worker, "allocation_id": "replacement-" + mode},
            "gateway_epoch_before": 1,
            "gateway_epoch_after": 2,
            "crash_epoch_before": 3,
            "crash_epoch_after": 4,
            "crash_recovery_s": 1,
            "crash_state_before_rejoin": "connected",
            "crash_pid": 123 if mode == "dial" else 124,
            "crash_last_renewed_at": "2026-11-30T00:00:01Z",
            "recycled_generation": 2,
            "restart_recovery_s": 1,
            "worker_loss_recovery_s": 2,
            "orphan_containers_removed": 1,
            "lost_inner_cleanup": "unobserved",
            "settlement_rechecks": 3,
        }
        for prefix in ("", "replacement_"):
            row[prefix + "worker"]["replicas"] = [
                {
                    "replica_id": row[prefix + "replica_id"],
                    "agent_epoch": 1,
                    "generation": 1,
                    "gateway_path_healthy": True,
                }
            ]
        row["recycled_worker"] = {
            **worker,
            "replicas": [{**worker["replicas"][0], "generation": 2}],
        }
        for key, prefix, epoch, reason in (
            ("restart_session", "", 1, "gateway_shutdown"),
            ("restart_recovery_session", "", 2, "closed"),
            ("crash_session", "", 3, "gateway_lost"),
            ("crash_recovery_session", "", 4, "closed"),
            ("worker_loss_session", "", 4, "replica_lost"),
            ("replacement_session", "replacement_", 4, "closed"),
        ):
            session = {
                "session_id": mode + key,
                "state": "ended",
                "allocation_id": row[prefix + "allocation_id"],
                "replica_id": row[prefix + "replica_id"],
                "generation": 2 if key in ("crash_recovery_session", "worker_loss_session") else 1,
                "org_revision_id": "fault-rev",
                "gateway_epoch": epoch,
                "end_reason": reason,
                "tenant_id": "org1",
                "app": "echo",
                "started_at": "2026-11-30T00:00:00Z",
                "ended_at": "2026-11-30T00:00:01Z",
            }
            usage = {
                k: session[k]
                for k in ("session_id", "replica_id", "started_at", "ended_at", "tenant_id", "app")
            }
            row[key] = {"session": session, "usage": {**usage, "reason": reason}}
        live = {**row["crash_recovery_session"]["session"], "state": "connected", "ended_at": None}
        snapshot = {
            "session": live,
            "replica": {
                "replica_id": row["replica_id"],
                "agent_epoch": 1,
                "generation": 2,
                "state": "ready",
                "held": 1,
            },
            "allocation": {
                "allocation_id": row["allocation_id"],
                "state": "running",
                "provider_ref": "local-ref",
            },
            "usage_rows": 0,
        }
        row["controller_restart"] = {
            "id": "fault-controller-" + mode,
            "pid": 125 if mode == "dial" else 126,
            "epoch_before": 1,
            "epoch_process": 2,
            "epoch_after": 3,
            "stale_release_fenced": True,
            "stale_renewal_fenced": True,
            "provider_creates": 1,
            "provider_terminations": 0,
            "verified_echoes": 3,
            "recovery_s": 0.1,
            **{key: json.loads(json.dumps(snapshot)) for key in ("before", "after_kill", "after")},
            "release": {
                "allocation_id": row["replacement_allocation_id"],
                "state": "terminated",
                "inner_cleanup": "confirmed",
                "release_reason": "operator",
                "controller_id": "fault-controller-" + mode,
                "controller_epoch": 3,
            },
        }
        (run / f"worker-path-faults-{mode}.json").write_text(json.dumps(row))


def test_draft_preserves_all_cases():
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    assert [case["id"] for case in report["cases"]] == list(campaign.CASE_PHASES)
    assert {
        case["id"] for case in report["cases"] if case["local_rehearsal"]["status"] == "pending"
    } == {*campaign.PREPARED_SCOPE, "P28-LOAD", *campaign.PRODUCT_SCOPES}
    assert all(case["hosted"]["status"] == "blocked" for case in report["cases"])
    assert report["launch_ready"] is False


@pytest.mark.parametrize(
    "mutation", ["drop", "reorder", "duplicate", "launch", "hosted_result", "delivery_assertion"]
)
def test_draft_refuses_coverage_or_launch_changes(mutation):
    draft = json.loads(campaign.DRAFT.read_bytes())
    if mutation == "drop":
        draft["cases"].pop()
    if mutation == "reorder":
        draft["cases"][5], draft["cases"][8] = draft["cases"][8], draft["cases"][5]
    if mutation == "duplicate":
        draft["cases"][-1] = draft["cases"][-2]
    if mutation == "launch":
        draft["launch_ready"] = True
    if mutation == "hosted_result":
        draft["cases"][0]["hosted_result"] = "pass"
    if mutation == "delivery_assertion":
        delivery = next(case for case in draft["cases"] if case["id"] == "P28-DELIVERY")
        delivery["assertions"][-1] = "invocation-to-ready timing"
    with pytest.raises(ValueError):
        campaign.compile_draft(json.dumps(draft).encode())


@pytest.mark.parametrize(
    "outcome",
    [
        "pass",
        "remote",
        "failure",
        "no_evidence",
        "unverified_cleanup",
        "skip_placement",
        "duplicate",
        "lifecycle_generation",
        "lifecycle_usage",
        "lifecycle_release",
        "timing_too_fast",
        "timing_failed_ready",
        "timing_unrelated_worker",
        "timing_reuploaded_unchanged_file",
    ],
)
def test_prepared_dispatch(tmp_path, monkeypatch, outcome):
    out = tmp_path / "new-results"
    monkeypatch.setenv("AWS_PROFILE", "do-not-inherit")
    monkeypatch.setenv("SEMA_TEST_EXACT_IMAGE_PROOF", "do-not-inherit")
    host = "ssh://remote" if outcome == "remote" else "unix:///tmp/test.sock"
    monkeypatch.setattr(campaign.subprocess, "check_output", lambda *args, **kwargs: host)
    calls = []

    def run(command, *, cwd, env, check):
        calls.append(command)
        assert cwd == campaign.ROOT and check
        assert env["SEMA_VERIFY_PREPARED_CPU"] == "1"
        assert env["SEMA_VERIFY_SCRATCH_ROOT"] == str(out)
        assert "AWS_PROFILE" not in env and "SEMA_TEST_EXACT_IMAGE_PROOF" not in env
        if outcome == "failure":
            raise subprocess.CalledProcessError(90, command)
        if outcome == "no_evidence":
            return
        receipt = out / "sema-public-import-verification.fixture"
        receipt.mkdir()
        (receipt / "exit-code").write_text("0\n")
        for name, value in {
            "collector-rehearsal.json": {
                "collector_executed": True,
                "joined_recycle_samples": 1,
                "warm_hit_rate": None,
            },
            "worker-cleanup.json": {
                "clean": outcome != "unverified_cleanup",
                "allocations_checked": 19,
                "worker_pids_checked": 19,
                "gateway_pids_checked": 2,
                "controller_pids_checked": 2,
                "load_pids_checked": 2,
                "database_dirs_checked": 4,
                "database_pids_checked": 4,
            },
            "registry-cleanup.json": {"clean": True, "registry": "127.0.0.1:1234"},
            "runtime-pins.json": {"cpu_only": True, "image": "fixture-image"},
            "source-before.json": {"path": "a" * 64},
        }.items():
            (receipt / name).write_text(json.dumps(value))
        (receipt / "worker-resources.jsonl").write_text(
            "\n".join(
                json.dumps({"allocation_id": worker, "pid": pid})
                for worker, pid in (
                    ("echo-worker", 1),
                    ("deploy-worker", 2),
                    ("changed-worker", 3),
                    ("dial-worker", 4),
                    ("link-worker", 5),
                    ("http_stream-dial-worker", 6),
                    ("http_stream-link-worker", 7),
                    ("fault-dial", 8),
                    ("replacement-dial", 9),
                    ("fault-link", 10),
                    ("replacement-link", 11),
                    ("rs01-victim-dial", 12),
                    ("rs01-survivor-dial", 13),
                    ("rs01-replacement-dial", 14),
                    ("rs01-victim-link", 15),
                    ("rs01-survivor-link", 16),
                    ("rs01-replacement-link", 17),
                    ("dbfail-dial", 18),
                    ("dbfail-link", 19),
                )
            )
        )
        (receipt / "session-comparison.jsonl").write_text(
            "\n".join(
                json.dumps({"Test": "TestPgDockerSessionPathComparison" + suffix, "Action": "pass"})
                for suffix in (
                    "",
                    "/websocket",
                    "/websocket/dial",
                    "/websocket/link",
                    "/http_stream",
                    "/http_stream/dial",
                    "/http_stream/link",
                )
            )
        )
        for mode in ("dial", "link"):
            (receipt / f"session-comparison-websocket-{mode}.json").write_text(
                json.dumps(
                    {
                        "mode": mode,
                        "protocol": "websocket",
                        "samples": 100,
                        "warmup": 5,
                        "settled_usage_rows": 105,
                        "generation": 1,
                        "allocation_id": mode + "-worker",
                        "revision_id": "rev-" + mode,
                        "artifact_id": "art",
                        "image": "image",
                        "app_id": "app-" + mode,
                        "spec_sha256": "spec",
                        "replica_id": "r-" + mode,
                        "worker": {
                            "allocation_id": mode + "-worker",
                            "revision": "rev-" + mode,
                            "agent_epoch": 1,
                            "artifact_verified_epoch": 1,
                        },
                        "direct": [{"index": i, "connect_ms": 1, "echo_ms": 1} for i in range(100)],
                        "platform": [
                            {"index": i, "connect_ms": 2, "echo_ms": 2, "session_id": f"{mode}-{i}"}
                            for i in range(100)
                        ],
                    }
                )
            )
        for mode in ("dial", "link"):
            row = json.loads((receipt / f"session-comparison-websocket-{mode}.json").read_bytes())
            row["protocol"] = "http_stream"
            row["allocation_id"] = "http_stream-" + mode + "-worker"
            row["worker"]["allocation_id"] = row["allocation_id"]
            for arm in ("direct", "platform"):
                for sample in row[arm]:
                    sample.update(ttft_ms=12, complete_ms=35, events=3)
            (receipt / f"session-comparison-http_stream-{mode}.json").write_text(json.dumps(row))
        write_fault_fixture(receipt)
        write_rs01_fixture(receipt)
        write_database_fixture(receipt)
        write_timing_fixture(receipt, outcome)
        fixtures = defaultdict(set)
        for _, required in campaign.DELIVERY_CHECKS.values():
            for log, tests in required.items():
                fixtures[log].update(tests)
        for log, tests in fixtures.items():
            events = []
            for test in sorted(tests):
                action = (
                    "skip"
                    if outcome == "skip_placement" and test.startswith("TestMinIOPlacement")
                    else "pass"
                )
                events.append(json.dumps({"Action": action, "Test": test}))
            if outcome == "duplicate":
                events.append(events[-1])
            (receipt / log).write_text("\n".join(events))
        lifecycle = receipt / "prepared-capacity-sample"
        lifecycle.mkdir()
        session = {
            "session_id": "echo-session",
            "replica_id": "echo-replica",
            "allocation_id": "echo-worker",
            "agent_epoch": 4,
            "generation": 1,
            "classification": "ready_before_request",
        }
        cold, recycle = (
            {
                "kind": kind,
                "generation": generation,
                "outcome": "admittable",
                "steps": [{"name": name, "seconds": 1} for name in names],
                "ready_seconds": len(names) - 1,
                "admittable_seconds": len(names),
            }
            for kind, generation, names in (
                ("cold_start", 1, ["application_startup", "gateway_path_probe"]),
                ("recycle", 3 if outcome == "lifecycle_generation" else 2, RECYCLE_STEPS),
            )
        )
        recycle["release_evidence"] = {
            "release_baseline_wait": {"accepted": outcome != "lifecycle_release", "passes": 1}
        }
        for name, value in {
            "lifecycle.json": {
                **session,
                "starts": [cold, recycle],
                "request_to_admission_ms": 5,
                "request_to_first_useful_ms": 10,
                "request_to_close_ms": 20,
                "usage_rows": 0 if outcome == "lifecycle_usage" else 1,
                "billed_session_minutes": 0.001,
            },
            "joined.json": {"sessions": [session], "warm_hit_rate": None},
            "before.json": {},
            "after.json": {},
            "join-input.json": {},
        }.items():
            (lifecycle / name).write_text(json.dumps(value))

    monkeypatch.setattr(campaign.subprocess, "run", run)
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    assert campaign.run_prepared(report, out) == (outcome == "pass")
    assert calls == (
        [] if outcome == "remote" else [["bash", "tools/verify_public_import_jobs.sh"]]
    )
    saved = json.loads((out / "campaign-report.json").read_bytes())
    assert ("prepared_cpu_receipt" in saved) == (outcome == "pass")
    assert saved["launch_ready"] is False
    for case in saved["cases"]:
        assert case["hosted"]["status"] == "blocked"
        want = "blocked"
        if case["id"] in campaign.PREPARED_SCOPE:
            want = "blocked" if outcome == "pass" else "failed"
        if case["id"] == "P28-DELIVERY" and outcome == "pass":
            want = "passed"
            checks = case["local_rehearsal"]["checks"]
            assert [row["status"] for row in checks] == ["passed"] * 5
            assert "delivery-artifact.jsonl" in saved["prepared_cpu_receipt"]["sha256"]
        if case["id"] == "P28-LOAD" or case["id"] in campaign.PRODUCT_SCOPES:
            want = "pending"
        assert case["local_rehearsal"]["status"] == want
    if outcome == "pass":
        assert saved["prepared_cpu_receipt"]["lifecycle"]["settled_usage_rows"] == 1
        assert saved["prepared_cpu_receipt"]["deploy_timing"]["invocation_to_useful_s"] == 2.7
    with pytest.raises(FileExistsError):
        campaign.run_prepared(report, out)


@pytest.mark.parametrize("unclean", [False, True])
def test_local_campaign_preserves_prior_verdicts_and_stops_on_unresolved_cleanup(
    tmp_path, monkeypatch, unclean
):
    root = tmp_path / "checkout"
    state = root / "docs/context/CONTINUATION_STATE.json"
    state.parent.mkdir(parents=True)
    state.write_text(json.dumps({"active_resources": [], "safe_to_handoff": True}))
    monkeypatch.setattr(campaign, "ROOT", root)
    calls = []

    def rehearse(report, out, *, adapter):
        out.mkdir()
        calls.append(adapter)
        for row in report["cases"]:
            if row["local_rehearsal"].get("adapter") == adapter:
                row["local_rehearsal"]["status"] = "passed"
        report[adapter + "_receipt"] = {"verified": True}
        if unclean and adapter == "prepared-cpu":
            state.write_text(
                json.dumps({"active_resources": [{"id": "unsettled"}], "safe_to_handoff": False})
            )
        return True

    monkeypatch.setattr(campaign, "_run_rehearsal", rehearse)
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    out = tmp_path / "campaign"
    assert campaign.run_local_campaign(report, out) is not unclean
    assert calls == (
        ["product-security", "prepared-cpu"]
        if unclean
        else ["product-security", "prepared-cpu", "admission-rollout"]
    )
    saved = json.loads((out / "campaign-report.json").read_text())
    assert not saved["launch_ready"]
    assert all(case["hosted"]["status"] == "blocked" for case in saved["cases"])
    assert saved["cases"][1]["local_rehearsal"]["status"] == "passed"
    assert saved["product-security_receipt"]["verified"]
    assert ("local_campaign_stop" in saved) is unclean
