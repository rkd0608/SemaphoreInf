"""The canary run end to end against the fake platform: what it does, refuses and always cleans up."""

from __future__ import annotations

import json
from datetime import timedelta

import canary_store
import pytest
from canary_run import (
    DELETE_FORBIDDEN,
    FAILED,
    LEAKED,
    PASSED,
    REFUSED,
    CanaryRun,
    Key,
    plan_steps,
    worst_case_usd,
)
from conftest import CPU_SCRIPT, DEPLOY_KEY, SESSION_KEY, FakeApp, FakeClock, config_dict


def deployed(platform):
    return [call for call in platform.calls if call[1] == "deploy"]


def deleted(platform):
    return [
        call[call.index("--name") + 1] for call in platform.calls if call[1:3] == ["app", "delete"]
    ]


def traffic(platform, action):
    return [
        call[call.index("--name") + 1] for call in platform.calls if call[1:3] == ["app", action]
    ]


def held(platform):
    """Apps the fake API says may still hold a session, replica or machine."""
    return sorted(
        n for n, a in platform.apps.items() if a.traffic_phase() not in ("deleted", "suspended")
    )


def messages(run):
    return " ".join(run.record["failures"] + run.record["problems"])


def delete_mode(raw=None):
    raw = raw or config_dict()
    raw["environments"]["stage"]["teardown"] = "delete"
    return raw


def test_cpu_app_passes_with_both_cli_versions_and_is_torn_down(make_options, platform):
    options = make_options(apps=("cpu",))
    run = CanaryRun(options)
    assert run.execute() == PASSED, messages(run)
    record = run.record
    assert [(s["app"], s["cli"]) for s in record["steps"]] == [
        ("cpu", "candidate"),
        ("cpu", "published"),
    ]
    step = record["steps"][0]
    assert step["ready_s"] == 42.5 and "teardown" not in step  # the published CLI redeploys over it
    assert record["steps"][1]["teardown"] == "suspended" and record["teardown_mode"] == "suspend"
    assert set(step["phases"]) >= {"machine_boot", "image_pull", "app_start", "gateway_probe"}
    assert step["request"]["first_output_s"] == 0.15
    assert all(slo["ok"] for slo in step["slo"])
    # Each CLI deployed it (the second as an update), it was suspended once, nothing is held.
    assert [c[0].rsplit("/", 1)[1] for c in deployed(platform)] == [
        "sema-candidate",
        "sema-published",
    ]
    assert platform.redeploys == 1 and traffic(platform, "suspend") == ["canary-cpu"]
    assert deleted(platform) == [] and held(platform) == []
    # The lock is released and the record is stored where the report reads it.
    assert options.store.get_json(canary_store.LOCK_KEY) is None
    stored = options.store.get_json(canary_store.result_key(record))
    assert stored["outcome"] == "pass" and stored["clis"]["candidate"]["version"].startswith("v0.9")
    assert options.metrics.values("RunSucceeded") == [1.0]
    assert options.metrics.values("ReadySeconds", App="cpu", Cli="candidate") == [42.5]
    assert options.metrics.values("PhaseSeconds", Phase="image_pull")


def test_every_call_names_only_the_canary_org_and_uses_a_service_key(make_options, platform):
    CanaryRun(make_options(apps=("cpu",))).execute()
    for argv, env in zip(platform.calls, platform.envs, strict=True):
        assert env["SEMA_API_KEY"] in (DEPLOY_KEY, SESSION_KEY)
        assert "SEMA_APP_ADMIN_TOKEN" not in env and "SEMA_ORG" not in env
        if argv[1] in ("deploy", "connect", "app"):
            assert argv[-2:] == ["--org", "org_" + "a" * 64]
    connects = [
        env for argv, env in zip(platform.calls, platform.envs, strict=True) if argv[1] == "connect"
    ]
    assert connects and all(env["SEMA_API_KEY"] == SESSION_KEY for env in connects)


def test_gpu_app_needs_allow_gpu(make_options, platform):
    run = CanaryRun(make_options(apps=("gpu-8b",)))
    assert run.execute() == REFUSED
    assert "--allow-gpu" in messages(run)
    assert platform.calls == []


