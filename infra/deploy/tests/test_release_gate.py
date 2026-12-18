"""Release gates and rollback (ADR-145) against a fake environment: no AWS, no hosts."""

from __future__ import annotations

import argparse
import importlib.util
import json
import re
import sys
from pathlib import Path

import pytest

DEPLOY = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("semafore_deploy_gate", DEPLOY / "semafore_deploy.py")
deploy = importlib.util.module_from_spec(SPEC)
sys.modules["semafore_deploy_gate"] = deploy
SPEC.loader.exec_module(deploy)
gate = deploy.release_gate

OLD, NEW = "a" * 64, "b" * 64
# Today's single-zone hosts; the second relay, API host and controller are opt-in.
SINGLE_ZONE = tuple(n for n in deploy.ROLL_ORDER if n not in ("relay-b", "api-b", "controller-b"))


class FakeEnv:
    """Hosts that run whatever agent their last roll installed; S3 is a dict."""

    def __init__(self, crash_loop_with: str = "", previous: dict | None = None):
        self.config = deploy.ENVS["prod"]
        self.outputs = {"artifact_bucket": "prod-artifacts-x", "target_groups": {}}
        self.api_origin = "https://api.example"
        self.installed = dict.fromkeys(SINGLE_ZONE, OLD)
        self.restarts = dict.fromkeys(SINGLE_ZONE, 0)
        self.crash_loop_with = crash_loop_with
        self.s3: dict[str, bytes] = {}
        self.syncs: list[tuple[str, str]] = []
        self.synced: set[str] = set()
        self.commands: list[tuple[str, str]] = []
        if previous:
            self.s3["state/release.json"] = json.dumps(previous).encode()

    def nodes(self) -> dict[str, str]:
        return {name: f"i-{name}" for name in SINGLE_ZONE}

    def ssm(self, instance: str, command: str, timeout: int = 900) -> str:
        name = instance.removeprefix("i-")
        self.commands.append((name, command))
        if "sema-bootstrap.service" in command:
            self.installed[name] = re.search(r"AGENT_SHA256=([0-9a-f]{64})", command).group(1)
            return ""
        # A host check: a crash-looping API keeps being restarted by systemd.
        sha = self.installed[name]
        broken = name == "api" and sha == self.crash_loop_with
        if broken:
            self.restarts[name] += 1
        pid = 4000 + self.restarts[name]
        health = "LocalHealth=200\n"
        return (f"{gate.CHECK_MARK}\nBinarySha256={sha}\nActiveState=active\nNRestarts={self.restarts[name]}\n"
                f"MainPID={pid}\n" + (health if name in gate.API_HOSTS else ""))

    def aws(self, *args, stdin: bytes | None = None, timeout: int = 600) -> str:
        if args[:2] == ("s3", "cp"):
            source, target = args[-2], args[-1]
            if target.startswith("s3://"):
                key = target.split("/", 3)[3]
                self.s3[key] = stdin if source == "-" else b"<binary>"
                return ""
            key = source.split("/", 3)[3]
            if key not in self.s3:
                raise RuntimeError("aws s3 failed: An error occurred (404) when calling the HeadObject operation")
            return self.s3[key].decode()
        if args[:2] == ("s3", "sync"):
            source, target = [a for a in args[2:] if not a.startswith("-") and a != "wip/*"][:2]
            self.syncs.append((source, target))
            if target.startswith("s3://"):
                self.synced.add(target.split("/", 3)[3])
            return ""
        if args[:2] == ("s3", "ls"):
            return "2026-12-16 file.sql\n" if args[2].split("/", 3)[3] in self.synced else ""
        raise AssertionError(args)

    def load_outputs(self):
        return self.outputs

    def parameter(self, name):
        return "{}"

    def rolled(self) -> list[tuple[str, str]]:
        return [(name, re.search(r"AGENT_SHA256=([0-9a-f]{64})", c).group(1)[:1])
                for name, c in self.commands if "sema-bootstrap.service" in c]


