"""Credential-free context handovers at compaction; no session owns or locks the checkout."""

import argparse
import contextlib
import datetime
import fcntl
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

STATE = "docs/context/CONTINUATION_STATE.json"
RUNTIME = ".agent-harness"
SECRET = re.compile(
    r"-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----|"
    r"\b(?:ak|as)-[A-Za-z0-9]{20,}|\b(?:sk-|ghp_|github_pat_|AKIA|ASIA)[A-Za-z0-9_]{16,}|"
    r"(?i:authorization\s*[:=]\s*bearer\s+\S+)"
)


class HandoverError(RuntimeError):
    """Refuse stale state, an unsafe automatic handoff or an ambiguous duplicate launch."""


CHECKPOINT_ERRORS = (
    HandoverError,
    ValueError,
    OSError,
    KeyError,
    TypeError,
    subprocess.SubprocessError,
)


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
        # mkstemp applies the caller's umask, which can remove even owner bits.
        # Restore the private owner permissions promised by this state writer.
        os.fchmod(descriptor, 0o600)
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


LEGACY_CONTROL_KEYS = ("owner", "transfers", "recoveries", "recovery_observation")


@contextlib.contextmanager
def locked(root: Path):
    """Serialize the harness's own bookkeeping; it never decides who may edit the checkout."""
    folder = root / RUNTIME
    if folder.is_symlink():
        raise HandoverError("runtime_directory_must_not_be_symlink")
    folder.mkdir(exist_ok=True, mode=0o700)
    with (folder / "control.lock").open("a+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        path = folder / "control.json"
        control = json.loads(path.read_text()) if path.exists() else {}
        original = encoded(control)
        # Writer ownership was removed; drop its records the next time control state is written.
        for key in LEGACY_CONTROL_KEYS:
            control.pop(key, None)
        control.setdefault("dispatched", [])
        yield control
        updated = encoded(control)
        if updated != original:
            atomic(path, updated)


def read_packet(root: Path, identity: str) -> dict:
    """Resolve a packet by a generated identifier, not by an arbitrary supplied path."""
    if not isinstance(identity, str) or not re.fullmatch(r"[a-f0-9]{24}", identity):
        raise HandoverError("invalid_handover_id")
    packet = json.loads((root / RUNTIME / "handovers" / identity / "state.json").read_text())
    if packet["id"] != identity or packet["root"] != str(root):
        raise HandoverError("handover_identity_or_checkout_mismatch")
    return packet


def verify(root: Path, packet: dict) -> None:
    """Report whether files, evidence and budget still match a packet."""
    if tree_state(root) != packet["working_tree"] or budget_state(root) != packet["budget"]:
        raise HandoverError("checkout_or_budget_changed_since_handover")
    if load_state(root) != packet["task"]:
        raise HandoverError("curated_task_changed_since_handover")


def require_safe_transfer(packet: dict) -> None:
    """An automatic handoff waits until the source session has cleaned up its jobs."""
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
        f"- {item['path']} — {item.get('claim') or item.get('note', '')} — SHA256 {item['sha256']}"
        for item in task["evidence"]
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
            "## Handover",
            f"Source session: {packet['source_session']}",
            f"Packet: {RUNTIME}/handovers/{packet['id']}/state.json",
            "No claim or ownership step is needed: read the packet and current curated state,",
            "then continue the first bounded next step. Other sessions may be working in this",
            "checkout at the same time; check git status before editing shared files.",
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
    """Write immutable Codex/Claude packets; an unchanged task reuses its packet."""
    with locked(root):
        packet = {
            "root": str(root),
            "source_session": session,
            "trigger": trigger,
            "task": load_state(root),
            "working_tree": tree_state(root),
            "budget": budget_state(root),
        }
        packet["id"] = fingerprint(encoded(packet).encode())[:24]
        folder = root / RUNTIME / "handovers" / packet["id"]
        if not folder.exists():
            packet["created_at"] = datetime.datetime.now(datetime.UTC).isoformat()
            folder.parent.mkdir(parents=True, exist_ok=True)
            with tempfile.TemporaryDirectory(dir=folder.parent, prefix=".preparing-") as temporary:
                staged = Path(temporary)
                atomic(staged / "state.json", encoded(packet))
                atomic(staged / "CODEX.md", brief(packet, "Codex"))
                atomic(staged / "CLAUDE.md", brief(packet, "Claude Code or another coding agent"))
                os.rename(staged, folder)
        atomic(
            root / RUNTIME / "latest.json", encoded({"id": packet["id"], "source_session": session})
        )
        return read_packet(root, packet["id"])


def dispatch_claim(root: Path, identity: str, session: str) -> dict:
    """Admit one native launch per packet; never automatically retry unknown outcomes."""
    packet = read_packet(root, identity)
    verify(root, packet)
    if packet["source_session"] != session:
        raise HandoverError("dispatch_source_session_mismatch")
    require_safe_transfer(packet)
    with locked(root) as control:
        if identity in control["dispatched"]:
            raise HandoverError("dispatch_already_claimed_or_uncertain_do_not_retry")
        control["dispatched"].append(identity)
    return {
        "handover": identity,
        "native_tool": "mcp__codex_app__create_thread",
        "target": {
            "type": "project",
            "projectId": packet["task"]["project_id"],
            "environment": {"type": "local"},
        },
        "title": "Wave-2 continuation",
        "prompt": (
            f"Continue handover {identity} in the existing checkout at {root}. "
            f"Read AGENTS.md, {STATE}, and {RUNTIME}/handovers/{identity}/CODEX.md, "
            "then resume the first bounded next step. No claim step is needed."
        ),
    }


def unsettled_resources(root: Path) -> list[dict]:
    """Report current or checkpointed jobs that still need cleanup."""
    state = json.loads(local_path(root, STATE).read_text())
    sources = [(STATE, state.get("active_resources", []))]
    latest = root / RUNTIME / "latest.json"
    if latest.exists():
        packet = read_packet(root, json.loads(latest.read_text())["id"])
        sources.append((f"handover {packet['id']}", packet["task"]["active_resources"]))
    return [
        {"source": source, **{key: job[key] for key in ("id", "owner", "deadline") if key in job}}
        for source, jobs in sources
        for job in jobs
        if not _local_job_finished(root, job)
    ]


def _local_job_receipt(root: Path, job: dict) -> Path:
    return root / RUNTIME / "local-job-receipts" / (fingerprint(encoded(job).encode()) + ".json")


def _local_job_finished(root: Path, job: dict) -> bool:
    return job.get("kind") == "local" and _local_job_receipt(root, job).is_file()


def _reconcile_local_jobs(root: Path, state: dict) -> None:
    jobs = state["active_resources"]
    remaining = [job for job in jobs if not _local_job_finished(root, job)]
    if remaining != jobs:
        state["active_resources"] = remaining
        state["safe_to_handoff"] = not remaining
        atomic(local_path(root, STATE), json.dumps(state, indent=2, ensure_ascii=False) + "\n")


def settle_local(root: Path, session: str, job_id: str) -> dict:
    """Called by the session that registered a local job, after it verifies cleanup."""
    with locked(root):
        state = json.loads(local_path(root, STATE).read_text())
        jobs = [job for job in state["active_resources"] if job.get("id") == job_id]
        if len(jobs) != 1 or jobs[0].get("kind") != "local" or jobs[0].get("owner") != session:
            raise HandoverError("settlement_requires_registered_local_job_of_this_session")
        atomic(_local_job_receipt(root, jobs[0]), encoded({"id": job_id, "owner": session}))
        _reconcile_local_jobs(root, state)
    return {"settled_local_job": job_id}


def hook(root: Path, event: dict) -> dict:
    """Save context at compaction and point a starting session at it; never block a tool."""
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
    if name != "SessionStart":
        return {}
    latest = root / RUNTIME / "latest.json"
    if not latest.exists():
        text = f"Read {STATE} before changes."
        return {"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": text}}
    packet = read_packet(root, json.loads(latest.read_text())["id"])
    text = f"Read {RUNTIME}/handovers/{packet['id']}/CODEX.md and {STATE}."
    if event.get("source") == "compact" and packet["source_session"] == session:
        with locked(root) as control:
            dispatched = packet["id"] in control["dispatched"]
        if dispatched:
            text += " This packet was already dispatched. Do not create another chat."
        elif (
            packet["trigger"] == "auto"
            and packet["task"]["automatic_codex_handoff"]
            and not packet["task"]["active_resources"]
            and packet["task"]["safe_to_handoff"]
        ):
            try:
                verify(root, packet)
            except CHECKPOINT_ERRORS:
                text += (
                    " The saved checkpoint needs refreshing. Continue in this chat and update "
                    "the curated evidence before the next handover."
                )
            else:
                text += (
                    " The user authorized automatic fresh-chat handover on large context. "
                    "Before engineering, run python3 tools/agent_harness.py dispatch-claim "
                    f"--handover {packet['id']} --session {session}. "
                    "Use its exact prompt/target with native create_thread once "
                    "(list_projects first to confirm the saved project). Do not fork, "
                    "create a worktree, change model or substitute a shell agent. "
                    "Then stop engineering and report the new chat. "
                    "Report errors or queued/ambiguous results; do not retry creation."
                )
        else:
            text += " Keep cleanup in this session; do not dispatch a successor yet."
    return {"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": text}}


