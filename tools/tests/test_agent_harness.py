"""Compaction handovers preserve dirty work, evidence and budgets; no session owns the checkout."""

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
    assert "continue in this chat" in context.lower()
    assert "dispatch-claim" not in context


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


def test_launch_payload_points_at_the_packet_without_a_claim_step(checkout):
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
    assert "claim --handover" not in launch["prompt"]
    with pytest.raises(harness.HandoverError, match="dispatch_source_session_mismatch"):
        harness.dispatch_claim(checkout, identity, "another-session")


def test_no_session_is_ever_blocked_from_tools(checkout):
    prepared(checkout)
    harness.dispatch_claim(checkout, prepared(checkout)["id"], "source-session")
    for session in ("source-session", "another-session", "claude-session"):
        for tool in ("Bash", "Edit", "apply_patch", "mcp__codex_app__create_thread"):
            invoke = event(
                "PreToolUse", session_id=session, tool_name=tool, tool_input={"command": "touch x"}
            )
            assert harness.hook(checkout, invoke) == {}
            assert harness.hook(checkout, dict(invoke, hook_event_name="PostToolUse")) == {}


def test_any_session_can_prepare_a_packet_and_sessions_overlap(checkout):
    first = harness.prepare(checkout, "source-session", "manual")
    second = harness.prepare(checkout, "another-session", "manual")
    assert second["source_session"] == "another-session"
    assert second["id"] != first["id"]
    (checkout / "unfinished.py").write_text("VALUE = 2\n")
    third = harness.prepare(checkout, "source-session", "manual")
    assert third["id"] not in {first["id"], second["id"]}
    latest = json.loads((checkout / harness.RUNTIME / "latest.json").read_text())
    assert latest["id"] == third["id"]
    startup = harness.hook(checkout, event("SessionStart", source="startup", session_id="new"))
    context = startup["hookSpecificOutput"]["additionalContext"]
    assert third["id"] in context and "claim" not in context


def test_legacy_ownership_records_are_dropped(checkout):
    folder = checkout / harness.RUNTIME
    folder.mkdir()
    (folder / "control.json").write_text(
        json.dumps({"owner": "old-writer", "transfers": {"x": {"phase": "claimed"}}})
    )
    result = harness.status(checkout)
    assert result["dispatched"] == [] and "owner" not in result
    prepared(checkout)
    control = json.loads((folder / "control.json").read_text())
    assert not set(harness.LEGACY_CONTROL_KEYS) & set(control)


def test_local_cleanup_receipt_settles_only_the_registering_sessions_job(checkout):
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
    assert harness.unsettled_resources(checkout)[0]["id"] == job["id"]
    with pytest.raises(harness.HandoverError, match="registered_local_job"):
        harness.settle_local(checkout, "another-session", job["id"])
    harness.settle_local(checkout, "source-session", job["id"])
    assert harness.unsettled_resources(checkout) == []
    assert json.loads(state_path.read_text())["safe_to_handoff"] is True


def test_status_reports_unsettled_jobs(checkout):
    state_path = checkout / harness.STATE
    state = json.loads(state_path.read_text())
    state["active_resources"] = [
        {"id": "running-job", "owner": "some-session", "cleanup": "operator-only detail"}
    ]
    state_path.write_text(json.dumps(state))
    status = subprocess.check_output(
        [sys.executable, str(Path(harness.__file__).resolve()), "status", "--root", str(checkout)],
        text=True,
    )
    assert json.loads(status)["active_resources"] == [
        {"id": "running-job", "owner": "some-session", "source": harness.STATE}
    ]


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