@pytest.fixture
def harness(monkeypatch, tmp_path):
    state = {"canary": lambda **_: {"outcome": "pass", "run_id": "r1"}}
    monkeypatch.setattr(gate.time, "sleep", lambda _s: None)
    monkeypatch.setattr(gate, "api_healthy", lambda _origin: True)
    for name in ("publish_agent", "wait_targets", "wait_healthy", "update_fleet_catalog", "sync_api_settings",
                 "renew_gateway_certificate"):
        monkeypatch.setattr(deploy, name, lambda *a, **k: None)
    release_dir = tmp_path / "release"
    release_dir.mkdir()
    release = deploy.Release(release_dir, "newcommit", NEW, "c" * 64)
    monkeypatch.setattr(deploy, "latest_release", lambda: release)

    def download(url, sha, directory, opener=None):
        assert url.endswith(f"/agent/{sha}/sema-linux-amd64")
        path = directory / "sema-linux"
        path.write_bytes(b"old agent")
        return path

    monkeypatch.setattr(gate, "download_agent", download)
    monkeypatch.setattr(gate, "run_canary_gate", lambda env_name, **kw: state["canary"](**kw))

    def run(env: FakeEnv, **flags):
        monkeypatch.setattr(deploy, "Environment", lambda _config: env)
        args = argparse.Namespace(env="prod", release=None, canary="auto", canary_gpu=False, no_rollback=False)
        vars(args).update(flags)
        deploy.cmd_release(args)

    return state, run


def release_record(env: FakeEnv) -> dict:
    return json.loads(env.s3["state/release.json"])


# -- the host gate --------------------------------------------------------------------------------


def test_host_check_passes_for_a_stable_new_release():
    env = FakeEnv()
    env.installed["api"] = NEW
    gate.verify_host(env, "api", "i-api", NEW, sleep=lambda _s: None, healthy=lambda _o: True, log=lambda _m: None)


def test_crash_looping_api_fails_the_host_gate():
    """2026-12-16: the API crashed after a config check and systemd kept restarting it."""
    env = FakeEnv(crash_loop_with=NEW)
    env.installed["api"] = NEW
    with pytest.raises(gate.GateFailed, match="restarted during the 120s soak"):
        gate.verify_host(env, "api", "i-api", NEW, sleep=lambda _s: None, healthy=lambda _o: True)


@pytest.mark.parametrize("output,message", [
    (f"{gate.CHECK_MARK}\nBinarySha256={OLD}\nActiveState=active\nNRestarts=0\nMainPID=9\nLocalHealth=200",
     "is not the release"),
    (f"{gate.CHECK_MARK}\nBinarySha256={NEW}\nActiveState=activating\nNRestarts=3\nMainPID=0\nLocalHealth=0",
     "service is activating"),
    (f"{gate.CHECK_MARK}\nBinarySha256={NEW}\nActiveState=active\nNRestarts=0\nMainPID=9\nLocalHealth=500",
     "answered 500"),
    ("permission denied", "printed no result"),
])
def test_host_gate_rejects_wrong_binary_dead_unit_or_bad_api(output, message):
    class Host:
        api_origin = "https://api.example"

        def ssm(self, *_a, **_k):
            return output

    with pytest.raises(gate.GateFailed, match=message):
        gate.verify_host(Host(), "api", "i-1", NEW, sleep=lambda _s: None, healthy=lambda _o: True)


def test_public_health_failures_during_soak_fail_the_gate():
    env = FakeEnv()
    env.installed["api"] = NEW
    with pytest.raises(gate.GateFailed, match="public health checks in a row failed"):
        gate.verify_host(env, "api", "i-api", NEW, sleep=lambda _s: None, healthy=lambda _o: False)


def test_a_single_dropped_health_probe_is_not_an_outage():
    env = FakeEnv()
    env.installed["api"] = NEW
    answers = iter([True, False] + [True] * 30)
    gate.verify_host(env, "api", "i-api", NEW, sleep=lambda _s: None, healthy=lambda _o: next(answers),
                     log=lambda _m: None)


def test_host_check_hashes_the_running_process():
    assert "/proc/$pid/exe" in gate.host_check_command("api")


def test_analytics_has_no_release_binary_to_check():
    gate.verify_host(None, "analytics", "i-x", NEW)  # returns without touching the host


def test_host_check_command_reads_the_right_unit():
    assert "sema-turn.service" in gate.host_check_command("relay")
    assert "/opt/semaphore/sema-turn" in gate.host_check_command("relay")
    api = gate.host_check_command("api")
    assert "sema-stage.service" in api and "127.0.0.1:8080/v1/auth/providers" in api


# -- release, rollback ------------------------------------------------------------------------------


