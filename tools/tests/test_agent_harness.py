"""Automatic-compaction handovers preserve dirty work, evidence, budgets and one writer."""

import concurrent.futures
import hashlib
import json
import subprocess
import sys
from pathlib import Path

import pytest

from tools import agent_harness as harness


@pytest.fixture
def checkout(tmp_path):
    root = tmp_path / "checkout"
    root.mkdir()
    subprocess.run(["git", "init", "-q", str(root)], check=True)
    (root / ".gitignore").write_text(".agent-harness/\n")
    (root / "evidence.json").write_text('{"status":"fail","gpu":"H100"}\n')
    state = {
        "schema_version": 1,
        "objective": "Diagnose the exact worker readiness failure.",
        "status": "H100 stopped safely before mutation.",
        "blocker": "Grouped worker predicate.",
        "next_steps": ["Add read-only predicate diagnostics, keep every refusal."],
        "constraints": ["Keep dirty files. No new GPU spending."],
        "evidence": [
            {
                "path": "evidence.json",
                "claim": "Failed H100 evidence, preserved.",
                "sha256": hashlib.sha256((root / "evidence.json").read_bytes()).hexdigest(),
            }
        ],
        "environment": {"engine_source": "/tmp/pinned-engine"},
        "active_resources": [],
        "safe_to_handoff": True,
        "project_id": "test-project",
        "automatic_codex_handoff": True,
    }
    (root / "docs/context").mkdir(parents=True)
    (root / harness.STATE).write_text(json.dumps(state))
    (root / "docs/verification").mkdir()
    (root / "docs/verification/gpu-budget.json").write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": 57.443328,
                "entries": [
                    {"id": "retained-failed-attempt", "reserved_usd": 57.409995, "gpu": True}
                ],
            }
        )
    )
    subprocess.run(["git", "-C", str(root), "add", "."], check=True)
    subprocess.run(
        [
            "git",
            "-C",
            str(root),
            "-c",
            "user.name=Harness test",
            "-c",
            "user.email=harness@example.invalid",
            "commit",
            "-qm",
            "Fixture",
        ],
        check=True,
    )
    (root / "unfinished.py").write_text("VALUE = 1\n")
    return root


def prepared(root):
    return harness.prepare(root, "source-session", "auto")


def event(name, **kwargs):
    return {"hook_event_name": name, "session_id": "source-session", **kwargs}


def test_snapshot_includes_untracked_work_and_both_agent_prompts_without_transcript(
    checkout, tmp_path
):
    transcript = tmp_path / "private-transcript"
    credential = "ak-" + "A" * 22
    transcript.write_text(credential)
    result = harness.hook(
        checkout, event("PreCompact", trigger="auto", transcript_path=str(transcript))
    )
    assert result["continue"] is True
    latest = json.loads((checkout / harness.RUNTIME / "latest.json").read_text())
    packet = harness.read_packet(checkout, latest["id"])
    assert "unfinished.py" in {item["path"] for item in packet["working_tree"]["changes"]}
    assert packet["budget"]["reserved_usd"] == 57.409995
    assert packet["budget"]["new_spending_authorized_by_handover"] is False
    folder = checkout / harness.RUNTIME / "handovers" / packet["id"]
    for name in ("state.json", "CODEX.md", "CLAUDE.md"):
        text = (folder / name).read_text()
        assert credential not in text and str(transcript) not in text
    assert "H100" in (folder / "CLAUDE.md").read_text()
    assert (checkout / "unfinished.py").read_text() == "VALUE = 1\n"
    harness.verify(checkout, packet)


def test_duplicate_precompact_is_idempotent_and_automatic_continuation_selects_native_tool(
    checkout,
):
    first = prepared(checkout)
    assert prepared(checkout)["id"] == first["id"]
    response = harness.hook(checkout, event("SessionStart", source="compact"))
    context = response["hookSpecificOutput"]["additionalContext"]
    assert "dispatch-claim" in context and "create_thread" in context and "Do not fork" in context
    assert len(list((checkout / harness.RUNTIME / "handovers").iterdir())) == 1


