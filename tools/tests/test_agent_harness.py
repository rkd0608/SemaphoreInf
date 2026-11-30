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


def admit_native_launch(checkout, session="source-session"):
    invoke = event("PreToolUse", session_id=session, tool_name="mcp__codex_app__create_thread")
    assert harness.hook(checkout, invoke) == {}
    return invoke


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
    assert len(launch["prompt"]) < 1024
    assert f"{harness.RUNTIME}/handovers/{identity}/CODEX.md" in launch["prompt"]
    assert packet["task"]["objective"] not in launch["prompt"]
    with pytest.raises(harness.HandoverError):
        harness.claim(checkout, identity, "successor-session")
    with pytest.raises(harness.HandoverError, match="register_requires_owned_dispatch"):
        harness.register(checkout, identity, "source-session", "successor-session")
    invoke = admit_native_launch(checkout)
    assert harness.hook(checkout, invoke)["hookSpecificOutput"]["permissionDecision"] == "deny"
    startup = event("SessionStart", source="startup", session_id="successor-session")
    claim_command = (
        f"python3 tools/agent_harness.py claim --handover {identity} "
        "--session successor-session --wait-seconds 30"
    )
    assert (
        claim_command in harness.hook(checkout, startup)["hookSpecificOutput"]["additionalContext"]
    )
    harness.register(checkout, identity, "source-session", "successor-session")
    assert (
        claim_command in harness.hook(checkout, startup)["hookSpecificOutput"]["additionalContext"]
    )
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
    admit_native_launch(checkout)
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


def test_stale_checkpoint_leaves_native_compaction_running(checkout):
    prepared(checkout)
    (checkout / "evidence.json").write_text('{"status":"changed"}\n')
    result = subprocess.check_output(
        [sys.executable, str(Path(harness.__file__).resolve()), "hook", "--root", str(checkout)],
        input=json.dumps(event("PreCompact", trigger="auto")),
        text=True,
    )
    assert json.loads(result).get("continue", True) is True
    restored = harness.hook(checkout, event("SessionStart", source="compact"))
    context = restored["hookSpecificOutput"]["additionalContext"]
    assert "continue in the current" in context.lower()
    assert "dispatch-claim" not in context


def test_control_command_does_not_allow_shell_or_arbitrary_python(checkout):
    def accepted(command):
        return harness.control_command(
            checkout, event("PreToolUse", tool_input={"command": command})
        )

    register = f"python3 tools/agent_harness.py register --handover {'a' * 24}"
    assert accepted(register + " --session source-session --successor next-session")
    assert not accepted(register + " --session another-session --successor next-session")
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
    admit_native_launch(checkout)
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
    with pytest.raises(harness.HandoverError, match="requires_finished_jobs"):
        harness.release(checkout, packet["id"], "source-session", carry_cleanup=True)


def test_manual_release_can_transfer_cleanup_for_finished_jobs(checkout):
    state_path = checkout / harness.STATE
    state = json.loads(state_path.read_text())
    job = {"id": "finished-run", "owner": "source-session", "cleanup_only": True}
    state["active_resources"] = [job]
    state["safe_to_handoff"] = False
    state_path.write_text(json.dumps(state))
    packet = harness.prepare(checkout, "source-session", "manual")
    with pytest.raises(harness.HandoverError, match="active_resources"):
        harness.dispatch_claim(checkout, packet["id"], "source-session")
    harness.release(checkout, packet["id"], "source-session", carry_cleanup=True)
    assert harness.claim(checkout, packet["id"], "claude-session", "claude")["agent"] == "claude"
    assert harness.load_state(checkout)["active_resources"] == [job]
    with pytest.raises(harness.HandoverError, match="another_writer"):
        harness.claim(checkout, packet["id"], "another-session", "claude")