def test_release_passes_gates_and_records_canary_and_previous(harness):
    _, run = harness
    env = FakeEnv(previous={"version": "oldcommit", "agent_sha256": OLD})
    run(env)
    assert set(env.installed.values()) == {NEW}
    record = release_record(env)
    assert record["version"] == "newcommit" and record["canary"]["outcome"] == "pass"
    assert record["previous_version"] == "oldcommit"
    assert json.loads(env.s3["state/release-previous.json"])["agent_sha256"] == OLD
    assert f"state/release-scripts/{NEW}/service-bootstrap.sh" in env.s3


def test_crash_looping_api_rolls_back_every_touched_host(harness):
    _, run = harness
    env = FakeEnv(crash_loop_with=NEW, previous={"version": "oldcommit", "agent_sha256": OLD})
    env.s3[f"state/release-scripts/{OLD}/service-bootstrap.sh"] = b"# old service script\n"
    env.s3[f"state/release-scripts/{OLD}/turn-bootstrap.sh"] = b"# old turn script\n"
    env.s3[f"state/release-scripts/{OLD}/analytics-bootstrap.sh"] = b"# old analytics script\n"
    env.synced.add(f"state/release-migrations/{OLD}/")
    with pytest.raises(SystemExit, match="rolled back to oldcommit"):
        run(env)
    # The release saved its own migration files; the rollback put the previous release's back.
    bucket = "s3://" + env.outputs["artifact_bucket"]
    assert any(t == f"{bucket}/state/release-migrations/{NEW}/" for _, t in env.syncs)
    assert (f"{bucket}/state/release-migrations/{OLD}/", f"{bucket}/bootstrap/migrations/") in env.syncs
    # relay, analytics and api got the new release; controller and gateways were never touched.
    assert env.rolled() == [("relay", "b"), ("analytics", "b"), ("api", "b"),
                            ("relay", "a"), ("analytics", "a"), ("api", "a")]
    assert set(env.installed.values()) == {OLD}
    rollback_api = next(c for name, c in env.commands if name == "api" and OLD in c and "sema-bootstrap" in c)
    assert "# old service script" in rollback_api
    record = release_record(env)
    assert record["agent_sha256"] == OLD and record["rolled_back_from"] == "newcommit"
    assert "restarted during" in record["rollback_reason"]
    assert env.s3["bootstrap/sema-app"] == b"<binary>"


def test_failed_canary_rolls_back_the_whole_release(harness):
    state, run = harness

    def failing(**_):
        raise gate.GateFailed("canary fail: ['gpu-8b did not become ready']")

    state["canary"] = failing
    env = FakeEnv(previous={"version": "oldcommit", "agent_sha256": OLD})
    with pytest.raises(SystemExit, match="rolled back"):
        run(env)
    assert set(env.installed.values()) == {OLD}
    assert [name for name, sha in env.rolled() if sha == "a"] == list(SINGLE_ZONE)
    assert release_record(env)["rollback_reason"].startswith("canary fail")


def test_canary_that_cannot_run_fails_the_release_but_keeps_it(harness):
    state, run = harness

    def refused(**_):
        raise gate.CanaryNotRun("no deploy key")

    state["canary"] = refused
    env = FakeEnv(previous={"version": "oldcommit", "agent_sha256": OLD})
    with pytest.raises(SystemExit, match="canary could not run"):
        run(env)
    assert set(env.installed.values()) == {NEW}
    assert release_record(env)["canary"] == {"outcome": "not_run", "reason": "no deploy key"}


def test_no_previous_release_means_no_rollback(harness):
    _, run = harness
    env = FakeEnv(crash_loop_with=NEW)
    with pytest.raises(SystemExit, match="NOT rolled back \\(no previous release is recorded\\)"):
        run(env)


def test_no_rollback_flag_leaves_the_release(harness):
    _, run = harness
    env = FakeEnv(crash_loop_with=NEW, previous={"version": "oldcommit", "agent_sha256": OLD})
    with pytest.raises(SystemExit, match="NOT rolled back \\(--no-rollback\\)"):
        run(env, no_rollback=True)
    assert env.installed["api"] == NEW


def test_a_rollback_that_fails_says_so_loudly(harness, monkeypatch):
    _, run = harness

    def bad_download(*_a, **_k):
        raise gate.RollbackFailed("the agent does not match")

    monkeypatch.setattr(gate, "download_agent", bad_download)
    env = FakeEnv(crash_loop_with=NEW, previous={"version": "oldcommit", "agent_sha256": OLD})
    with pytest.raises(gate.RollbackFailed, match="ROLLBACK FAILED for prod"):
        run(env)