def status(root: Path) -> dict:
    """The latest packet, dispatched packets and unsettled jobs."""
    with locked(root) as control:
        result = {"latest_handover": None, "dispatched": control["dispatched"]}
    latest = root / RUNTIME / "latest.json"
    if latest.exists():
        result["latest_handover"] = json.loads(latest.read_text())["id"]
    try:
        result["active_resources"] = unsettled_resources(root)
    except (HandoverError, OSError, ValueError, KeyError, TypeError):
        result["resource_status_error"] = "inspect_continuation_state_and_latest_packet"
    return result


def main() -> None:
    """Run the portable checkpoint protocol without launching unrequested agents."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "action", choices=("prepare", "dispatch-claim", "settle-local", "verify", "status", "hook")
    )
    parser.add_argument("--root", type=Path, default=Path.cwd())
    parser.add_argument("--session", default=os.environ.get("CODEX_THREAD_ID", ""))
    parser.add_argument("--handover")
    parser.add_argument("--trigger", choices=("auto", "manual"), default="manual")
    parser.add_argument("--job")
    args = parser.parse_args()
    root = repository(args.root)
    event = {}
    try:
        if args.action in {"dispatch-claim", "verify"} and not args.handover:
            raise HandoverError("handover_id_required")
        if args.action in {"prepare", "dispatch-claim"} and not args.session:
            raise HandoverError("session_id_required")
        if args.action == "hook":
            event = json.loads(sys.stdin.read(256_000))
            result = hook(root, event)
        elif args.action == "prepare":
            packet = prepare(root, args.session, args.trigger)
            result = {
                "handover": packet["id"],
                "directory": str(root / RUNTIME / "handovers" / packet["id"]),
            }
        elif args.action == "status":
            result = status(root)
        elif args.action == "verify":
            verify(root, read_packet(root, args.handover))
            result = {"verified": args.handover}
        elif args.action == "settle-local":
            if not args.session or not args.job:
                raise HandoverError("session_and_job_id_required")
            result = settle_local(root, args.session, args.job)
        else:
            result = dispatch_claim(root, args.handover, args.session)
    except CHECKPOINT_ERRORS as exc:
        if args.action != "hook":
            raise SystemExit(str(exc)) from exc
        result = {
            "systemMessage": (
                "Handover checkpoint unavailable. Continue in this chat and refresh the "
                "curated state before attempting a handover."
            ),
        }
    print(encoded(result), end="")


if __name__ == "__main__":
    main()