def test_recovered_released_writer_can_prepare_fresh_packet(checkout):
    first = harness.prepare(checkout, "source-session", "manual")
    harness.release(checkout, first["id"], "source-session")
    # An unowned released packet remains immutable until ownership is explicitly recovered.
    assert harness.prepare(checkout, "source-session", "manual")["id"] == first["id"]
    harness.recover(checkout, None, "source-session", True)
    (checkout / "unfinished.py").write_text("VALUE = 2\n")
    second = harness.prepare(checkout, "source-session", "manual")
    assert second["id"] != first["id"]
    harness.release(checkout, second["id"], "source-session")
    harness.claim(checkout, second["id"], "successor-session", "claude")


def test_reclaimed_writer_can_edit_and_prepare_a_fresh_packet(checkout):
    first = harness.prepare(checkout, "source-session", "manual")
    harness.release(checkout, first["id"], "source-session")
    harness.claim(checkout, first["id"], "claude-session", "claude")
    outbound = event("PreToolUse", tool_name="Bash", tool_input={"command": "git status"})
    assert harness.hook(checkout, outbound)["hookSpecificOutput"]["permissionDecision"] == "deny"

    second = harness.prepare(checkout, "claude-session", "manual")
    harness.release(checkout, second["id"], "claude-session")
    harness.claim(checkout, second["id"], "source-session", "claude")
    assert harness.hook(checkout, outbound) == {}
    assert (
        harness.hook(checkout, dict(outbound, session_id="claude-session"))["hookSpecificOutput"][
            "permissionDecision"
        ]
        == "deny"
    )

    # No file changes were needed for this round trip, so a fresh packet must have a new identity.
    third = harness.prepare(checkout, "source-session", "manual")
    assert third["id"] != first["id"]
    assert harness.prepare(checkout, "source-session", "manual")["id"] == third["id"]
    with pytest.raises(harness.HandoverError, match="dispatch_already_claimed"):
        harness.dispatch_claim(checkout, first["id"], "source-session")
    harness.release(checkout, third["id"], "source-session")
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


def _interrupted_owner(root, owner="stopped-owner"):
    """Owner recorded in control state with no outgoing transfer: its release was interrupted."""
    with harness.locked(root) as control:
        control["owner"] = owner
        control["transfers"][owner] = {"phase": "claimed", "id": "a" * 24, "agent": "codex"}


def test_recovery_transfers_a_stopped_owner_and_preserves_history(checkout):
    _interrupted_owner(checkout)
    with pytest.raises(harness.HandoverError, match="confirmed_stopped"):
        harness.recover(checkout, "stopped-owner", "codex-chat-01a1cfd1", False)
    with pytest.raises(harness.HandoverError, match="owner_changed"):
        harness.recover(checkout, "someone-else", "codex-chat-01a1cfd1", True)
    with pytest.raises(harness.HandoverError, match="invalid_recovery_successor"):
        harness.recover(checkout, "stopped-owner", "stopped-owner", True)

    result = harness.recover(checkout, "stopped-owner", "codex-chat-01a1cfd1", True)
    assert result == {"recovered_from": "stopped-owner", "writer": "codex-chat-01a1cfd1"}
    with harness.locked(checkout) as control:
        assert control["owner"] == "codex-chat-01a1cfd1"
        assert control["recoveries"][0]["previous_owner"] == "stopped-owner"
        # the old transfer record is untouched: history is appended, never overwritten
        assert control["transfers"]["stopped-owner"]["phase"] == "claimed"

    # a second recovery against the now-changed owner must refuse
    with pytest.raises(harness.HandoverError, match="owner_changed"):
        harness.recover(checkout, "stopped-owner", "other-chat-1234", True)