def test_gpu_app_deploys_once_and_the_published_cli_reads_it(make_options, platform):
    run = CanaryRun(make_options(apps=("gpu-8b",), allow_gpu=True))
    assert run.execute() == PASSED, messages(run)
    step = run.record["steps"][0]
    assert len(deployed(platform)) == 1 and step["cli"] == "candidate"
    assert step["reads"] == [
        {"cli": "published", "status_ok": True, "request_ok": True, "first_output_s": 0.15}
    ]
    assert step["phases"]["weight_download"] > 0 and step["phases"]["preparation"] > 0
    assert step["weights_bytes"] == 17_000_000_000
    assert run.record["gpu_deployed"] is True and held(platform) == []
    # Counted against the daily GPU limit before it was deployed.
    assert run.o.store.keys("canary/gpu-starts/2026-12-16/")
    # The project imports the pinned weights rather than uploading anything.
    project = run.o.workdir / run.run_id / "candidate" / "canary-llm-8b"
    source = json.loads((project / "artifact-source.json").read_text())
    assert source == {"huggingface": {"repository": "Qwen/Qwen3-8B", "revision": "c" * 40}}
    spec = json.loads((project / "app.json").read_text())
    # ADR-147: the project names the Semafore-tested engine, not a raw image digest.
    assert spec["engine"] == "vllm@0.10-cu128" and "image" not in spec
    assert [f["path"] for f in spec["artifacts"]["files"]] == [
        "model-00001-of-00002.safetensors",
        "config.json",
    ]


def test_published_cli_that_cannot_read_status_fails_the_gate(make_options, platform):
    platform.status_broken_for.add("sema-published")
    run = CanaryRun(make_options(apps=("gpu-8b",), allow_gpu=True))
    assert run.execute() == FAILED
    assert "published CLI could not read" in run.record["steps"][0]["error"]
    assert held(platform) == []


def test_unpinned_weights_refuse(make_options, platform):
    raw = config_dict()
    raw["apps"]["gpu-8b"]["weights"]["files"] = []
    run = CanaryRun(make_options(raw=raw, apps=("gpu-8b",), allow_gpu=True))
    assert run.execute() == REFUSED and "not pinned" in messages(run)


def test_worst_case_cost_over_the_cap_refuses(make_options, platform):
    raw = config_dict()
    raw["environments"]["stage"]["max_run_usd"] = 1
    run = CanaryRun(make_options(raw=raw, apps=("gpu-8b",), allow_gpu=True))
    assert run.execute() == REFUSED and "max_run_usd" in messages(run)
    assert platform.calls == []


def test_worst_case_cost_counts_every_deadline():
    import canary_config

    config = canary_config.parse(config_dict())
    steps = plan_steps(config.apps_for(config.environment("stage"), ("gpu-8b",)), {"candidate"})
    # deploy timeout, poll and kill slack, the request and the published CLI's read, and three
    # teardown attempts (wait + CLI slack) with their back-off
    seconds = 2700 + 120 + 300 + 2 * 300 + 3 * (600 + 120) + (10 + 20 + 30)
    assert worst_case_usd(config, steps) == round(4.5 * seconds / 3600, 2)
    # a fault case's recovery wait holds the machine too
    assert worst_case_usd(config, steps, extra_s=2400) == round(4.5 * (seconds + 2400) / 3600, 2)


def test_daily_gpu_run_limit_refuses(make_options, platform, tmp_path):
    store = canary_store.LocalStore(tmp_path / "results")
    for n in range(4):
        store.put_json(
            f"canary/results/2026-12-16/r{n}.json", {"run_id": f"r{n}", "gpu_deployed": True}
        )
    run = CanaryRun(make_options(apps=("gpu-8b",), allow_gpu=True, store=store))
    assert run.execute() == REFUSED and "max_gpu_runs_per_day" in messages(run)


def test_gpu_runs_killed_before_their_record_still_count(make_options, platform, tmp_path):
    store = canary_store.LocalStore(tmp_path / "results")
    for n in range(4):
        canary_store.mark_gpu_start(store, "2026-12-16", f"killed{n}", "gpu-8b")
    run = CanaryRun(make_options(apps=("gpu-8b",), allow_gpu=True, store=store))
    assert run.execute() == REFUSED and "max_gpu_runs_per_day" in messages(run)


def test_an_active_run_holds_the_lock(make_options, platform, tmp_path):
    store = canary_store.LocalStore(tmp_path / "results")
    store.create_json(
        canary_store.LOCK_KEY, {"run_id": "other", "taken_at": "2026-12-16T02:59:00+00:00"}
    )
    run = CanaryRun(make_options(apps=("cpu",), store=store))
    assert run.execute() == REFUSED and "holds the lock" in messages(run)
    assert store.get_json(canary_store.LOCK_KEY)["run_id"] == "other"


