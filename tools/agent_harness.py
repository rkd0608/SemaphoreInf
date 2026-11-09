"""Credential-free handovers at native compaction boundaries, with one successor and writer."""

import argparse
import contextlib
import datetime
import fcntl
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
import time
from pathlib import Path

STATE = "docs/context/CONTINUATION_STATE.json"
RUNTIME = ".agent-harness"
SECRET = re.compile(
    r"-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----|"
    r"\b(?:ak|as)-[A-Za-z0-9]{20,}|\b(?:sk-|ghp_|github_pat_|AKIA|ASIA)[A-Za-z0-9_]{16,}|"
    r"(?i:authorization\s*[:=]\s*bearer\s+\S+)"
)
SAFE_TOOLS = {
    "mcp__codex_app__list_projects",
    "mcp__codex_app__read_thread",
    "mcp__codex_app__wait_threads",
}


class HandoverError(RuntimeError):
    """Refuse stale state, unsafe transfer or an ambiguous duplicate launch."""


def encoded(value) -> str:
    """Keep runtime state in bounded JSON snapshots, never progress records."""
    return json.dumps(value, indent=2, sort_keys=True) + "\n"


def fingerprint(data: bytes) -> str:
    """Identify exact evidence without copying its contents into prompts."""
    return hashlib.sha256(data).hexdigest()


def atomic(path: Path, value: str) -> None:
    """Publish complete files, keeping transient packets readable only by the current user."""
    path.parent.mkdir(parents=True, exist_ok=True)
    descriptor, temporary = tempfile.mkstemp(dir=path.parent, prefix=".handover-")
    try:
        with os.fdopen(descriptor, "w") as stream:
            stream.write(value)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def repository(cwd: Path) -> Path:
    """Use the actual shared checkout, never infer or create a worktree."""
    result = subprocess.check_output(
        ["git", "-C", str(cwd), "rev-parse", "--show-toplevel"], text=True
    )
    return Path(result.strip()).resolve()


def local_path(root: Path, relative: str) -> Path:
    """Never follow a curated evidence reference outside this checkout."""
    candidate = Path(relative)
    if candidate.is_absolute() or ".." in candidate.parts:
        raise HandoverError("evidence_path_must_be_repository_relative")
    result = root / candidate
    if result.is_symlink() or not result.resolve().is_relative_to(root):
        raise HandoverError("evidence_symlink_or_escape")
    return result


def load_state(root: Path) -> dict:
    """Read curated task state, never transcripts, environment or auth files."""
    raw = local_path(root, STATE).read_text()
    if len(raw) > 64_000 or SECRET.search(raw):
        raise HandoverError("curated_state_too_large_or_contains_credentials")
    state = json.loads(raw)
    required = {
        "schema_version",
        "objective",
        "status",
        "blocker",
        "next_steps",
        "constraints",
        "evidence",
        "environment",
        "active_resources",
        "safe_to_handoff",
        "project_id",
        "automatic_codex_handoff",
    }
    if (
        set(state) != required
        or state["schema_version"] != 1
        or type(state["safe_to_handoff"]) is not bool
        or type(state["automatic_codex_handoff"]) is not bool
        or any(
            type(state[key]) is not list
            for key in ("evidence", "next_steps", "constraints", "active_resources")
        )
    ):
        raise HandoverError("curated_state_schema_invalid")
    for item in state["evidence"]:
        path = local_path(root, item["path"])
        if fingerprint(path.read_bytes()) != item["sha256"]:
            raise HandoverError("curated_evidence_changed:" + item["path"])
    return state


def tree_state(root: Path) -> dict:
    """Preserve the dirty checkout identity without exporting diffs or untracked file contents."""
    head = subprocess.check_output(["git", "-C", str(root), "rev-parse", "HEAD"], text=True).strip()
    raw = subprocess.check_output(
        [
            "git",
            "-C",
            str(root),
            "-c",
            "status.renames=false",
            "status",
            "--porcelain=v1",
            "-z",
            "--untracked-files=all",
        ]
    )
    files = []
    for entry in raw.split(b"\0"):
        if not entry:
            continue
        name = os.fsdecode(entry[3:])
        if name.startswith(RUNTIME + "/"):
            continue
        if any(
            part in {".env", ".aws", "auth.json", "credentials", "tokens"}
            or part.startswith(".env.")
            for part in Path(name).parts
        ):
            raise HandoverError("sensitive_changed_path_requires_manual_review")
        path = local_path(root, name)
        digest = None
        if path.is_file():
            if path.stat().st_size > 64 * 1024 * 1024:
                raise HandoverError("changed_file_too_large_for_checkpoint")
            digest = fingerprint(path.read_bytes())
        files.append({"path": name, "status": os.fsdecode(entry[:2]), "sha256": digest})
    index = subprocess.check_output(["git", "-C", str(root), "ls-files", "--stage", "-z"])
    return {
        "head": head,
        "index_sha256": fingerprint(index),
        "changes": sorted(files, key=lambda item: item["path"]),
    }