def test_recovery_refuses_pending_transfer_and_active_jobs(checkout):
    _interrupted_owner(checkout)
    with harness.locked(checkout) as control:
        control["transfers"]["pending-source"] = {"phase": "dispatching", "id": "b" * 24}
    with pytest.raises(harness.HandoverError, match="transfer_pending"):
        harness.recover(checkout, "stopped-owner", "codex-chat-01a1cfd1", True)
    with harness.locked(checkout) as control:
        control["transfers"].pop("pending-source")
    state_path = checkout / harness.STATE
    state = json.loads(state_path.read_text())
    state["active_resources"] = [
        {"id": "running-job", "owner": "stopped-owner", "cleanup": "operator-only detail"}
    ]
    state_path.write_text(json.dumps(state))
    status = subprocess.check_output(
        [sys.executable, str(Path(harness.__file__).resolve()), "status", "--root", str(checkout)],
        text=True,
    )
    assert json.loads(status)["active_resources"] == [
        {"id": "running-job", "owner": "stopped-owner", "source": harness.STATE}
    ]
    with pytest.raises(harness.HandoverError, match="active_job"):
        harness.recover(checkout, "stopped-owner", "codex-chat-01a1cfd1", True)
    with harness.locked(checkout) as control:
        assert control["owner"] == "stopped-owner"
        assert "recoveries" not in control


def test_blocked_chat_prints_the_status_command(checkout):
    _interrupted_owner(checkout)
    response = harness.hook(
        checkout,
        event(
            "PreToolUse",
            tool_name="Bash",
            tool_input={"command": "git status"},
            session_id="intruder",
        ),
    )
    decision = response["hookSpecificOutput"]
    assert decision["permissionDecision"] == "deny"
    assert "python3 tools/agent_harness.py status" in decision["permissionDecisionReason"]


def native_wait(checkout, owner="stopped-owner", successor="next-session", **overrides):
    request = {
        "session_id": successor,
        "tool_name": harness.WAIT_TOOL,
        "tool_use_id": "native-wait-1",
        "tool_input": {"targets": [{"threadId": owner}], "timeoutMs": 0},
    }
    assert harness.hook(checkout, event("PreToolUse", **request)) == {}
    snapshot = {
        "polls": [
            {
                "thread": {"id": owner, "hostId": "local", "status": {"type": "idle"}},
                "latestTurn": {"id": "interrupted-turn", "status": "interrupted"},
            }
        ],
    }
    snapshot["polls"][0].update(overrides.pop("poll", {}))
    request.update(overrides)
    return harness.hook(
        checkout,
        event(
            "PostToolUse",
            **request,
            tool_response={
                "isError": False,
                "content": [{"type": "text", "text": json.dumps(snapshot)}],
            },
        ),
    )


def test_native_recovery_from_locked_chat_fences_the_old_writer(checkout):
    _interrupted_owner(checkout)
    native = native_wait(checkout)
    command = (
        "python3 tools/agent_harness.py recover-current "
        "--expected-owner stopped-owner --session next-session"
    )
    assert command in native["hookSpecificOutput"]["additionalContext"]
    shell = event(
        "PreToolUse", session_id="next-session", tool_name="Bash", tool_input={"command": command}
    )
    assert harness.hook(checkout, shell) == {}
    assert harness.hook(checkout, dict(shell, session_id="third-session"))
    assert harness.hook(checkout, dict(shell, tool_input={"command": command + " --root /tmp"}))
    result = subprocess.check_output(
        [
            sys.executable,
            str(Path(harness.__file__).resolve()),
            "recover-current",
            "--expected-owner",
            "stopped-owner",
            "--session",
            "next-session",
            "--root",
            str(checkout),
        ],
        text=True,
    )
    assert json.loads(result)["writer"] == "next-session"
    with harness.locked(checkout) as control:
        assert "recovery_observation" not in control
        assert control["recoveries"][-1]["terminal_turn"] == "interrupted-turn"
    shell["tool_input"]["command"] = "touch tracked-work"
    assert harness.hook(checkout, shell) == {}
    assert harness.hook(checkout, dict(shell, session_id="stopped-owner"))


