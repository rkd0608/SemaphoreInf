"""The canary's parts: the CLI fence, config checks, phase timeline, lock, faults and report."""

from __future__ import annotations

import hashlib
import io
import json
import os
import stat
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

import canary_apps
import canary_config
import canary_faults
import canary_report
import canary_store
import canary_timeline as timeline
import pytest
from canary_cli import (
    CanaryRefused,
    Outcome,
    SemaCli,
    fetch_published,
    last_json,
    redact,
    subprocess_runner,
)
from canary_run import FAILED, PASSED, Key
from conftest import DEPLOY_KEY, ORG, SESSION_KEY, FakeClock, FakePlatform, config_dict, status


def cli(tmp_path, runner, **overrides) -> SemaCli:
    fields = {
        "binary": tmp_path / "sema",
        "role": "candidate",
        "origin": "https://api.example",
        "org": ORG,
        "deploy_key": DEPLOY_KEY,
        "home": tmp_path / "home",
        "runner": runner,
    }
    return SemaCli(**{**fields, **overrides})


# -- the CLI fence -------------------------------------------------------------------------------


@pytest.mark.parametrize(
    "field,value,message",
    [
        ("deploy_key", "usr_" + "1" * 64, "service key"),
        ("deploy_key", "", "service key"),
        ("org", "", "canary org"),
        ("org", "org_short", "canary org"),
        ("origin", "http://api.example", "https"),
    ],
)
def test_cli_refuses_bad_identity(tmp_path, field, value, message):
    with pytest.raises(CanaryRefused, match=message):
        cli(tmp_path, FakePlatform(), **{field: value})


@pytest.mark.parametrize(
    "args,kwargs,message",
    [
        (["org-key", "create"], {}, "not a canary command"),
        (["app", "replace", "--name", "canary-cpu"], {}, "not a canary command"),
        (["auth", "login"], {}, "not a canary command"),
        (
            ["app", "status", "--name", "canary-cpu", "--org", "org_" + "b" * 64],
            {},
            "choose the organization",
        ),
        (["app", "status", "--name", "canary-cpu", "--org=org_x"], {}, "choose the organization"),
        (["app", "delete", "--name", "customer-api"], {}, "canary app"),
        (["connect", "--app", "prod-llm"], {}, "canary app"),
        (["app", "status", "--name", "canary-cpu"], {"key": "usr_" + "1" * 64}, "service key"),
        (["app", "status"], {"app": "customer"}, "canary app name"),
    ],
)
def test_cli_refuses_anything_outside_the_canary(tmp_path, args, kwargs, message):
    platform = FakePlatform()
    with pytest.raises(CanaryRefused, match=message):
        cli(tmp_path, platform).call(args, **kwargs)
    assert platform.calls == []


def test_cli_environment_is_private_and_scrubbed(tmp_path, monkeypatch):
    monkeypatch.setenv("SEMA_APP_ADMIN_TOKEN", "admin-secret")
    monkeypatch.setenv("SEMA_ORG", "org_" + "c" * 64)
    monkeypatch.setenv("SEMA_API_KEY", "usr_" + "9" * 64)
    monkeypatch.setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
    monkeypatch.setenv("HOME", "/Users/operator")
    env = cli(tmp_path, FakePlatform()).environment(SESSION_KEY)
    assert env["SEMA_API_KEY"] == SESSION_KEY and env["SEMA_API_URL"] == "https://api.example"
    assert env["HOME"] == str(tmp_path / "home") and env["SEMA_CONFIG_DIR"] == str(
        tmp_path / "home/config"
    )
    assert not {"SEMA_APP_ADMIN_TOKEN", "SEMA_ORG", "AWS_SECRET_ACCESS_KEY"} & set(env)


