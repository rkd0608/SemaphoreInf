"""The combined native path remains bounded, single-attempt and honest about scope."""

import copy
import hashlib
import json
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import gpu_workers
import plan28_dispatch as dispatch
import staging_suite
import workloads
from plan28_campaign import DRAFT
from plan28_closeout import join_windows
from plan28_staging import plan_digest


def frozen():
    plan = {
        "kind": "aws-staging-suite",
        "max_wall_clock_s": 7200,
        "inputs": {
            "applied_standard_vcpu_quota": 32,
            "run_id": "s5-combined",
            "capacity": {"gateway_count": 2, "peak_worker_count": 2, "nebius_gpu": True},
            "nebius": {"project": "project-test", "gpu": {"type": "H100", "count": 1}},
            "benchmark": {
                "raw_endpoints": {
                    "bench-echo": "wss://echo.test/echo",
                    "bench-llm": "https://llm.test/stream",
                }
            },
        },
        "plan28_capacity": {"fixture": "gpu_echo"},
        "artifacts": {"client-linux-amd64": "a" * 64},
        "sources": dict.fromkeys(dispatch.CLIENT_SOURCES, "a" * 64),
    }
    plan["plan_sha256"] = plan_digest(plan)
    schedule = {
        "schema_version": 1,
        "keep": True,
        "setup_budget_s": 600,
        "closeout_budget_s": 300,
        "max_simultaneous_gpus": 4,
        "load_client": {"binary": "client-linux-amd64", "sha256": "a" * 64},
        "raw_controls": {
            name: {
                "endpoint": endpoint,
                "gpu_count": 1,
                "resource_id": name + "-fixture",
                "gpu_type": "H100",
                "provider": "nebius",
                "project": "project-test",
                "security_group": name + "-group",
                "ca_pem": "-----BEGIN CERTIFICATE-----\nfixture\n-----END CERTIFICATE-----",
            }
            for name, endpoint in plan["inputs"]["benchmark"]["raw_endpoints"].items()
        },
        "phases": [
            {
                "case": case,
                "workloads": [
                    {"name": name, "budget_s": 3900 if name == "bench-llm-soak" else 60}
                    for name in names
                ],
            }
            for case, names in dispatch.ADAPTERS.items()
        ],
    }
    return dispatch.bind_dispatch(plan, DRAFT.read_bytes(), schedule)


def test_dry_run_binds_every_supported_phase_and_retains_missing_hosted_cases():
    plan = frozen()
    names = dispatch.validate_dispatch(plan)
    assert list(names).index("bench-llm-soak") < list(names).index("worker-kill")
    result = {"plan_sha256": plan["plan_sha256"], "run_id": "s5-combined", "workloads": {}}
    report = dispatch.dispatch_report(plan, result)
    assert report["blocked_cases"] == ["P28-PF", "P28-SEC", "P28-CLOSE", "P25-D4"]
    assert report["bootstrap_checks"]["P25-IDLE-TX"]["status"] == "missing"
    assert all(
        w["native_status"] == "missing" for phase in report["phases"] for w in phase["workloads"]
    )
    assert report["hosted_qualification"].startswith("blocked")


def test_soak_window_must_allow_more_than_the_client_load():
    plan = frozen()
    for phase in plan["plan28_dispatch"]["phases"]:
        for row in phase["workloads"]:
            if row["name"] == "bench-llm-soak":
                row["budget_s"] = 3614
    plan["plan_sha256"] = plan_digest(plan)
    with pytest.raises(ValueError, match="3614s load schedule"):
        dispatch.validate_dispatch(plan)


def test_combined_load_refuses_a_cadence_that_cannot_finish_in_its_phase(tmp_path):
    run = object.__new__(workloads.Run)
    run.kind, run.app, run._org, run.dir = "websocket", "test", "org-test", tmp_path
    run.stack = SimpleNamespace(
        origin="https://platform.test",
        boot_allowance_s=0,
        runner=SimpleNamespace(plan={"plan28_dispatch": {"window": "soak"}}),
        seconds_left=lambda: workloads.LOAD_STOP_GRACE_S + 100,
    )
    with pytest.raises(TimeoutError, match="scheduled load cannot finish"):
        run.load(
            "soak",
            sessions=24,
            concurrency=1,
            session_seconds=1,
            dial_timeout_s=20,
            arrival_interval_ms=5000,
        )
    assert not list(tmp_path.iterdir())


