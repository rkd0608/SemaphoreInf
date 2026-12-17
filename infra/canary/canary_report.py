"""A short report from stored canary records: latest runs, per-app medians and SLO breaches."""

from __future__ import annotations

import html
import statistics

from canary_timeline import PHASES


def _fmt(value) -> str:
    if value is None:
        return "-"
    if isinstance(value, float):
        return f"{value:.1f}"
    return str(value)


def summarize(records: list[dict]) -> dict:
    """Per app and CLI: run count, pass rate, median ready/first-request and phase seconds."""
    groups: dict[tuple[str, str], list[dict]] = {}
    for record in records:
        for step in record.get("steps", []):
            groups.setdefault((step.get("app", "?"), step.get("cli", "?")), []).append(step)
    summary = {}
    for (app, cli), steps in sorted(groups.items()):
        ready = [s["ready_s"] for s in steps if s.get("ready_s") is not None]
        first = [
            s["request"]["first_output_s"]
            for s in steps
            if (s.get("request") or {}).get("first_output_s") is not None
        ]
        phases = {}
        for phase in PHASES:
            values = [s["phases"][phase] for s in steps if phase in (s.get("phases") or {})]
            if values:
                phases[phase] = statistics.median(values)
        summary[f"{app}/{cli}"] = {
            "runs": len(steps),
            "passed": sum(1 for s in steps if "error" not in s),
            "median_ready_s": statistics.median(ready) if ready else None,
            "median_first_request_s": statistics.median(first) if first else None,
            "median_phase_s": phases,
            "slo_breaches": sum(1 for s in steps for slo in s.get("slo", []) if not slo["ok"]),
        }
    return summary


def markdown(records: list[dict], limit: int = 15) -> str:
    lines = ["# Release canary", ""]
    if not records:
        return "\n".join([*lines, "No canary runs recorded yet.", ""])
    lines += [
        "## Latest runs",
        "",
        "| Started (UTC) | Env | Trigger | Release | Outcome | Apps | Failures |",
        "|---|---|---|---|---|---|---|",
    ]
    for record in list(reversed(records))[:limit]:
        apps = ", ".join(
            f"{s['app']}/{s['cli']} {_fmt(s.get('ready_s'))}s" for s in record.get("steps", [])
        )
        failures = "; ".join(record.get("failures", []))[:160].replace("|", "/")
        lines.append(
            f"| {record.get('started_at', '')} | {record.get('environment', '')} | {record.get('trigger', '')} "
            f"| {record.get('release_version', '') or '-'} | **{record.get('outcome', '?')}** | {apps or '-'} "
            f"| {failures or '-'} |"
        )
    lines += [
        "",
        "## Per app (medians over these runs)",
        "",
        "| App / CLI | Runs | Passed | Ready s | First request s | Slowest phase | SLO breaches |",
        "|---|---|---|---|---|---|---|",
    ]
    for key, row in summarize(records).items():
        phases = row["median_phase_s"]
        slowest = max(phases, key=phases.get) if phases else None
        slow = f"{slowest} {phases[slowest]:.0f}s" if slowest else "-"
        lines.append(
            f"| {key} | {row['runs']} | {row['passed']} | {_fmt(row['median_ready_s'])} "
            f"| {_fmt(row['median_first_request_s'])} | {slow} | {row['slo_breaches']} |"
        )
    leaks = [r for r in records if r.get("leaks")]
    if leaks:
        lines += ["", "## Teardown leaks", ""]
        lines += [f"- {r['started_at']} {r['environment']}: {', '.join(r['leaks'])}" for r in leaks]
    return "\n".join([*lines, ""])


def html_page(records: list[dict]) -> str:
    """The Markdown report in a minimal standalone page (tables only, no scripts)."""
    rows = []
    for line in markdown(records).splitlines():
        if line.startswith("# "):
            rows.append(f"<h1>{html.escape(line[2:])}</h1>")
        elif line.startswith("## "):
            rows.append(f"<h2>{html.escape(line[3:])}</h2>")
        elif line.startswith("|---"):
            continue
        elif line.startswith("|"):
            cells = [html.escape(c.strip()).replace("**", "") for c in line.strip("|").split("|")]
            tag = "th" if not rows or not rows[-1].startswith("<tr") else "td"
            rows.append("<tr>" + "".join(f"<{tag}>{c}</{tag}>" for c in cells) + "</tr>")
        elif line.startswith("- "):
            rows.append(f"<p>{html.escape(line[2:])}</p>")
        elif line:
            rows.append(f"<p>{html.escape(line)}</p>")
    body, table = [], False
    for row in rows:
        if row.startswith("<tr") and not table:
            body.append("<table>")
            table = True
        if not row.startswith("<tr") and table:
            body.append("</table>")
            table = False
        body.append(row)
    if table:
        body.append("</table>")
    style = (
        "body{font:14px system-ui;margin:2rem;color:#222}table{border-collapse:collapse;margin:1rem 0}"
        "td,th{border:1px solid #ccc;padding:4px 8px;text-align:left}th{background:#f3f3f3}"
    )
    return (
        f"<!DOCTYPE html><html><head><meta charset=utf-8><title>Release canary</title>"
        f"<style>{style}</style></head><body>{''.join(body)}</body></html>\n"
    )