def budget_state(root: Path) -> dict:
    """Carry the real retained ledger; never invent or renew compute authorization."""
    path = root / "docs/verification/gpu-budget.json"
    if not path.exists():
        return {"available": False}
    raw = path.read_bytes()
    state = json.loads(raw)
    return {
        "available": True,
        "path": str(path.relative_to(root)),
        "sha256": fingerprint(raw),
        "reserved_usd": round(sum(entry["reserved_usd"] for entry in state["entries"]), 6),
        "ceiling_usd": state["approved_compute_allowance_usd"],
        "new_spending_authorized_by_handover": False,
    }


@contextlib.contextmanager
def locked(root: Path):
    """Serialize snapshot, dispatch and ownership changes across agents and hooks."""
    folder = root / RUNTIME
    if folder.is_symlink():
        raise HandoverError("runtime_directory_must_not_be_symlink")
    folder.mkdir(exist_ok=True, mode=0o700)
    with (folder / "control.lock").open("a+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        path = folder / "control.json"
        control = (
            json.loads(path.read_text()) if path.exists() else {"transfers": {}, "owner": None}
        )
        yield control
        atomic(path, encoded(control))


def read_packet(root: Path, identity: str) -> dict:
    """Resolve a packet by a generated identifier, not by an arbitrary supplied path."""
    if not isinstance(identity, str) or not re.fullmatch(r"[a-f0-9]{24}", identity):
        raise HandoverError("invalid_handover_id")
    packet = json.loads((root / RUNTIME / "handovers" / identity / "state.json").read_text())
    if packet["id"] != identity or packet["root"] != str(root):
        raise HandoverError("handover_identity_or_checkout_mismatch")
    return packet


def verify(root: Path, packet: dict) -> None:
    """A successor must recheck files, evidence and budget before taking the writer role."""
    if tree_state(root) != packet["working_tree"] or budget_state(root) != packet["budget"]:
        raise HandoverError("checkout_or_budget_changed_since_handover")
    if load_state(root) != packet["task"]:
        raise HandoverError("curated_task_changed_since_handover")


def require_safe_transfer(packet: dict) -> None:
    """A portable/manual takeover has the same cleanup requirement as a native chat."""
    if packet["task"]["active_resources"] or not packet["task"]["safe_to_handoff"]:
        raise HandoverError("finish_or_reconcile_active_resources_before_dispatch")


def brief(packet: dict, agent: str) -> str:
    """Export one complete, portable start prompt without previous chat text or credentials."""
    task = packet["task"]
    lines = [
        f"# {agent} handover — {packet['id']}",
        "",
        f"Use the existing checkout: {packet['root']}.",
        "Read AGENTS.md and docs/context/CONTINUATION_STATE.json before changes.",
        "Preserve all modified/untracked work and external engine checkouts.",
        "Do not create a worktree,",
        "revert/stage/commit/push broadly, or start cloud/GPU work from this handover alone.",
        "",
        "## Objective",
        task["objective"],
        "",
        "## Latest verified status",
        task["status"],
        "",
        "## Current blocker",
        task["blocker"],
        "",
        "## Ordered next steps",
    ]
    lines.extend(f"{index}. {step}" for index, step in enumerate(task["next_steps"], 1))
    lines.extend(
        [
            "",
            "## Constraints",
            *[f"- {item}" for item in task["constraints"]],
            "",
            "## Evidence (verify exact hashes)",
        ]
    )
    lines.extend(
        f"- {item['path']} — {item['claim']} — SHA256 {item['sha256']}" for item in task["evidence"]
    )
    lines.extend(
        [
            "",
            "## Environment",
            encoded(task["environment"]).strip(),
            "",
            "## Compute budget",
            encoded(packet["budget"]).strip(),
            "",
            "## Active resources",
            encoded(task["active_resources"]).strip(),
            "",
            "## Writer handoff",
            f"Source session: {packet['source_session']}",
            f"Packet: {RUNTIME}/handovers/{packet['id']}/state.json",
            "Before engineering work, use the normal terminal tool to run:",
            f"python3 tools/agent_harness.py claim --handover {packet['id']} "
            "--session YOUR_SESSION_ID --wait-seconds 30",
            "Use CODEX_THREAD_ID for Codex. Claude uses --agent claude and a unique session ID,",
            "and requires the current writer to release first. Never force a competing claim.",
            "If not registered, repeat only claim; do not edit files or start another chat.",
            "After claiming, verify code/evidence, then continue the first bounded next step.",
            "Update curated state after meaningful decisions, failures, tests or resource changes.",
            "A handover transfers context, not credentials, qualification or spending authority.",
            "",
        ]
    )
    result = "\n".join(lines)
    if SECRET.search(result):
        raise HandoverError("handover_contains_credentials")
    return result


def prepare(root: Path, session: str, trigger: str) -> dict:
    """Write immutable Codex/Claude packets, reusing any already claimed dispatch."""
    task = load_state(root)
    with locked(root) as control:
        previous = control["transfers"].get(session)
        if previous and previous["phase"] != "prepared":
            return read_packet(root, previous["id"])
        if control["owner"] not in (None, session):
            raise HandoverError("another_writer_owns_checkout")
        packet = {
            "root": str(root),
            "source_session": session,
            "trigger": trigger,
            "task": task,
            "working_tree": tree_state(root),
            "budget": budget_state(root),
        }
        packet["id"] = fingerprint(encoded(packet).encode())[:24]
        packet["created_at"] = datetime.datetime.now(datetime.UTC).isoformat()
        folder = root / RUNTIME / "handovers" / packet["id"]
        if not folder.exists():
            folder.parent.mkdir(parents=True, exist_ok=True)
            with tempfile.TemporaryDirectory(dir=folder.parent, prefix=".preparing-") as temporary:
                staged = Path(temporary)
                atomic(staged / "state.json", encoded(packet))
                atomic(staged / "CODEX.md", brief(packet, "Codex"))
                atomic(staged / "CLAUDE.md", brief(packet, "Claude Code or another coding agent"))
                os.rename(staged, folder)
        control["transfers"][session] = {"id": packet["id"], "phase": "prepared"}
        control["owner"] = session
        atomic(
            root / RUNTIME / "latest.json", encoded({"id": packet["id"], "source_session": session})
        )
        return read_packet(root, packet["id"])


def dispatch_claim(root: Path, identity: str, session: str) -> dict:
    """Claim one native launch; never automatically retry unknown outcomes."""
    packet = read_packet(root, identity)
    verify(root, packet)
    if packet["source_session"] != session:
        raise HandoverError("dispatch_source_session_mismatch")
    require_safe_transfer(packet)
    with locked(root) as control:
        transfer = control["transfers"].get(session, {})
        if transfer.get("id") != identity or transfer.get("phase") != "prepared":
            raise HandoverError("dispatch_already_claimed_or_uncertain_do_not_retry")
        if control["owner"] not in (None, session):
            raise HandoverError("another_writer_owns_checkout")
        transfer.update(phase="dispatching", launch_called=False)
        control["owner"] = session
    return {
        "handover": identity,
        "native_tool": "mcp__codex_app__create_thread",
        "target": {
            "type": "project",
            "projectId": packet["task"]["project_id"],
            "environment": {"type": "local"},
        },
        "title": "Wave-2 continuation",
        "prompt": brief(packet, "Codex"),
    }


def register(root: Path, identity: str, session: str, successor: str) -> dict:
    """Fence the predecessor only after the native tool confirms a real successor thread ID."""
    if (
        not successor
        or successor == session
        or not re.fullmatch(r"[A-Za-z0-9_-]{8,128}", successor)
    ):
        raise HandoverError("invalid_successor_thread_id")
    with locked(root) as control:
        transfer = control["transfers"].get(session, {})
        if (
            transfer.get("id") != identity
            or transfer.get("phase") != "dispatching"
            or control["owner"] != session
        ):
            raise HandoverError("register_requires_owned_dispatch")
        transfer.update(phase="handed_off", successor=successor)
        control["owner"] = successor
    return {"source_retired": session, "successor": successor, "handover": identity}


def claim(root: Path, identity: str, session: str, agent: str = "codex") -> dict:
    """Acquire only the confirmed successor or a deliberately released manual takeover."""
    packet = read_packet(root, identity)
    if not re.fullmatch(r"[A-Za-z0-9_-]{8,128}", session) or session == packet["source_session"]:
        raise HandoverError("claim_requires_distinct_valid_successor_session")
    verify(root, packet)
    require_safe_transfer(packet)
    with locked(root) as control:
        transfer = control["transfers"].get(packet["source_session"], {})
        allowed = (
            transfer.get("successor") == session
            and control["owner"] == session
            and transfer.get("phase") in {"handed_off", "claimed"}
        )
        released = (
            agent == "claude" and transfer.get("phase") == "released" and control["owner"] is None
        )
        if transfer.get("id") != identity or not (allowed or released):
            raise HandoverError("successor_not_registered_or_another_writer_owns_checkout")
        transfer.update(phase="claimed", successor=session, agent=agent)
        control["owner"] = session
    return {"writer": session, "agent": agent, "handover": identity}


def release(root: Path, identity: str, session: str) -> dict:
    """Permit an explicitly chosen alternate agent only after the current writer releases."""
    packet = read_packet(root, identity)
    verify(root, packet)
    require_safe_transfer(packet)
    with locked(root) as control:
        transfer = control["transfers"].get(packet["source_session"], {})
        if transfer.get("id") != identity or control["owner"] != session:
            raise HandoverError("only_current_writer_can_release")
        transfer["phase"] = "released"
        control["owner"] = None
    return {"released": session, "handover": identity}


def control_command(root: Path, event: dict) -> bool:
    """Permit only the coordinator's literal register/status commands during dispatch."""
    command = event.get("tool_input", {}).get("command", event.get("tool_input", {}).get("cmd", ""))
    if type(command) is not str or any(char in command for char in ";&|><$`\n"):
        return False
    tokens = shlex.split(command)
    return (
        len(tokens) >= 3
        and Path(tokens[0]).name in {"python3", "python"}
        and (root / tokens[1]).resolve() == root / "tools/agent_harness.py"
        and tokens[2] in {"register", "claim", "status"}
    )


def hook(root: Path, event: dict) -> dict:
    """Use supported native hooks; the native model/app tool, not a guessed socket, starts chats."""
    session = event.get("session_id", "")
    if not session:
        raise HandoverError("hook_session_missing")
    name = event.get("hook_event_name")
    if name == "PreCompact":
        packet = prepare(root, session, event.get("trigger", "manual"))
        return {
            "continue": True,
            "systemMessage": f"Saved credential-free handover {packet['id']} for Codex and Claude.",
        }
    if name == "SessionStart":
        latest = root / RUNTIME / "latest.json"
        if not latest.exists():
            return {}
        packet = read_packet(root, json.loads(latest.read_text())["id"])
        text = f"Read {RUNTIME}/handovers/{packet['id']}/CODEX.md and {STATE}."
        if event.get("source") == "compact" and packet["source_session"] == session:
            with locked(root) as control:
                transfer = control["transfers"].get(session, {})
            if (
                packet["trigger"] == "auto"
                and packet["task"]["automatic_codex_handoff"]
                and not packet["task"]["active_resources"]
                and packet["task"]["safe_to_handoff"]
                and transfer.get("phase") == "prepared"
            ):
                text += (
                    " The user authorized automatic fresh-chat handover on large context. "
                    "Before engineering, run python3 tools/agent_harness.py dispatch-claim "
                    f"--handover {packet['id']} --session {session}. "
                    "Use its exact prompt/target with native create_thread once "
                    "(list_projects first to confirm the saved project). Do not fork, "
                    "create a worktree, change model or substitute a shell agent. If it returns "
                    "threadId, run python3 tools/agent_harness.py register "
                    f"--handover {packet['id']} --session {session} "
                    "--successor RETURNED_THREAD_ID. "
                    "Then stop engineering, report the new chat and wait for its status. "
                    "Report errors or queued/ambiguous results; do not retry creation."
                )
            elif transfer.get("phase") != "prepared":
                text += (
                    " Dispatch is already claimed or complete. "
                    "Do not create another chat or resume old engineering."
                )
            else:
                text += " Keep cleanup in this session; do not dispatch a successor yet."
        return {"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": text}}
    if name == "PreToolUse":
        with locked(root) as control:
            transfer = control["transfers"].get(session, {})
            phase = transfer.get("phase")
            tool = event.get("tool_name", "")
            incoming = any(
                item.get("successor") == session and item.get("phase") == "handed_off"
                for item in control["transfers"].values()
            )
            owned_elsewhere = control["owner"] not in (None, session)
            retired = phase in {"dispatching", "handed_off", "claimed", "released"}
            if tool in SAFE_TOOLS or (not retired and not owned_elsewhere and not incoming):
                return {}
            if (
                phase == "dispatching"
                and tool == "mcp__codex_app__create_thread"
                and not transfer["launch_called"]
            ):
                transfer["launch_called"] = True
                return {}
            if control_command(root, event):
                return {}
        return {
            "hookSpecificOutput": {
                "hookEventName": "PreToolUse",
                "permissionDecision": "deny",
                "permissionDecisionReason": (
                    "Writer transfer is pending or another session owns this checkout. "
                    "Use the coordinator protocol; do not duplicate dispatch or edit files."
                ),
            }
        }
    return {}