# -- the canary gate --------------------------------------------------------------------------------


def canary_enabled(monkeypatch, enabled: bool):
    sys.path.insert(0, str(DEPLOY.parent / "canary"))
    import canary_config

    raw = json.loads(canary_config.CONFIG_PATH.read_text())
    raw["environments"]["prod"].update(enabled=enabled, canary_org="org_" + "a" * 64)
    config = canary_config.parse(raw)
    monkeypatch.setattr(canary_config, "load", lambda *_a: config)


GATE_ARGS = {"allow_gpu": False, "candidate_cli": Path("/x"), "release_version": "v", "api_origin": "https://a",
             "bucket": "b", "log": lambda _m: None}


def test_canary_gate_modes(monkeypatch):
    real = gate.run_canary_gate
    canary_enabled(monkeypatch, False)
    assert real("prod", mode="off", **GATE_ARGS) == {"outcome": "skipped"}
    assert real("prod", mode="auto", **GATE_ARGS) == {"outcome": "not_enabled"}
    with pytest.raises(gate.CanaryNotRun):
        real("prod", mode="required", **GATE_ARGS)


@pytest.mark.parametrize("code,steps,raises", [
    (0, [], None),
    (1, [{"error": "x"}], gate.GateFailed),
    (3, [{"error": "x"}], gate.GateFailed),  # a failed step whose app also leaked
    (3, [{}], gate.CanaryNotRun),  # a leak alone: rolling back would not give machines back
    (2, [{"problem": "x"}], gate.CanaryNotRun),
])
def test_canary_gate_maps_exit_codes(monkeypatch, code, steps, raises):
    canary_enabled(monkeypatch, True)
    seen = {}

    def runner(env_name, **kwargs):
        seen.update(kwargs, env=env_name)
        return code, {"outcome": {0: "pass", 1: "fail", 2: "refused", 3: "leak"}[code], "run_id": "r",
                      "failures": [], "steps": steps}

    if raises:
        with pytest.raises(raises):
            gate.run_canary_gate("prod", mode="auto", runner=runner, **GATE_ARGS)
    else:
        assert gate.run_canary_gate("prod", mode="auto", runner=runner, **GATE_ARGS)["outcome"] == "pass"
    assert seen["trigger"] == "release" and seen["candidate_cli"] == Path("/x") and seen["env"] == "prod"
    assert seen["only_apps"] == ("cpu",)  # GPU apps are dropped without --canary-gpu


def test_canary_plumbing_errors_never_roll_back(monkeypatch):
    canary_enabled(monkeypatch, True)

    def runner(_env, **_kwargs):
        raise RuntimeError("get.semafore.app/latest: 503")

    with pytest.raises(gate.CanaryNotRun, match="could not run"):
        gate.run_canary_gate("prod", mode="auto", runner=runner, **GATE_ARGS)


def test_rollback_sets_aside_catalog_fields_the_previous_binary_cannot_read(harness, monkeypatch):
    state, run = harness
    pinned = []
    monkeypatch.setattr(deploy, "update_fleet_catalog",
                        lambda _env, release, **kw: pinned.append((release.agent_sha256, kw.get("features"))))

    def failing(**_):
        raise gate.GateFailed("canary fail")

    state["canary"] = failing
    env = FakeEnv(previous={"version": "oldcommit", "agent_sha256": OLD})  # recorded before ADR-150
    with pytest.raises(SystemExit, match="rolled back"):
        run(env)
    assert pinned[0] == (NEW, None)  # the release itself: this checkout's own fields
    assert pinned[-1] == (OLD, ())
    assert release_record(env)["catalog_features"] == []


def test_second_hosts_are_gated_like_their_role():
    # Hardening E13-E15: api-b gets the API's local health probe and soak; the second relay
    # and controller check their own units.
    assert "LocalHealth" in gate.host_check_command("api-b")
    assert gate.SOAK_S["api-b"] == gate.SOAK_S["api"]
    assert gate.HOST_UNITS["relay-b"] == gate.HOST_UNITS["relay"]
    assert gate.HOST_UNITS["controller-b"] == gate.HOST_UNITS["controller"]
    assert deploy.role_script_name("relay-b") == "turn-bootstrap.sh"
    assert deploy.role_script_name("api-b") == "service-bootstrap.sh"