def test_real_subprocess_sees_only_the_scrubbed_environment(tmp_path, monkeypatch):
    """A stand-in sema-app records what it was given; the operator's tokens never reach it."""
    dump = tmp_path / "seen.json"
    fake = tmp_path / "sema-app"
    fake.write_text(
        f"#!{sys.executable}\nimport json, os, sys\n"
        f"json.dump({{'argv': sys.argv, 'env': dict(os.environ)}}, open({str(dump)!r}, 'w'))\n"
        "print(json.dumps({'data': [{'app': 'canary-cpu'}]}))\n"
    )
    fake.chmod(fake.stat().st_mode | stat.S_IEXEC)
    monkeypatch.setenv("SEMA_APP_ADMIN_TOKEN", "admin-secret")
    sema = cli(tmp_path, subprocess_runner, binary=fake)
    assert [a["app"] for a in sema.list_apps()] == ["canary-cpu"]
    seen = json.loads(dump.read_text())
    assert seen["argv"][1:] == ["app", "list", "--output", "json", "--org", ORG]
    assert "SEMA_APP_ADMIN_TOKEN" not in seen["env"] and seen["env"]["SEMA_API_KEY"] == DEPLOY_KEY


def test_status_distinguishes_missing_from_broken(tmp_path):
    def runner(argv, env, cwd, timeout):
        if "canary-gone" in argv:
            return Outcome(
                1, "", "organization API returned HTTP 404: organization resource not found"
            )
        return Outcome(1, "", "HTTP 500")

    sema = cli(tmp_path, runner)
    assert sema.status("canary-gone") is None
    with pytest.raises(Exception, match="HTTP 500"):
        sema.status("canary-cpu")


def test_redact_and_last_json():
    assert redact("key svc_" + "a" * 64 + " and usr_abcdefghij") == "key svc_… and usr_…"
    assert redact("grant sg_ABCDEFGHijklmnop") == "grant sg_…"
    assert last_json('progress\n{"data": {"phase": "deleted"}}\n') == {"data": {"phase": "deleted"}}
    assert last_json("nothing") == {}


class FakeHTTP:
    def __init__(self, files):
        self.files = files

    def __call__(self, url, timeout):
        return io.BytesIO(self.files[url])


def test_published_cli_is_checked_against_sha256sums(tmp_path, monkeypatch):
    import canary_cli

    monkeypatch.setattr(canary_cli, "platform_name", lambda: ("linux", "amd64"))
    binary = b"\x7fELF fake sema-app"
    origin = "https://get.example"
    name = "sema-app-v0.4.1-linux-amd64"
    files = {
        f"{origin}/latest": b"v0.4.1\n",
        f"{origin}/v0.4.1/SHA256SUMS": f"{hashlib.sha256(binary).hexdigest()}  {name}\n".encode(),
        f"{origin}/v0.4.1/{name}": binary,
    }
    path, version = fetch_published(origin, tmp_path, opener=FakeHTTP(files))
    assert version == "v0.4.1" and path.read_bytes() == binary and os.access(path, os.X_OK)
    files[f"{origin}/v0.4.1/{name}"] = b"tampered"
    with pytest.raises(RuntimeError, match="does not match"):
        fetch_published(origin, tmp_path / "again", opener=FakeHTTP(files))
    files[f"{origin}/latest"] = b"v0.4.1; rm -rf /"
    with pytest.raises(RuntimeError, match="invalid version"):
        fetch_published(origin, tmp_path / "bad", opener=FakeHTTP(files))


# -- config -------------------------------------------------------------------------------------


def test_shipped_config_is_valid_and_disabled():
    config = canary_config.load()
    assert config.apps["gpu-8b"].engine == "vllm@0.10-cu128"
    assert not config.environment("prod").enabled and not config.environment("stage").enabled
    assert "api-restart" not in config.environment("prod").faults
    assert all(app.name.startswith("canary-") for app in config.apps.values())