@pytest.mark.parametrize("window", list(dispatch.GPU_WINDOWS))
def test_bounded_gpu_windows_freeze_only_their_cohorts_and_resources(window):
    plan = frozen()
    pin = plan["plan28_dispatch"]
    pin["window"] = window
    selected = dispatch.GPU_WINDOWS[window]
    pin["phases"] = [phase for phase in pin["phases"] if phase["case"] in selected]
    if window != "comparison":
        pin["raw_controls"] = {}
        pin["max_simultaneous_gpus"] = 2
    if window != "capacity":
        plan.pop("plan28_capacity")
    plan["plan_sha256"] = plan_digest(plan)
    budgets = dispatch.validate_dispatch(plan)
    assert list(budgets) == [name for case in selected for name in selected[case]]
    result = {"plan_sha256": plan["plan_sha256"], "run_id": "s5-combined"}
    report = dispatch.dispatch_report(plan, result)
    assert report["window"] == window
    assert all(
        workload["native_status"]
        == ("missing" if workload["name"] in budgets else "outside_window")
        for phase in report["phases"]
        for workload in phase["workloads"]
    )
    pin["max_simultaneous_gpus"] += 1
    plan["plan_sha256"] = plan_digest(plan)
    with pytest.raises(ValueError, match="count two platform GPUs"):
        dispatch.validate_dispatch(plan)


def test_cpu_turn_window_uses_the_cpu_catalog_and_existing_approval_path():
    plan = frozen()
    schedule = plan.pop("plan28_dispatch")
    plan.pop("plan28_capacity")
    plan["inputs"]["capacity"]["nebius_gpu"] = False
    plan["inputs"].pop("nebius")
    plan["plan_sha256"] = plan_digest(plan)
    schedule.update(window="cpu-product-load", max_simultaneous_gpus=0, raw_controls={})
    schedule.pop("load_client")
    schedule["phases"] = [
        {"case": case, "workloads": [{"name": name, "budget_s": 100} for name in names]}
        for case, names in dispatch.CPU_WINDOWS["cpu-product-load"].items()
    ]
    bound = dispatch.bind_dispatch(plan, DRAFT.read_bytes(), schedule)
    assert bound["budget"]["envelope_usd"] == 0 and bound["gpu_count"] == 0
    assert "webrtc-steady" in dispatch.validate_dispatch(bound)
    bound["inputs"]["capacity"]["nebius_gpu"] = True
    bound["plan_sha256"] = plan_digest(bound)
    with pytest.raises(ValueError, match="selected placement"):
        dispatch.validate_dispatch(bound)