@pytest.mark.parametrize(
    "invalid", ["active", "completed", "wrong_call", "resumed", "expired", "wrong_session"]
)
def test_native_recovery_requires_recent_matching_interrupted_status(checkout, invalid):
    _interrupted_owner(checkout)
    successor = "next-session"
    if invalid == "active":
        native_wait(
            checkout,
            poll={
                "thread": {"id": "stopped-owner", "hostId": "local", "status": {"type": "active"}}
            },
        )
    elif invalid == "completed":
        native_wait(checkout, poll={"latestTurn": {"id": "completed-turn", "status": "completed"}})
    elif invalid == "wrong_call":
        native_wait(checkout, tool_use_id="unrelated")
    else:
        native_wait(checkout)
        if invalid == "resumed":
            harness.hook(
                checkout, event("PreToolUse", session_id="stopped-owner", tool_name="Bash")
            )
        elif invalid == "expired":
            with harness.locked(checkout) as control:
                control["recovery_observation"]["observed_at"] -= 61
        else:
            successor = "third-session"
    with pytest.raises(harness.HandoverError, match="fresh_native_idle_status"):
        harness.recover(checkout, "stopped-owner", successor, False, native=True)


@pytest.mark.parametrize("dispatch_claimed", [False, True])
def test_native_recovery_abandons_transfer_before_launch(checkout, dispatch_claimed):
    packet = prepared(checkout)
    identity = packet["id"]
    if dispatch_claimed:
        harness.dispatch_claim(checkout, identity, "source-session")
    native_wait(checkout, owner="source-session")
    harness.recover(checkout, "source-session", "next-session", False, native=True)
    with harness.locked(checkout) as control:
        assert control["owner"] == "next-session"
        assert control["transfers"]["source-session"]["phase"] == "abandoned"
    assert harness.read_packet(checkout, identity) == packet
    invoke = event("PreToolUse", tool_name="mcp__codex_app__create_thread")
    assert harness.hook(checkout, invoke)["hookSpecificOutput"]["permissionDecision"] == "deny"
    with pytest.raises(harness.HandoverError, match="dispatch_already_claimed"):
        harness.dispatch_claim(checkout, identity, "source-session")
    with pytest.raises(harness.HandoverError, match="register_requires_owned_dispatch"):
        harness.register(checkout, identity, "source-session", "unexpected-thread")


@pytest.mark.parametrize("outcome", ["admitted", "unknown_marker", "handed_off"])
def test_native_recovery_refuses_unreconciled_launch(checkout, outcome):
    identity = prepared(checkout)["id"]
    harness.dispatch_claim(checkout, identity, "source-session")
    owner = "source-session"
    if outcome == "unknown_marker":
        with harness.locked(checkout) as control:
            del control["transfers"][owner]["launch_called"]
    else:
        admit_native_launch(checkout)
        if outcome == "handed_off":
            owner = "registered-session"
            harness.register(checkout, identity, "source-session", owner)
    native_wait(checkout, owner=owner)
    with pytest.raises(harness.HandoverError, match="transfer_pending"):
        harness.recover(checkout, owner, "next-session", False, native=True)


def test_local_cleanup_receipt_settles_only_the_exact_registered_job(checkout):
    state_path = checkout / harness.STATE
    state = json.loads(state_path.read_text())
    job = {
        "id": "postgres-docker-check",
        "owner": "source-session",
        "kind": "local",
        "deadline": "first-run",
    }
    state.update(active_resources=[job], safe_to_handoff=False)
    state_path.write_text(json.dumps(state))
    prepared(checkout)
    native_wait(checkout, owner="source-session")
    with pytest.raises(harness.HandoverError, match="active_job"):
        harness.recover(checkout, "source-session", "next-session", False, native=True)
    with pytest.raises(harness.HandoverError, match="only_current_writer"):
        harness.settle_local(checkout, "next-session", job["id"])
    harness.settle_local(checkout, "source-session", job["id"])
    assert harness.recovery_resources(checkout) == []
    assert json.loads(state_path.read_text())["safe_to_handoff"] is True

    # Simulate interruption between the durable receipt and the registry rewrite.
    state_path.write_text(json.dumps(state))
    harness.recover(checkout, "source-session", "next-session", False, native=True)
    assert json.loads(state_path.read_text())["active_resources"] == []
    state["active_resources"] = [dict(job, owner="next-session", deadline="next-run")]
    state_path.write_text(json.dumps(state))
    assert harness.recovery_resources(checkout)[0]["id"] == job["id"]