def test_a_shorter_run_cannot_take_a_longer_runs_lock(make_options, platform, tmp_path):
    """A GPU release canary taken hours ago is still live until its own expiry."""
    store = canary_store.LocalStore(tmp_path / "results")
    store.create_json(
        canary_store.LOCK_KEY,
        {
            "run_id": "gpu-release",
            "taken_at": "2026-12-16T00:00:00+00:00",
            "expires_at": "2026-12-16T03:30:00+00:00",
        },
    )
    platform.leftovers.append("canary-llm-8b")
    platform.apps["canary-llm-8b"] = FakeApp(["ready"])
    run = CanaryRun(make_options(apps=("cpu",), store=store))
    assert run.execute() == REFUSED and "holds the lock" in messages(run)
    assert platform.calls == [
        call for call in platform.calls if call[1] == "version"
    ]  # swept nothing


def test_a_stale_lock_is_taken_over(make_options, platform, tmp_path):
    store = canary_store.LocalStore(tmp_path / "results")
    store.create_json(
        canary_store.LOCK_KEY, {"run_id": "dead", "taken_at": "2026-12-15T03:00:00+00:00"}
    )
    assert CanaryRun(make_options(apps=("cpu",), store=store)).execute() == PASSED


@pytest.mark.parametrize(
    "keys,message",
    [
        ({}, "no canary key for deploy"),
        ({"deploy": Key("usr_" + "1" * 64)}, "service key"),
        (
            {
                "deploy": Key(DEPLOY_KEY),
                "canary-cpu": Key(SESSION_KEY, FakeClock().day - timedelta(hours=1)),
            },
            "expired",
        ),
    ],
)
def test_bad_credentials_refuse_before_any_call(make_options, platform, keys, message):
    run = CanaryRun(make_options(apps=("cpu",), keys=keys))
    assert run.execute() == REFUSED and message in messages(run)
    assert platform.calls == []


def test_credential_days_left_is_reported(make_options, platform):
    day = FakeClock().day
    keys = {
        "deploy": Key(DEPLOY_KEY, day + timedelta(days=20)),
        "canary-cpu": Key(SESSION_KEY, day + timedelta(days=3)),
    }
    options = make_options(apps=("cpu",), keys=keys)
    run = CanaryRun(options)
    assert run.execute() == PASSED
    assert run.record["credential_days_left"] == 3.0
    assert options.metrics.values("CredentialDaysLeft") == [3.0]


def test_failed_deploy_fails_and_still_tears_down(make_options, platform):
    platform.deploy_fails.add("canary-cpu")
    options = make_options(apps=("cpu",), roles=("candidate",))
    run = CanaryRun(options)
    assert run.execute() == FAILED
    step = run.record["steps"][0]
    assert "did not become ready" in step["error"] and "image pull failed" in step["error"]
    assert step["diagnostics"]["recent_failures"][0]["code"] == "image_pull_failed"
    assert step["teardown_ok"] is True and held(platform) == []
    assert options.metrics.values("StepSucceeded", App="cpu") == [0.0]


def test_delete_mode_deletes_once_and_confirms(make_options, platform):
    run = CanaryRun(make_options(raw=delete_mode(), apps=("cpu",)))
    assert run.execute() == PASSED, messages(run)
    assert deleted(platform) == ["canary-cpu"] and platform.apps["canary-cpu"].state == "deleted"
    assert run.record["steps"][1]["teardown"] == "deleted" and held(platform) == []


def test_refused_delete_falls_back_to_suspend_and_gives_no_verdict(make_options, platform):
    """Today's API: service keys cannot delete apps. Nothing may stay held; the gate gets no verdict."""
    platform.delete_forbidden = True
    run = CanaryRun(make_options(raw=delete_mode(), apps=("cpu",), roles=("candidate",)))
    assert run.execute() == REFUSED
    assert run.record["outcome"] == "no_verdict" and DELETE_FORBIDDEN in run.record["problems"]
    assert run.record["steps"][0]["teardown"] == "suspended" and held(platform) == []


def test_a_suspended_app_is_resumed_before_its_deploy(make_options, platform):
    platform.apps["canary-cpu"] = FakeApp(["ready"], admission="suspended")
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == PASSED, messages(run)
    assert run.record["steps"][0]["resumed_existing_app"] is True
    assert traffic(platform, "resume") == ["canary-cpu"] and held(platform) == []


def test_a_suspension_that_never_releases_its_machine_is_a_leak(make_options, platform):
    platform.suspend_stuck.add("canary-cpu")
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == LEAKED and run.record["leaks"] == ["canary-cpu"]