@pytest.mark.parametrize("corrupt", [False, True])
@pytest.mark.parametrize("public", [False, True])
def test_prepared_delivery_checks_mounted_bytes_and_joins_the_upload(tmp_path, corrupt, public):
    asset = tmp_path / "fixture.txt"
    content = b"fixture content"
    asset.write_bytes(content)
    file = {
        "path": asset.name,
        "size": len(content),
        "sha256": "sha256:" + hashlib.sha256(content).hexdigest(),
    }
    (tmp_path / "websocket-spec.json").write_text(
        json.dumps({"artifacts": {"mount_path": str(tmp_path), "files": [file]}})
    )
    steps = {
        "deploy": {"artifact_id": "bound"},
        "artifact_upload": {
            "artifact_id": "bound",
            "complete": True,
            "files": [{**file, "offset": len(content)}],
        },
        "artifact_import": {
            "artifact_id": "bound",
            "downloaded_bytes": len(content),
            "reused_bytes": 0,
            "state": "succeeded",
        },
    }

    def deploy(*, command_prefix, **_):
        if corrupt:
            asset.write_bytes(b"wrong bytes")
        exec(command_prefix, {})

    def load(*_, **__):
        path = tmp_path / "load.json"
        path.write_text(
            json.dumps(
                {
                    "sessions": [
                        {
                            "outcome": "ok",
                            "attempt": 1,
                            "session_id": "session-1",
                            "first_media_at": (
                                datetime.now(UTC) + timedelta(seconds=1)
                            ).isoformat(),
                        }
                    ],
                    "usage": {"clean": True, "matched": 1},
                }
            )
        )
        return path

    run = SimpleNamespace(
        stack=SimpleNamespace(assets=tmp_path),
        outcome={"steps": steps},
        deploy=deploy,
        begin=lambda: None,
        end=lambda: None,
        load=load,
    )
    public_source = {"huggingface": {"revision": "a" * 40}} if public else None
    if corrupt:
        with pytest.raises(RuntimeError, match="artifact mismatch"):
            workloads.prepared_delivery(run, public_source=public_source)
        assert "prepared_delivery" not in steps
    else:
        workloads.prepared_delivery(run, public_source=public_source)
        assert steps["prepared_delivery"]["verified_content_bytes"] == len(content)


@pytest.mark.parametrize("wrong_revision", [False, True])
def test_private_delivery_resumes_and_reconciles_three_redeploys(
    tmp_path, monkeypatch, wrong_revision
):
    # Model the upload service's committed offsets and the CLI's skip/resume contract.
    steps, usage, bundles = {}, [], {}
    active = {"app_id": "incarnation", "active_revision_id": "initial"}
    current = {}
    blobs = set()
    path = tmp_path / "spec.json"

    def spec(*, artifact_manifest, **_):
        current["manifest"] = artifact_manifest
        return path

    def upload(_spec, source):
        manifest = current["manifest"]
        artifact = hashlib.sha256(json.dumps(manifest, separators=(",", ":")).encode()).hexdigest()
        initial = copy.deepcopy(
            bundles.get(
                artifact,
                {
                    "files": [
                        {**row, "offset": row["size"] if row["sha256"] in blobs else 0}
                        for row in manifest["files"]
                    ],
                    "complete": False,
                },
            )
        )
        files = copy.deepcopy(initial["files"])
        sent, puts = 0, 0
        for row in files:
            if row["offset"] == row["size"]:
                continue
            if not (source / row["path"]).exists():
                break
            sent += row["size"] - row["offset"]
            puts += 1
            row["offset"] = row["size"]
            blobs.add(row["sha256"])
        completed = all(row["offset"] == row["size"] for row in files)
        bundles[artifact] = {"artifact_id": artifact, "files": files, "complete": completed}
        attempts = steps.setdefault("artifact_upload_attempts", [])
        name = f"artifact-upload-{len(attempts) + 1:02}.json"
        receipt = {
            "schema_version": 1,
            "attempt_id": f"upload_fixture{len(attempts)}",
            "org_id": "org",
            "app": "delivery",
            "artifact_id": artifact,
            "restart": False,
            "initial_complete": initial["complete"],
            "initial_files": initial["files"],
            "complete": completed,
            "outcome": "complete" if completed else "failed",
            "elapsed_seconds": 1.0,
            "put_attempts": puts,
            "accepted_puts": puts,
            "unconfirmed_puts": 0,
            "attempted_payload_bytes": sent,
            "accepted_payload_bytes": sent,
            "unconfirmed_payload_bytes": 0,
        }
        raw = json.dumps(receipt).encode()
        (tmp_path / name).write_bytes(raw)
        attempts.append(
            {"path": name, "sha256": hashlib.sha256(raw).hexdigest(), "receipt": receipt}
        )
        if not completed:
            raise RuntimeError("upload b-revision.txt: file missing")
        return bundles[artifact]

    def deploy(*, artifact_manifest, artifact_source, **_):
        result = upload(spec(artifact_manifest=artifact_manifest), artifact_source)
        steps["deploy"] = {
            "revision": active["active_revision_id"],
            "artifact_id": result["artifact_id"],
        }
        if "prepared_delivery" in steps:
            steps["deploy"]["preparation"] = {"reused": True}
        steps["artifact_upload"] = result

    def load(run, label, _started):
        revision = run.status()["active_revision_id"]
        if wrong_revision and label == "changed":
            revision = "initial"
        usage.append({"session_id": label, "revision_id": revision, "app_id": active["app_id"]})
        return {"session_id": label}

    monkeypatch.setattr(workloads, "first_prepared_reply", load)

    def promote(*_, **__):
        active["active_revision_id"] = "changed"
        return 1.0

    monkeypatch.setattr(workloads, "promote", promote)
    run = SimpleNamespace(
        app="delivery",
        org="org",
        dir=tmp_path,
        spec=spec,
        upload_artifacts=upload,
        artifact_status=bundles.__getitem__,
        status=lambda: active,
        deploy=deploy,
        begin=lambda: None,
        end=lambda: None,
        outcome={"steps": steps, "usage": {"sessions": usage}},
        suite=SimpleNamespace(publish=lambda: ("proof", "image")),
        stack=SimpleNamespace(
            run_id="case",
            prepare=lambda *_: None,
            seconds_left=lambda: 180,
            api=lambda *_: {"id": "operation", "revision_id": "changed"},
        ),
    )
    if wrong_revision:
        with pytest.raises(ValueError, match="expected serving revisions"):
            workloads.private_prepared_delivery(run)
    else:
        workloads.private_prepared_delivery(run)
        assert steps["delivery_app_id"] == "incarnation"
        assert steps["interrupted_upload"]["files"][1]["offset"] == 0
        assert steps["unchanged_pre_upload"]["complete"] is True
        assert steps["changed_pre_upload"]["files"][0]["offset"] > 0
        assert steps["prepared_delivery"]["artifact_id"] != steps["changed_delivery"]["artifact_id"]
        transfer = steps["delivery_transfer"]["cohorts"]
        assert transfer["unchanged"]["accepted_payload_bytes"] == 0
        assert transfer["unchanged"]["accepted_puts"] == 0
        assert transfer["changed"]["accepted_payload_bytes"] > 0


