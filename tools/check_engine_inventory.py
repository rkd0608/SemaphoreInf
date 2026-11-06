"""Check reviewed state-owner fields against a pinned source tree without importing it.

The ledger records known owners and unresolved dependencies. Passing this check
means no reviewed field drift, never a complete or exportable session snapshot.
"""

import argparse
import ast
import hashlib
import json
import subprocess
from pathlib import Path


def assigned_fields(node: ast.ClassDef) -> set[str]:
    """Discover declared fields and direct self assignments, excluding nested classes."""
    names = set()
    for child in node.body:
        if isinstance(child, ast.AnnAssign) and isinstance(child.target, ast.Name):
            names.add(child.target.id)
        elif isinstance(child, ast.FunctionDef | ast.AsyncFunctionDef):
            for item in ast.walk(child):
                if isinstance(item, ast.Attribute) and isinstance(item.ctx, ast.Store):
                    if isinstance(item.value, ast.Name) and item.value.id == "self":
                        names.add(item.attr)
                if (
                    isinstance(item, ast.Call)
                    and isinstance(item.func, ast.Name)
                    and item.func.id == "setattr"
                    and len(item.args) >= 2
                    and isinstance(item.args[0], ast.Name)
                    and item.args[0].id == "self"
                    and isinstance(item.args[1], ast.Constant)
                    and type(item.args[1].value) is str
                ):
                    names.add(item.args[1].value)
    return names


def check(source: Path, ledger: dict) -> dict:
    """Fail on wrong base, missing owners, source changes or unreviewed attribute drift."""
    actual = subprocess.check_output(["git", "-C", str(source), "rev-parse", "HEAD"], text=True)
    problems = []
    if actual.strip() != ledger["base_commit"]:
        problems.append("source_revision_mismatch")
    count = 0
    identities = set()
    allowed = {"persist", "recreate", "immutable_pin", "settle_before_barrier", "unresolved"}
    for owner in ledger["owners"]:
        identity = (owner["path"], owner["class"])
        if identity in identities:
            problems.append("duplicate_owner:" + owner["class"])
        identities.add(identity)
        path = Path(owner["path"])
        if path.is_absolute() or ".." in path.parts:
            problems.append("invalid_owner_path")
            continue
        try:
            data = (source / path).read_bytes()
            classes = [
                node
                for node in ast.parse(data).body
                if isinstance(node, ast.ClassDef) and node.name == owner["class"]
            ]
        except (OSError, SyntaxError):
            problems.append("owner_source_unavailable:" + owner["class"])
            continue
        if hashlib.sha256(data).hexdigest() != owner["source_sha256"]:
            problems.append("source_changed:" + owner["class"])
        if len(classes) != 1:
            problems.append("owner_missing_or_ambiguous:" + owner["class"])
            continue
        discovered = assigned_fields(classes[0])
        reviewed = set(owner["fields"])
        if discovered != reviewed:
            problems.append("owner_fields_changed:" + owner["class"])
        for name, decision in owner["fields"].items():
            count += 1
            if decision["disposition"] not in allowed or not decision["reason"]:
                problems.append("unreviewed_field:" + owner["class"] + "." + name)
    return {
        "schema_version": 1,
        "reviewed_source_matches": not problems,
        "owner_count": len(ledger["owners"]),
        "field_count": count,
        "problems": problems,
        "unresolved_dependencies": ledger["unresolved_dependencies"],
        "complete_session_inventory": False,
        "checkpoint_supported": False,
    }


def main() -> None:
    """Run an offline drift check; this command performs no engine or GPU execution."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument(
        "--ledger",
        type=Path,
        default=Path(__file__).resolve().parents[1] / "engine/state-owners.json",
    )
    args = parser.parse_args()
    result = check(args.source, json.loads(args.ledger.read_text()))
    print(json.dumps(result, indent=2))
    if not result["reviewed_source_matches"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