@pytest.mark.parametrize(
    "mutate,message",
    [
        (lambda r: r["apps"]["cpu"].update(name="customer-app"), "must match"),
        (
            lambda r: r["apps"]["cpu"].update(spec_overrides={"scaling": {"max_replicas": 4}}),
            "one replica",
        ),
        (lambda r: r["apps"]["cpu"].update(spec_overrides={"name": "x"}), "outside spec_overrides"),
        (lambda r: r["environments"]["prod"].update(faults=["api-restart"]), "other organizations"),
        (lambda r: r["environments"]["prod"].update(canary_org="org_1"), "org_<64 hex>"),
        (
            lambda r: r["environments"]["prod"].update(
                key_parameter_prefix="/semaphore/stage/canary"
            ),
            "/semaphore/prod/",
        ),
        (lambda r: r["environments"]["prod"].update(apps=["nope"]), "unknown apps"),
        (
            lambda r: r["apps"]["gpu-8b"]["weights"]["huggingface"].update(revision="main"),
            "full commit",
        ),
        (lambda r: r["apps"]["gpu-8b"].update(build="docker"), "no Dockerfile"),
        (lambda r: r["apps"]["cpu"].update(slo={"ready_s": {"max": 0}}), "max > 0"),
        # ADR-147: a canary engine is a published catalog entry for the app's GPU.
        (lambda r: r["apps"]["gpu-8b"].update(engine="vllm@9.9-cu13"), "not in the engine catalog"),
        (lambda r: r["apps"]["gpu-8b"].update(engine="vllm@0.32-cu129"), "not published"),
        (lambda r: r["apps"]["gpu-8b"].update(gpu={"type": "A10G", "count": 1}), "not tested on"),
        (
            lambda r: r["apps"]["gpu-8b"].update(deploy_with=["candidate", "published"]),
            "candidate CLI",
        ),
        (
            lambda r: r["apps"]["gpu-8b"]["spec_overrides"].update(image="x@sha256:" + "1" * 64),
            "no image",
        ),
    ],
)
def test_config_rejects_unsafe_settings(mutate, message):
    raw = config_dict()
    mutate(raw)
    with pytest.raises(canary_config.ConfigError, match=message):
        canary_config.parse(raw)


# -- timeline ---------------------------------------------------------------------------------


@pytest.mark.parametrize(
    "phase",
    [
        "submitted",
        "preparation",
        "machine_boot",
        "weight_download",
        "image_pull",
        "app_start",
        "gateway_probe",
        "ready",
    ],
)
def test_classify_each_phase(phase):
    assert timeline.classify(status(phase)) == phase


def test_phase_seconds_sum_time_until_ready_in_any_order():
    samples = [
        timeline.Sample(0, "preparation"),
        timeline.Sample(30, "machine_boot"),
        timeline.Sample(90, "weight_download"),
        timeline.Sample(100, "machine_boot"),
        timeline.Sample(110, "weight_download"),
        timeline.Sample(400, "app_start"),
        timeline.Sample(460, "ready"),
        timeline.Sample(470, "ready"),
    ]
    assert timeline.phase_seconds(samples) == {
        "preparation": 30,
        "machine_boot": 70,
        "weight_download": 300,
        "app_start": 60,
    }
    assert timeline.first_ready(samples) == 460
    assert timeline.phase_seconds(samples[:3], end=200) == {
        "preparation": 30,
        "machine_boot": 60,
        "weight_download": 110,
    }


def test_draining_allocations_do_not_count_as_starting():
    answer = status("ready")
    answer["data"]["runtime"]["revisions"][0]["readiness"] = "waiting_for_replica"
    answer["data"]["runtime"]["replicas"] = []
    answer["data"]["runtime"]["allocations"] = [
        {"allocation_id": "a", "revision_id": "rev_1", "phase": "draining"}
    ]
    assert timeline.classify(answer) == "submitted"


# -- store and lock --------------------------------------------------------------------------------