def test_failed_public_import_checks_and_cancels_only_its_known_job(tmp_path):
    job_id = "imp_" + "a" * 64
    actions = []

    def cli(_artifact, action, *args, **_):
        actions.append(action)
        if action == "import":
            raise RuntimeError(f"stopped waiting for artifact import {job_id}")
        assert args[args.index("--job") + 1] == job_id
        return json.dumps(
            {
                "organization": "org-test",
                "app": "test",
                "state": "running" if action == "import-status" else "cancelled",
            }
        )

    run = object.__new__(workloads.Run)
    run.app, run._org, run.dir = "test", "org-test", tmp_path
    run.stack = SimpleNamespace(cli=cli)
    run.outcome = {"steps": {}}
    with pytest.raises(RuntimeError, match="stopped waiting"):
        run.import_public_artifact(tmp_path / "spec.json", {"huggingface": {}})
    assert actions == ["import", "import-status", "import-cancel"]
    assert run.outcome["steps"]["artifact_import_recovery"] == {
        "job_id": job_id,
        "settled": True,
        "state": "cancelled",
    }


@pytest.mark.parametrize("refusal_class", ["http", "tls"])
def test_developer_try_key_checks_require_actual_http_refusals(monkeypatch, refusal_class):
    owner = {"SEMA_PROFILE": "second"}
    current = iter(("revocable", "expiring"))
    grants = {"revocable": 0, "expiring": 0}

    def api(command, action, *args, env):
        if command == "org-key":
            assert env == owner
            if action == "revoke":
                assert args[args.index("--key") + 1] == "revocable"
                return {}
            ttl = args[args.index("--ttl-seconds") + 1]
            if ttl == "301":
                raise workloads.caps.CommandFailed("refused", {"class": "http", "status": 403})
            key = next(current)
            return {"token": key, "id": key}
        key = env["SEMA_API_KEY"]
        grants[key] += 1
        if grants[key] == 1:
            return {"token": "grant"}
        raise workloads.caps.CommandFailed("refused", {"class": refusal_class, "status": 401})

    run = SimpleNamespace(
        org="org",
        app="demo",
        outcome={},
        stack=SimpleNamespace(api=api, cli_env=lambda **env: env),
    )
    monkeypatch.setattr(workloads.time, "sleep", lambda _: None)
    journey = workloads.Journey(run)
    workloads.developer_try_keys(run, journey, owner)
    assert all(
        check["pass"] == (refusal_class == "http")
        for label, check in journey.checks.items()
        if label in ("expired try key is rejected", "revoked try key is rejected")
    )
    assert grants == {"revocable": 2, "expiring": 2}


