"""Enforce per-package statement floors from a Go coverage profile (plan 08 section 4)."""

import argparse
from pathlib import Path

PREFIX = "github.com/semaphoreinf/platform/pkg/"
REQUIRED = {"admission", "directory", "placement"}
CRITICAL = {"directory", "placement", "metering"}


def check(profile: str) -> list[str]:
    """Fail closed on missing packages or malformed data; never average away a low package."""
    lines = profile.splitlines()
    if not lines or lines[0] not in {"mode: set", "mode: count", "mode: atomic"}:
        raise ValueError("missing or unsupported Go coverage mode")
    totals: dict[str, list[int]] = {}
    for line in lines[1:]:
        if not line.strip():
            continue
        location, statements, hits = line.rsplit(maxsplit=2)
        count, executions = int(statements), int(hits)
        if count < 0 or executions < 0 or ":" not in location:
            raise ValueError("invalid coverage counters or location")
        filename = location.rsplit(":", 1)[0]
        if not filename.startswith(PREFIX):
            continue
        package = filename[len(PREFIX) :].rsplit("/", 1)[0]
        if package.startswith("protocol/"):
            continue
        covered, total = totals.setdefault(package, [0, 0])
        totals[package] = [covered + (count if executions else 0), total + count]
    failures = [f"missing coverage: {name}" for name in sorted(REQUIRED - totals.keys())]
    for package, (covered, total) in sorted(totals.items()):
        floor = 85 if package in CRITICAL else 75
        if total == 0 or covered * 100 < total * floor:
            failures.append(f"{package}: {covered}/{total} statements; minimum {floor}%")
    return failures


def main() -> None:
    """Exit nonzero for insufficient evidence or any package below its floor."""
    parser = argparse.ArgumentParser()
    parser.add_argument("profile", type=Path)
    args = parser.parse_args()
    try:
        failures = check(args.profile.read_text())
    except (OSError, ValueError) as exc:
        raise SystemExit(f"coverage gate: {exc}") from exc
    if failures:
        raise SystemExit("coverage gate:\n" + "\n".join(failures))
    print("Coverage floors pass: 85% directory/placement/metering; 75% other first-party packages.")


if __name__ == "__main__":
    main()