def test_lock_is_exclusive_until_stale(tmp_path):
    store = canary_store.LocalStore(tmp_path)
    now = datetime(2026, 12, 16, tzinfo=UTC)
    canary_store.acquire_lock(store, "a", now, 3600)
    with pytest.raises(canary_store.LockHeld):
        canary_store.acquire_lock(store, "b", now + timedelta(minutes=30), 3600)
    canary_store.release_lock(store, "b")  # not the holder: no effect
    assert store.get_json(canary_store.LOCK_KEY)["run_id"] == "a"
    canary_store.acquire_lock(store, "b", now + timedelta(hours=2), 3600)
    assert store.get_json(canary_store.LOCK_KEY)["run_id"] == "b"


def test_stale_lock_takeover_is_conditional_on_the_version_read(tmp_path):
    """Two runs that both read the same stale lock cannot both take it."""
    store = canary_store.LocalStore(tmp_path)
    now = datetime(2026, 12, 16, tzinfo=UTC)
    canary_store.acquire_lock(store, "dead", now, 60)
    _, stale = store.get_with_etag(canary_store.LOCK_KEY)
    later = now + timedelta(hours=1)
    canary_store.acquire_lock(store, "first", later, 3600)
    assert store.replace_json(canary_store.LOCK_KEY, {"run_id": "second"}, stale) is False
    assert store.get_json(canary_store.LOCK_KEY)["run_id"] == "first"


def test_a_lock_holder_is_judged_by_its_own_expiry(tmp_path):
    store = canary_store.LocalStore(tmp_path)
    now = datetime(2026, 12, 16, tzinfo=UTC)
    canary_store.acquire_lock(store, "gpu-release", now, 9300)
    with pytest.raises(canary_store.LockHeld):  # a CPU run plans only 1 h, but the holder runs on
        canary_store.acquire_lock(store, "cpu", now + timedelta(hours=2), 3600)


def test_s3_takeover_and_read_use_etags():
    calls = []

    def aws(*args, **_kwargs):
        calls.append(args)
        if args[:2] == ("s3api", "get-object"):
            Path(args[-1]).write_text('{"run_id": "dead"}')
            return '{"ETag": "\\"abc\\""}'
        return "{}"

    store = canary_store.S3Store("prod-artifacts-1", aws)
    assert store.get_with_etag("canary/lock.json") == ({"run_id": "dead"}, '"abc"')
    assert store.replace_json("canary/lock.json", {"run_id": "b"}, '"abc"') is True
    assert calls[-1][-2:] == ("--if-match", '"abc"')


def test_kill_running_stops_a_cli_process_group(tmp_path):
    import threading
    import time

    from canary_cli import kill_running

    child = tmp_path / "slow"
    child.write_text("#!/bin/sh\nsleep 30 &\nsleep 30\n")
    child.chmod(0o755)
    result = {}
    thread = threading.Thread(
        target=lambda: result.update(o=subprocess_runner([str(child)], {}, None, 60))
    )
    started = time.monotonic()
    thread.start()
    time.sleep(0.3)
    assert kill_running() == 1
    thread.join(10)
    assert not thread.is_alive() and time.monotonic() - started < 10
    assert result["o"].code != 0


def test_s3_store_uses_conditional_put_for_the_lock():
    calls = []

    def aws(*args, **_kwargs):
        calls.append(args)
        if "--if-none-match" in args and len(calls) > 1:
            raise RuntimeError(
                "An error occurred (PreconditionFailed) when calling the PutObject operation"
            )
        return "{}"

    store = canary_store.S3Store("prod-artifacts-1", aws)
    assert store.create_json("canary/lock.json", {"run_id": "a"}) is True
    assert store.create_json("canary/lock.json", {"run_id": "b"}) is False
    assert calls[0][:2] == ("s3api", "put-object") and calls[0][-2:] == ("--if-none-match", "*")