def test_local_admission_receipt_preserves_scope_and_refuses_raw_drift(tmp_path):
    plan = frozen()
    schedule = plan.pop("plan28_dispatch")
    plan["source_provenance"] = {"pkg/example.go": "a" * 64}
    plan["plan_sha256"] = plan_digest(plan)
    index = {}
    for run, (_, observations) in dispatch.ADMISSION_RUNS.items():
        result = {"exit_code": 0, "clean": True, "changed": [], "sources": 2}
        sources = {
            "pkg/example.go": ("a" if run == "d4-h" else "b") * 64,
            "pkg/example_test.go": "c" * 64,
        }
        records = {
            "result.json": json.dumps(result),
            "source-before.json": json.dumps(sources),
            **dict.fromkeys(observations, "fixture"),
        }
        hashes = {}
        for name, contents in records.items():
            path = tmp_path / run / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(contents)
            hashes[str(path)] = hashlib.sha256(path.read_bytes()).hexdigest()
        index[run] = {"result": result, "raw_sha256": hashes}
    index_path = tmp_path / "index.json"
    index_path.write_text(json.dumps(index))

    plan = dispatch.bind_dispatch(plan, DRAFT.read_bytes(), schedule, admission_index=index_path)
    report = dispatch.dispatch_report(
        plan, {"plan_sha256": plan["plan_sha256"], "run_id": plan["inputs"]["run_id"]}
    )
    runs = report["local_admission_evidence"]["runs"]
    assert runs["d4-h"]["status"] == "local_source_match"
    assert runs["d4-g"]["changed_release_sources"] == ["pkg/example.go"]
    assert report["bootstrap_checks"]["P25-IDLE-TX"]["status"] == "missing"
    (tmp_path / "d4-g" / "f5-waiter-storm.json").write_text("changed")
    with pytest.raises(ValueError, match="evidence drift"):
        dispatch.admission_evidence(plan, index_path)


def test_window_closeout_requires_a_common_release_and_preserves_missing_results(tmp_path):
    def receipt(window):
        plan = frozen()
        pin = plan["plan28_dispatch"]
        pin["window"] = window
        if window != "comparison":
            pin.update(raw_controls={}, max_simultaneous_gpus=2)
        pin["phases"] = [p for p in pin["phases"] if p["case"] in dispatch.GPU_WINDOWS[window]]
        plan.pop("plan28_capacity")
        plan.update(
            files=dict.fromkeys(("agent", "cli", "rds_ca", "clickhouse"), "client-linux-amd64"),
            source_provenance={"build.go": "a" * 64},
        )
        plan["inputs"]["run_id"] = f"s5-{window}"
        plan["plan_sha256"] = plan_digest(plan)
        result = {
            "plan_sha256": plan["plan_sha256"],
            "run_id": plan["inputs"]["run_id"],
            "workloads_requested": list(dispatch.validate_dispatch(plan)),
        }
        return plan, result

    first, result = receipt("soak")
    report = {"campaign_sha256": first["plan28_dispatch"]["campaign_sha256"]}
    entries = [(json.dumps(first).encode(), json.dumps(result).encode(), tmp_path)]
    windows = join_windows(report, entries)
    assert windows["comparison"]["status"] == "missing"
    assert windows["soak"]["closeout"]["workloads"][0]["native_status"] == "missing"
    second, other = receipt("comparison")
    second["source_provenance"]["build.go"] = "b" * 64
    with pytest.raises(ValueError, match="same release"):
        join_windows(
            report,
            [*entries, (json.dumps(second).encode(), json.dumps(other).encode(), tmp_path)],
        )