@pytest.mark.parametrize("tool", ["Bash", "exec_command", "functions.exec_command"])
def test_locked_shell_allows_only_literal_coordinator_and_session_lookup(checkout, tool):
    packet = prepared(checkout)
    harness.release(checkout, packet["id"], "source-session")

    def invoke(command):
        return harness.hook(
            checkout,
            event(
                "PreToolUse", session_id="next-session", tool_name=tool, tool_input={"cmd": command}
            ),
        )

    assert invoke("printenv CODEX_THREAD_ID") == {}
    assert invoke("python3 tools/agent_harness.py status") == {}
    command = (
        f"python3 tools/agent_harness.py claim --handover {packet['id']} "
        "--session next-session --wait-seconds 30"
    )
    assert invoke(command) == {}
    for unsafe in [
        "printenv",
        "printenv CODEX_THREAD_ID; touch unsafe",
        command.replace("next-session", "$CODEX_THREAD_ID"),
        command.replace("next-session", "wrong-session"),
    ]:
        assert invoke(unsafe)["hookSpecificOutput"]["permissionDecision"] == "deny"


def test_released_packet_accepts_codex_manual_takeover(checkout):
    packet = prepared(checkout)
    harness.release(checkout, packet["id"], "source-session")
    assert harness.claim(checkout, packet["id"], "next-session")["writer"] == "next-session"
    with pytest.raises(harness.HandoverError):
        harness.claim(checkout, packet["id"], "competing-session")


def test_operator_recovery_of_ownerless_checkout_preserves_changes(checkout):
    packet = prepared(checkout)
    harness.release(checkout, packet["id"], "source-session")
    path = checkout / "unfinished.py"
    path.write_text("VALUE = 2\n")
    with pytest.raises(harness.HandoverError, match="checkout_or_budget"):
        harness.claim(checkout, packet["id"], "next-session")
    with pytest.raises(harness.HandoverError, match="confirmed_stopped"):
        harness.recover(checkout, None, "next-session", False)
    assert harness.recover(checkout, None, "next-session", True)["writer"] == "next-session"
    assert path.read_text() == "VALUE = 2\n"


def test_stale_claim_fails_without_waiting_for_registration(checkout):
    packet = prepared(checkout)
    (checkout / "unfinished.py").write_text("VALUE = 2\n")
    result = subprocess.run(
        [
            sys.executable,
            str(Path(harness.__file__)),
            "claim",
            "--root",
            str(checkout),
            "--handover",
            packet["id"],
            "--session",
            "next-session",
            "--wait-seconds",
            "30",
        ],
        capture_output=True,
        text=True,
        timeout=5,
    )
    assert result.returncode == 1
    assert "checkout_or_budget_changed_since_handover" in result.stderr


def test_atomic_state_preserves_owner_permissions_under_restrictive_umask(tmp_path):
    target = tmp_path / "state.json"
    code = (
        "import os, pathlib, stat; from tools import agent_harness as h; "
        "os.umask(0o700); "
        f"p=pathlib.Path({str(target)!r}); "
        "h.atomic(p, 'first'); assert p.read_text() == 'first'; "
        "assert stat.S_IMODE(p.stat().st_mode) == 0o600; "
        "h.atomic(p, 'second'); assert p.read_text() == 'second'; "
        "assert stat.S_IMODE(p.stat().st_mode) == 0o600"
    )
    subprocess.run([sys.executable, "-c", code], check=True)