def test_cloudwatch_metrics_batch_into_the_canary_namespace():
    sent = []
    metrics = canary_store.CloudWatchMetrics("prod", lambda *a, **k: sent.append(a) or "")
    metrics.add("ReadySeconds", 42, App="cpu", Cli="candidate")
    metrics.flush()
    assert sent[0][:4] == ("cloudwatch", "put-metric-data", "--namespace", "Semafore/Canary")
    data = json.loads(sent[0][5])
    assert data[0]["Dimensions"][0] == {"Name": "Environment", "Value": "prod"}


# -- weights -----------------------------------------------------------------------------------


def test_pin_weights_uses_lfs_digests_and_hashes_small_files():
    repo, rev = "Qwen/Qwen3-8B", "f" * 40
    config_bytes = b'{"architectures": ["Qwen3ForCausalLM"]}'
    tree = [
        {
            "type": "file",
            "path": "model-00001-of-00005.safetensors",
            "lfs": {"oid": "a" * 64, "size": 3_900_000_000},
        },
        {"type": "file", "path": "config.json"},
        {"type": "file", "path": "README.md"},
        {"type": "directory", "path": "figures"},
    ]
    files = {
        f"https://huggingface.co/api/models/{repo}/tree/{rev}?recursive=true": json.dumps(
            tree
        ).encode(),
        f"https://huggingface.co/{repo}/resolve/{rev}/config.json": config_bytes,
    }
    pinned = canary_apps.pin_weights(repo, rev, FakeHTTP(files))
    assert pinned == [
        {
            "path": "config.json",
            "size": len(config_bytes),
            "sha256": hashlib.sha256(config_bytes).hexdigest(),
        },
        {"path": "model-00001-of-00005.safetensors", "size": 3_900_000_000, "sha256": "a" * 64},
    ]
    with pytest.raises(ValueError):
        canary_apps.pin_weights(repo, "main", FakeHTTP(files))


# -- faults ------------------------------------------------------------------------------------


def nebius_listing(*labels):
    return {
        "items": [
            {"metadata": {"id": f"computeinstance-{n}", "labels": label}}
            for n, label in enumerate(labels)
        ]
    }


def test_find_worker_needs_exactly_one_canary_match():
    tools = canary_faults.FaultTools(
        nebius=lambda *a: nebius_listing(
            {"semaphore-allocation": "alloc_1", "semaphore-cluster": "stage-cluster"},
            {"semaphore-allocation": "alloc_2", "semaphore-cluster": "stage-cluster"},
            {"semaphore-allocation": "alloc_1", "semaphore-cluster": "prod-cluster"},
        ),
        aws=None,
        nebius_project="project-1",
        restart_api=None,
    )
    worker = canary_faults.find_worker(tools, "alloc_1", "stage-")
    assert worker == canary_faults.Worker("nebius", "computeinstance-0", "alloc_1")
    with pytest.raises(CanaryRefused, match="matched 0"):
        canary_faults.find_worker(tools, "alloc_9", "stage-")
    dup = canary_faults.FaultTools(
        nebius=lambda *a: nebius_listing(
            *[{"semaphore-allocation": "a", "semaphore-cluster": "stage-x"}] * 2
        ),
        aws=None,
        nebius_project="p",
        restart_api=None,
    )
    with pytest.raises(CanaryRefused, match="matched 2"):
        canary_faults.find_worker(dup, "a", "stage-")


def test_api_restart_is_refused_on_prod(make_options):
    options = make_options(apps=("cpu",))
    prod = canary_config.parse(config_dict()).environment("prod")
    options.env = prod
    tools = canary_faults.FaultTools(None, None, "", lambda: None)
    with pytest.raises(CanaryRefused):
        canary_faults.FaultRun(options, "api-restart", tools)