@pytest.mark.parametrize(
    "fault", ["window", "retry", "keep", "order", "endpoint", "capacity", "protocol", "digest"]
)
def test_unsafe_or_incomplete_schedule_refuses_before_provider_access(fault):
    plan = frozen()
    if fault == "window":
        plan["max_wall_clock_s"] = 3600
    elif fault == "retry":
        plan["no_retries"] = False
    elif fault == "keep":
        plan["plan28_dispatch"]["keep"] = False
    elif fault == "order":
        plan["plan28_dispatch"]["phases"].reverse()
    elif fault == "endpoint":
        plan["inputs"]["benchmark"]["raw_endpoints"]["bench-llm"] = "wss://wrong.test"
    elif fault == "capacity":
        plan["inputs"]["capacity"]["peak_worker_count"] = 1
    elif fault == "protocol":
        plan["bench"] = {}
    if fault != "digest":
        plan["plan_sha256"] = plan_digest(plan)
    else:
        plan["plan_sha256"] = "changed"
    with pytest.raises(ValueError):
        dispatch.validate_dispatch(plan)


def test_combined_endpoints_cannot_be_overwritten_by_the_other_raw_control():
    run = SimpleNamespace(
        name="bench-llm",
        stack=SimpleNamespace(
            runner=SimpleNamespace(inputs=frozen()["inputs"]),
            load_client=lambda: {"raw_endpoint": "wss://echo.test/echo"},
        ),
    )
    assert gpu_workers.raw_endpoint(run) == "https://llm.test/stream"


def test_checkpoint_and_deadline_restore_even_when_workload_raises(tmp_path, monkeypatch):
    runner = SimpleNamespace(deadline=10000)
    stack = SimpleNamespace(
        runner=runner, sampler=lambda: None, reset_database_statistics=lambda: None, faults=set()
    )
    monkeypatch.setattr(workloads.time, "monotonic", lambda: 100)
    monkeypatch.setattr(workloads, "prepare_workload", lambda _: {})
    observed = []

    def fail(*args, **kwargs):
        assert runner.deadline == 160
        raise RuntimeError("selected workload failed")

    monkeypatch.setattr(workloads, "run_workload", fail)
    with pytest.raises(RuntimeError):
        workloads.run_suite(
            stack,
            ["team"],
            {},
            retry_connection=False,
            workload_budgets={"team": 60},
            checkpoint=lambda current: observed.append(copy.deepcopy(current)),
        )
    assert runner.deadline == 10000 and observed[0]["workloads"]["team"]["status"] == "running"


def test_suite_rejects_combined_launch_without_fresh_approval_before_cloud(tmp_path, monkeypatch):
    path = tmp_path / "plan.json"
    path.write_text(json.dumps(frozen()))
    monkeypatch.setattr(
        sys,
        "argv",
        ["staging_suite", "--plan", str(path), "--artifacts", str(tmp_path), "--run", "--keep"],
    )
    with pytest.raises(SystemExit) as error:
        staging_suite.main()
    assert error.value.code == 2