def test_a_revoked_session_key_gives_no_verdict(make_options, platform):
    platform.revoked_session_keys = True
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == REFUSED and "rotate-keys" in messages(run)
    assert held(platform) == []


def test_bootstrap_creates_and_suspends_the_apps_without_session_keys(make_options, platform):
    options = make_options(apps=("cpu",), roles=("candidate",), keys={"deploy": Key(DEPLOY_KEY)})
    options.bootstrap = True
    run = CanaryRun(options)
    assert run.execute() == REFUSED and "bootstrap run" in messages(run)
    assert platform.apps["canary-cpu"].traffic_phase() == "suspended"
    assert not [call for call in platform.calls if call[1] == "connect"]


@pytest.mark.parametrize(
    "error,code",
    [
        ("sema-app: organization API returned HTTP 500: internal error", FAILED),
        ("sema-app: organization API returned HTTP 403: forbidden", REFUSED),
    ],
)
def test_preflight_api_failure_is_a_verdict_but_a_refused_key_is_not(
    make_options, platform, error, code
):
    platform.list_fails = error
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == code
    assert deployed(platform) == []


def test_unconfirmed_delete_is_a_leak(make_options, platform):
    platform.delete_stuck.add("canary-cpu")
    options = make_options(raw=delete_mode(), apps=("cpu",), roles=("candidate",))
    run = CanaryRun(options)
    assert run.execute() == LEAKED
    assert run.record["leaks"] == ["canary-cpu"] and run.record["outcome"] == "leak"
    assert deleted(platform).count("canary-cpu") == 3  # retried
    assert options.metrics.values("TeardownFailed") == [1.0]
    assert options.store.get_json(canary_store.LOCK_KEY) is None


def test_interrupt_during_start_up_still_tears_down(make_options, platform):
    platform.interrupt_on_status = 4
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == REFUSED  # no verdict
    assert "interrupted" in messages(run)
    assert "canary-cpu" in traffic(platform, "suspend") and held(platform) == []


def test_a_canary_bug_still_tears_down_and_fails(make_options, platform, monkeypatch):
    def broken(*_args, **_kwargs):
        raise ZeroDivisionError("bug")

    monkeypatch.setattr(CanaryRun, "request", broken)
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == REFUSED  # a canary bug is no verdict on the release
    assert "ZeroDivisionError" in messages(run)
    assert held(platform) == []


def test_leftovers_are_swept_before_the_run(make_options, tmp_path):
    from conftest import FakePlatform

    platform = FakePlatform(scripts={"canary-cpu": CPU_SCRIPT}, leftovers=["canary-llm-8b"])
    # Deleted and suspended apps hold nothing and are left alone.
    platform.apps["canary-old"] = FakeApp(["ready"], state="deleted")
    platform.apps["canary-parked"] = FakeApp(["ready"], admission="suspended")
    options = make_options(apps=("cpu",), roles=("candidate",))
    options.clis["candidate"].runner = platform
    run = CanaryRun(options)
    assert run.execute() == PASSED, messages(run)
    assert run.record["swept"] == ["canary-llm-8b"]
    assert traffic(platform, "suspend")[0] == "canary-llm-8b" and held(platform) == []


def test_enforced_slo_breach_fails_but_report_only_does_not(make_options, platform):
    raw = config_dict()
    raw["apps"]["cpu"]["slo"]["ready_s"] = {"max": 10, "enforce": True}
    run = CanaryRun(make_options(raw=raw, apps=("cpu",), roles=("candidate",)))
    assert run.execute() == FAILED and "SLO ready_s 42.5 > 10.0s" in messages(run)
    raw["apps"]["cpu"]["slo"]["ready_s"] = {"max": 10, "enforce": False}
    run = CanaryRun(make_options(raw=raw, apps=("cpu",), roles=("candidate",)))
    assert run.execute() == PASSED
    assert [s["ok"] for s in run.record["steps"][0]["slo"] if s["name"] == "ready_s"] == [False]


def test_wrong_echo_reply_fails(make_options, platform):
    platform.connect_bytes = 1
    run = CanaryRun(make_options(apps=("cpu",), roles=("candidate",)))
    assert run.execute() == FAILED and "echo returned 1 bytes" in messages(run)


def test_nightly_without_a_candidate_uses_the_published_cli_once(make_options, platform):
    run = CanaryRun(make_options(apps=("cpu",), roles=("published",)))
    assert run.execute() == PASSED
    assert [s["cli"] for s in run.record["steps"]] == ["published"]