def test_worker_kill_during_weight_download_recovers(make_options, platform):
    platform.scripts["canary-llm-8b"] = [
        "preparation",
        "machine_boot",
        "weight_download",
        "machine_boot",
        "weight_download",
        "image_pull",
        "app_start",
        "ready",
    ]
    actions = []

    def nebius(*args):
        actions.append(args)
        if args[:3] == ("compute", "instance", "list"):
            return nebius_listing(
                {"semaphore-allocation": "alloc_1", "semaphore-cluster": "stage-c"}
            )
        if args[:3] == ("compute", "instance", "get"):
            return {"status": {"state": "DELETED"}}
        return {}

    tools = canary_faults.FaultTools(
        nebius=nebius, aws=None, nebius_project="project-1", restart_api=None
    )
    run = canary_faults.FaultRun(
        make_options(apps=("gpu-8b",), allow_gpu=True), "worker-kill", tools
    )
    assert run.execute() == PASSED, run.record["failures"]
    step = run.record["steps"][0]
    assert step["injected"]["phase"] == "weight_download"
    assert ("compute", "instance", "delete", "--id", "computeinstance-0") in actions
    assert step["recovery_s"] > 0 and platform.apps["canary-llm-8b"].traffic_phase() == "suspended"
    assert [s["name"] for s in step["slo"]] == ["first_request_s", "recovery_s"]


def test_a_worker_left_running_after_a_fault_is_a_leak(make_options, platform):
    def nebius(*args):
        if args[:3] == ("compute", "instance", "list"):
            return nebius_listing(
                {"semaphore-allocation": "alloc_1", "semaphore-cluster": "stage-c"}
            )
        if args[:3] == ("compute", "instance", "get"):
            return {"status": {"state": "STOPPED"}}
        return {}

    tools = canary_faults.FaultTools(nebius=nebius, aws=None, nebius_project="p", restart_api=None)
    run = canary_faults.FaultRun(
        make_options(apps=("gpu-8b",), allow_gpu=True), "lease-expiry", tools
    )
    assert run.execute() == 3
    assert run.record["leaks"] == ["nebius:computeinstance-0"]


def test_a_fault_that_never_triggers_fails(make_options, platform):
    platform.scripts["canary-cpu"] = ["submitted", "ready"]
    tools = canary_faults.FaultTools(None, None, "", lambda: None)
    run = canary_faults.FaultRun(make_options(apps=("cpu",)), "api-restart", tools)
    assert run.execute() == FAILED and "never reached" in run.record["failures"][0]


# -- report ------------------------------------------------------------------------------------


def test_report_summarizes_runs(make_options, platform):
    from canary_run import CanaryRun

    options = make_options(apps=("cpu",))
    CanaryRun(options).execute()
    records = canary_store.recent_records(options.store, ["2026-12-16"])
    text = canary_report.markdown(records)
    assert "| cpu/candidate | 1 | 1 | 42.5 | 0.1 |" in text.replace("0.15", "0.1")
    page = canary_report.html_page(records)
    assert page.startswith("<!DOCTYPE html>") and "<script" not in page and "<table>" in page
    assert canary_report.markdown([]).endswith("No canary runs recorded yet.\n")


def test_keys_parse_from_rotate_keys_json():
    from canary import env_keys, parse_key

    key = parse_key(json.dumps({"token": DEPLOY_KEY, "expires_at": "2027-01-15T00:00:00Z"}))
    assert key == Key(DEPLOY_KEY, datetime(2027, 1, 15, tzinfo=UTC))
    lookup = env_keys(
        {"SEMA_CANARY_DEPLOY_KEY": DEPLOY_KEY, "SEMA_CANARY_SESSION_KEY_CANARY_LLM_8B": SESSION_KEY}
    )
    assert lookup("deploy").token == DEPLOY_KEY and lookup("canary-llm-8b").token == SESSION_KEY
    assert lookup("canary-cpu") is None
    assert FakeClock().day.year == 2026
    assert Path(canary_config.CONFIG_PATH).name == "canary.json"