@pytest.mark.parametrize("failure", [None, "bench-llm"])
def test_native_orchestrator_dry_run_checkpoints_order_and_stops_on_failed_model(
    monkeypatch, failure
):
    plan = frozen()
    budgets = dispatch.validate_dispatch(plan)
    faults = set().union(*(getattr(workloads.WORKLOADS[name], "needs", set()) for name in budgets))
    stack = SimpleNamespace(
        runner=SimpleNamespace(deadline=10000),
        faults=faults,
        sampler=lambda: None,
        reset_database_statistics=lambda: None,
    )
    monkeypatch.setattr(workloads, "prepare_workload", lambda _: {})
    calls, checkpoints = [], []

    def execute(suite, target, name, row, **kwargs):
        assert kwargs["attempt"] == 1
        calls.append(name)
        row.update(
            status="failed" if name == failure else "complete",
            release={"verified_at": "2026-12-01T00:00:00Z", "last_status": {"verified": True}},
        )

    monkeypatch.setattr(workloads, "run_workload", execute)
    result = {"plan_sha256": plan["plan_sha256"], "run_id": plan["inputs"]["run_id"]}
    workloads.run_suite(
        stack,
        list(budgets),
        result,
        retry_connection=False,
        workload_budgets=budgets,
        checkpoint=lambda current: checkpoints.append(copy.deepcopy(current)),
    )
    report = dispatch.dispatch_report(plan, result)
    assert calls == list(budgets)[: len(calls)] and len(checkpoints) == len(calls)
    assert stack.runner.deadline == 10000
    assert result["status"] == ("partial" if failure else "complete")
    if failure:
        assert result["aborted_after"] == failure
        assert report["phases"][-1]["workloads"][0]["native_status"] == "missing"


@pytest.mark.parametrize("error", [False, True])
def test_combined_closeout_retains_stack_even_if_provider_inventory_fails(
    tmp_path, monkeypatch, error
):
    run = SimpleNamespace(plan=frozen(), apply_started=True, work=tmp_path)
    target = SimpleNamespace(stop_observing=lambda: {})
    monkeypatch.setattr(staging_suite, "capture_worker_evidence", lambda *args: None)

    def capture(*args):
        if error:
            raise RuntimeError("AccessDenied")
        return {"searched_categories_complete": True, "full_retained_inventory_verified": False}

    monkeypatch.setattr(staging_suite, "collect_inventory", capture)
    kept = staging_suite.final_work(target, run, [], {}, keep=True, retain=False)
    assert kept["kept"] and kept["verified_empty"] is False
    if error:
        assert kept["provider_inventory_error"] == "AccessDenied"
    else:
        assert kept["provider_inventory"]["searched_categories_complete"]


def test_combined_workload_window_does_not_subtract_legacy_closeout_reserve(monkeypatch):
    import staging_target

    target = object.__new__(staging_target.StagingTarget)
    target.runner = SimpleNamespace(plan=frozen(), deadline=160)
    monkeypatch.setattr(staging_target.time, "monotonic", lambda: 100)
    assert target.seconds_left() == 60


def test_setup_records_both_raw_groups_before_network_mutation(tmp_path, monkeypatch):
    import hashlib

    import bench_client
    import staging_nebius

    plan = frozen()
    raw = b"synthetic-linux-client"
    (tmp_path / "client-linux-amd64").write_bytes(raw)
    plan["plan28_dispatch"]["load_client"]["sha256"] = hashlib.sha256(raw).hexdigest()
    calls = []

    def up(work, binary, group, **kwargs):
        assert group is None and binary.read_bytes() == raw
        assert kwargs["raw_ca"].count("BEGIN CERTIFICATE") == 2
        return {"nat_cidr": "192.0.2.1/32"}

    monkeypatch.setattr(bench_client, "up", up)
    monkeypatch.setattr(staging_nebius, "nebius_cli", lambda *args, **kwargs: {})

    def admit(cli, group, cidr):
        saved = json.loads((tmp_path / bench_client.STATE_FILE).read_bytes())
        assert len(saved["raw_groups"]) == 2
        calls.append(group)

    monkeypatch.setattr(bench_client, "admit_on_raw_container", admit)
    run = SimpleNamespace(
        plan=plan,
        artifacts=tmp_path,
        work=tmp_path,
        check_clock=lambda: None,
        deadline=float("inf"),
    )
    dispatch.setup_load_client(run)
    assert calls == ["bench-echo-group", "bench-llm-group"]