@pytest.mark.parametrize(
    "failure",
    ["changed_file", "changed_evidence", "changed_budget", "secret", "live_job", "unsafe"],
)
def test_stale_or_unsafe_state_refuses_dispatch(checkout, failure):
    packet = prepared(checkout)
    if failure == "changed_file":
        (checkout / "unfinished.py").write_text("VALUE = 2\n")
    elif failure == "changed_evidence":
        (checkout / "evidence.json").write_text('{"status":"pass"}')
    elif failure == "changed_budget":
        (checkout / "docs/verification/gpu-budget.json").write_text(
            '{"entries":[],"approved_compute_allowance_usd":1}'
        )
    else:
        state = json.loads((checkout / harness.STATE).read_text())
        if failure == "secret":
            state["status"] = "as-" + "B" * 22
        elif failure == "live_job":
            state["active_resources"] = [{"id": "owned-gpu", "cleanup": "terminate and confirm"}]
        else:
            state["safe_to_handoff"] = False
        (checkout / harness.STATE).write_text(json.dumps(state))
        if failure == "secret":
            with pytest.raises(harness.HandoverError, match="credentials"):
                prepared(checkout)
            return
        packet = prepared(checkout)
    with pytest.raises(harness.HandoverError):
        harness.dispatch_claim(checkout, packet["id"], "source-session")


def test_concurrent_dispatch_claims_allow_only_one_native_launch(checkout):
    packet = prepared(checkout)

    def dispatch():
        try:
            harness.dispatch_claim(checkout, packet["id"], "source-session")
            return True
        except harness.HandoverError:
            return False

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        assert sorted(pool.map(lambda unused: dispatch(), range(2))) == [False, True]
    result = harness.hook(checkout, event("SessionStart", source="compact"))
    assert "Do not create another chat" in result["hookSpecificOutput"]["additionalContext"]


def test_successor_waits_for_registration_and_old_writer_is_fenced(checkout):
    packet = prepared(checkout)
    identity = packet["id"]
    launch = harness.dispatch_claim(checkout, identity, "source-session")
    assert launch["target"] == {
        "type": "project",
        "projectId": "test-project",
        "environment": {"type": "local"},
    }
    assert "model" not in launch
    with pytest.raises(harness.HandoverError):
        harness.claim(checkout, identity, "successor-session")
    invoke = event("PreToolUse", tool_name="mcp__codex_app__create_thread")
    assert harness.hook(checkout, invoke) == {}
    assert harness.hook(checkout, invoke)["hookSpecificOutput"]["permissionDecision"] == "deny"
    harness.register(checkout, identity, "source-session", "successor-session")
    before_claim = {
        **event("PreToolUse", tool_name="Bash"),
        "session_id": "successor-session",
        "tool_input": {"command": "touch should-not-run"},
    }
    assert (
        harness.hook(checkout, before_claim)["hookSpecificOutput"]["permissionDecision"] == "deny"
    )
    assert harness.claim(checkout, identity, "successor-session")["writer"] == "successor-session"
    assert harness.hook(checkout, before_claim) == {}
    denied = harness.hook(
        checkout, event("PreToolUse", tool_name="apply_patch", tool_input={"command": "patch"})
    )
    assert denied["hookSpecificOutput"]["permissionDecision"] == "deny"
    assert (
        harness.hook(checkout, event("PreToolUse", tool_name="mcp__codex_app__wait_threads")) == {}
    )


def test_claude_takeover_requires_release_and_new_session(checkout):
    packet = prepared(checkout)
    identity = packet["id"]
    harness.dispatch_claim(checkout, identity, "source-session")
    harness.register(checkout, identity, "source-session", "successor-session")
    harness.claim(checkout, identity, "successor-session")
    with pytest.raises(harness.HandoverError):
        harness.claim(checkout, identity, "claude-session", "claude")
    with pytest.raises(harness.HandoverError):
        harness.release(checkout, identity, "foreign-session")
    harness.release(checkout, identity, "successor-session")
    with pytest.raises(harness.HandoverError):
        harness.claim(checkout, identity, "source-session", "claude")
    assert (
        harness.claim(checkout, identity, "claude-session", "claude")["writer"] == "claude-session"
    )