def main() -> None:
    """Run the portable checkpoint/ownership protocol without launching unrequested agents."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "action",
        choices=(
            "prepare",
            "dispatch-claim",
            "register",
            "claim",
            "release",
            "verify",
            "status",
            "hook",
        ),
    )
    parser.add_argument("--root", type=Path, default=Path.cwd())
    parser.add_argument("--session", default=os.environ.get("CODEX_THREAD_ID", ""))
    parser.add_argument("--handover")
    parser.add_argument("--successor")
    parser.add_argument("--trigger", choices=("auto", "manual"), default="manual")
    parser.add_argument("--agent", choices=("codex", "claude"), default="codex")
    parser.add_argument("--wait-seconds", type=int, default=0)
    args = parser.parse_args()
    root = repository(args.root)
    event = {}
    try:
        if args.action not in {"hook", "status", "prepare"} and not args.handover:
            raise HandoverError("handover_id_required")
        if (
            args.action in {"prepare", "dispatch-claim", "register", "claim", "release"}
            and not args.session
        ):
            raise HandoverError("session_id_required")
        if args.action == "hook":
            event = json.loads(sys.stdin.read(256_000))
            result = hook(root, event)
        elif args.action == "prepare":
            if not args.session:
                raise HandoverError("session_id_required")
            packet = prepare(root, args.session, args.trigger)
            result = {
                "handover": packet["id"],
                "directory": str(root / RUNTIME / "handovers" / packet["id"]),
            }
        elif args.action == "status":
            with locked(root) as control:
                result = dict(control)
        elif args.action == "verify":
            verify(root, read_packet(root, args.handover))
            result = {"verified": args.handover}
        elif args.action == "claim":
            deadline = time.monotonic() + min(max(args.wait_seconds, 0), 30)
            while True:
                try:
                    result = claim(root, args.handover, args.session, args.agent)
                    break
                except HandoverError:
                    if time.monotonic() >= deadline:
                        raise
                    time.sleep(0.25)
        elif args.action == "dispatch-claim":
            result = dispatch_claim(root, args.handover, args.session)
        elif args.action == "register":
            result = register(root, args.handover, args.session, args.successor)
        else:
            result = release(root, args.handover, args.session)
    except (
        HandoverError,
        ValueError,
        OSError,
        KeyError,
        TypeError,
        subprocess.SubprocessError,
    ) as exc:
        if args.action == "hook":
            if event.get("hook_event_name") == "PreToolUse":
                result = {
                    "hookSpecificOutput": {
                        "hookEventName": "PreToolUse",
                        "permissionDecision": "deny",
                        "permissionDecisionReason": str(exc),
                    }
                }
            else:
                result = {
                    "continue": False,
                    "stopReason": str(exc),
                    "systemMessage": (
                        "Handover failed; no successor may be assumed. Review the saved checkpoint."
                    ),
                }
        else:
            raise SystemExit(str(exc)) from exc
    print(encoded(result), end="")


if __name__ == "__main__":
    main()