@pytest.mark.parametrize("relative", ["../outside", "/tmp/outside"])
def test_evidence_paths_cannot_escape_the_checkout(checkout, relative):
    state = json.loads((checkout / harness.STATE).read_text())
    state["evidence"][0]["path"] = relative
    (checkout / harness.STATE).write_text(json.dumps(state))
    with pytest.raises(harness.HandoverError, match="relative"):
        prepared(checkout)


def test_manual_compaction_saves_context_without_automatically_creating_chat(checkout):
    harness.prepare(checkout, "source-session", "manual")
    response = harness.hook(checkout, event("SessionStart", source="compact"))
    assert "dispatch-claim" not in response["hookSpecificOutput"]["additionalContext"]


def test_control_command_does_not_allow_shell_or_arbitrary_python(checkout):
    def accepted(command):
        return harness.control_command(checkout, {"tool_input": {"command": command}})

    assert accepted("python3 tools/agent_harness.py register --handover abc")
    assert not accepted("python3 -c 'print(1)'")
    assert not accepted("python3 tools/agent_harness.py register; touch unsafe")
    assert not accepted("python3 tools/agent_harness.py register $(touch unsafe)")


def test_staging_change_is_stale_even_when_working_bytes_and_porcelain_are_unchanged(checkout):
    path = checkout / "evidence.json"
    original = path.read_bytes()
    path.write_bytes(original + b" ")
    subprocess.run(["git", "-C", str(checkout), "add", "evidence.json"], check=True)
    path.write_bytes(original)
    packet = prepared(checkout)
    path.write_bytes(original + b"  ")
    subprocess.run(["git", "-C", str(checkout), "add", "evidence.json"], check=True)
    path.write_bytes(original)
    with pytest.raises(harness.HandoverError, match="checkout_or_budget"):
        harness.verify(checkout, packet)


def test_fresh_manual_packet_can_be_released_to_claude_without_creating_codex_chat(checkout):
    packet = harness.prepare(checkout, "source-session", "manual")
    harness.release(checkout, packet["id"], "source-session")
    assert harness.claim(checkout, packet["id"], "claude-session", "claude")["agent"] == "claude"


def test_successor_can_prepare_next_generation_but_foreign_writer_cannot(checkout):
    first = prepared(checkout)
    with pytest.raises(harness.HandoverError, match="another_writer"):
        harness.prepare(checkout, "foreign-session", "auto")
    harness.dispatch_claim(checkout, first["id"], "source-session")
    harness.register(checkout, first["id"], "source-session", "successor-session")
    harness.claim(checkout, first["id"], "successor-session")
    (checkout / "unfinished.py").write_text("VALUE = 2\n")
    second = harness.prepare(checkout, "successor-session", "auto")
    assert second["id"] != first["id"]
    harness.dispatch_claim(checkout, second["id"], "successor-session")


def test_manual_release_cannot_abandon_active_jobs(checkout):
    state_path = checkout / harness.STATE
    state = json.loads(state_path.read_text())
    state["active_resources"] = [{"id": "running-test", "owner": "source-session"}]
    state["safe_to_handoff"] = False
    state_path.write_text(json.dumps(state))
    packet = prepared(checkout)
    with pytest.raises(harness.HandoverError, match="active_resources"):
        harness.release(checkout, packet["id"], "source-session")
    assert (
        "dispatch-claim"
        not in harness.hook(checkout, event("SessionStart", source="compact"))[
            "hookSpecificOutput"
        ]["additionalContext"]
    )


def test_cli_native_payloads_and_invalid_packet_id(checkout):
    script = Path(harness.__file__).resolve()

    def invoke(*args, payload=None):
        return subprocess.run(
            [sys.executable, str(script), *args, "--root", str(checkout)],
            input=json.dumps(payload) if payload else None,
            text=True,
            capture_output=True,
            check=False,
        )

    prepared_result = invoke("hook", payload=event("PreCompact", trigger="auto"))
    assert prepared_result.returncode == 0
    assert json.loads(prepared_result.stdout)["continue"] is True
    restored = invoke("hook", payload=event("SessionStart", source="compact"))
    output = json.loads(restored.stdout)["hookSpecificOutput"]
    assert output["hookEventName"] == "SessionStart"
    assert "dispatch-claim" in output["additionalContext"]
    missing = invoke("verify")
    assert missing.returncode != 0 and "handover_id_required" in missing.stderr
