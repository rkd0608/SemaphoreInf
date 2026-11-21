"""R3 "MVP data" workloads: cost, budget alerts, app output and console reads (Plan 22).

Each workload drives the real API with organization service keys over HTTPS, as a customer
would, and turns what it reads into named checks (run matrix rows DC-01, DC-02, DC-04, DC-05
and DC-06). The decisions live in small pure functions so they are tested without a target.
"""

from __future__ import annotations

import json
import math
import queue
import re
import ssl
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

# The matrix's latency bound for a printed line or a live event to reach a follower.
FOLLOW_BOUND_MS = 2000
# ClickHouse is filled by the controller's outbox shipper, so it lags PostgreSQL briefly.
CLICKHOUSE_CATCH_UP_S = 180
# How long app output is followed, and how often the app prints (one line a second).
FOLLOW_S = 60
# The agent pauses a replica's output follower for a minute while output is off
# (appdir agent_output offPause), so switched-on output can take that long to start.
START_BOUND_S = 90
LINE = re.compile(r"^r3-line seq=(\d+) t=(\d+)$")
# Prepended to the echo fixture's Python source: a daemon thread printing numbered lines with
# their wall-clock time in milliseconds. The image is unchanged; only the spec's command is.
PRINTER = (
    "import threading as _r3t, time as _r3m\n"
    "def _r3_lines():\n"
    "    n = 0\n"
    "    while True:\n"
    "        n += 1\n"
    "        print(f'r3-line seq={n} t={_r3m.time_ns() // 1000000}', flush=True)\n"
    "        _r3m.sleep(1)\n"
    "_r3t.Thread(target=_r3_lines, daemon=True).start()\n"
)
# Reads the console makes, by path and query, all organization-scoped (DC-05).
READS = (
    ("summary", "/summary", {"app"}),
    ("sessions", "/sessions", {"app"}),
    ("workers", "/workers", {"app"}),
    ("activity", "/activity", {"app"}),
    ("usage", "/usage", {"app"}),
    ("cold-start", "/cold-start", {"app"}),
    ("costs", "/costs", {"app", "window"}),
    ("series", "/series", {"app", "window"}),
)


class OrgApi:
    """HTTPS calls to one organization's API with a service key (or none)."""

    def __init__(self, origin, org, token, ca_bundle=None, opener=urllib.request.urlopen):
        """Bind the origin, organization and key; trust a private CA when given."""
        self.origin, self.org, self.token, self.opener = origin, org, token, opener
        self.context = ssl.create_default_context(cafile=str(ca_bundle) if ca_bundle else None)

    def request(self, method, path, query=None, body=None, timeout=20):
        """Return (status, data) for /v1/orgs/{org}<path>; data is the envelope's data."""
        url = f"{self.origin}/v1/orgs/{self.org}{path}"
        if query:
            url += "?" + urllib.parse.urlencode(query)
        headers = {"Accept": "application/json"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        payload = None
        if body is not None:
            payload = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(url, data=payload, method=method, headers=headers)
        try:
            with self.opener(request, timeout=timeout, context=self.context) as response:
                return response.status, envelope(response.read())
        except urllib.error.HTTPError as error:
            return error.code, envelope(error.read())

    def get(self, path, **query):
        """GET a read; return (status, data)."""
        return self.request("GET", path, query or None)

    def stream(self, path, query, timeout=30):
        """Open a server-sent event stream; the caller reads and closes the response."""
        url = f"{self.origin}/v1/orgs/{self.org}{path}?" + urllib.parse.urlencode(query)
        headers = {"Accept": "text/event-stream", "Authorization": f"Bearer {self.token}"}
        request = urllib.request.Request(url, headers=headers)
        return self.opener(request, timeout=timeout, context=self.context)


def envelope(raw):
    """The API's {ok, data, error} envelope's data, or the error text when there is none."""
    try:
        parsed = json.loads(raw or b"null")
    except ValueError:
        return None
    if isinstance(parsed, dict) and "data" in parsed:
        return parsed["data"] if parsed.get("data") is not None else parsed.get("error")
    return parsed


# -- pure checks ------------------------------------------------------------------------------


def cost_checks(costs, usage_minutes):
    """DC-06: serving + idle = billed for the totals and every group; minutes agree with usage.

    Cost minutes come from the allocation ledger's settled sessions, usage minutes from the
    usage table; both settle the same sessions, so they agree to a small rounding tolerance.
    """
    totals = costs.get("totals") or {}
    rows = [totals, *(costs.get("groups") or [])]
    split = all(
        r.get("session_micros", 0) + r.get("idle_micros", 0) == r.get("billed_micros") for r in rows
    )
    minutes = totals.get("session_minutes", 0.0)
    tolerance = max(0.05, 0.02 * usage_minutes)
    return {
        "serving plus idle equals billed for the totals and every group": (split, len(rows)),
        "the worker was billed at a known price": (
            totals.get("billed_micros", 0) > 0 and not totals.get("unpriced"),
            {"billed_micros": totals.get("billed_micros"), "unpriced": totals.get("unpriced")},
        ),
        "cost session-minutes match settled usage": (
            abs(minutes - usage_minutes) <= tolerance,
            {"costs": round(minutes, 4), "usage": round(usage_minutes, 4)},
        ),
    }


def budget_plan(spent, per_minute):
    """A limit reached about four minutes from now, alerting about a minute from now.

    Returns (limit_micros, alert_percent) with the alert level still above today's spend.
    """
    if per_minute <= 0:
        raise ValueError("the app's spend is not rising; the worker has no price")
    limit = spent + math.ceil(4 * per_minute)
    alert = min(99, max(1, math.floor(100 * (spent + per_minute) / limit) + 1))
    return limit, alert


def parse_sse(lines):
    """Server-sent event frames from raw text lines: a list of {id, event, data}."""
    frames, frame = [], {}
    for line in lines:
        line = line.rstrip("\r\n")
        if not line:
            if frame:
                frames.append(frame)
            frame = {}
            continue
        if line.startswith(":") or ":" not in line:
            continue
        field, value = line.split(":", 1)
        value = value[1:] if value.startswith(" ") else value
        if field == "data":
            frame["data"] = frame.get("data", "") + value
        elif field in ("id", "event"):
            frame[field] = value
    return frames


def budget_checks(alerts, alert_percent):
    """Each crossed level arrives once, in order: the alert level, then 100."""
    levels = [a["level"] for a in alerts]
    return {
        "the alert level arrives on the live stream": (alert_percent in levels, levels),
        "the limit (100%) arrives on the live stream": (100 in levels, levels),
        "no level is announced twice": (len(levels) == len(set(levels)), levels),
        "levels arrive in rising order": (levels == sorted(levels), levels),
    }


def output_checks(received):
    """DC-04 from (arrival_ms, text) pairs read from `app logs --follow`."""
    seqs, delays = [], []
    for arrival, text in received:
        match = LINE.match(text)
        if match:
            seqs.append(int(match[1]))
            delays.append(arrival - int(match[2]))
    duplicates = len(seqs) - len(set(seqs))
    missing = (max(seqs) - min(seqs) + 1 - len(set(seqs))) if seqs else 0
    ordered = sorted(delays)
    p95 = ordered[min(len(ordered) - 1, math.ceil(0.95 * len(ordered)) - 1)] if ordered else None
    return {
        "printed lines reach the follower": (len(seqs) >= FOLLOW_S // 2, len(seqs)),
        "no line is delivered twice": (duplicates == 0, duplicates),
        "no line is missing between the first and last delivered": (missing == 0, missing),
        f"p95 print-to-follower delay under {FOLLOW_BOUND_MS} ms": (
            p95 is not None and p95 < FOLLOW_BOUND_MS,
            {"p95_ms": p95, "max_ms": ordered[-1] if ordered else None, "n": len(ordered)},
        ),
    }


def series_total(series, kind="session.ended"):
    """Sum one kind's per-bucket counts from ClickHouse."""
    return sum((series or {}).get("counts", {}).get(kind) or [])


# -- workloads ------------------------------------------------------------------------------


def org_key(run, name, scopes, *, org=None, app=None):
    """Create an organization service key and return its token."""
    args = ["org-key", "create", "--org", org or run.org, "--name", name, "--scopes", scopes]
    if app:
        args += ["--app", app]
    return run.stack.api(*args)["token"]


def api(run, token, org=None):
    """An OrgApi for the run's (or another) organization."""
    return OrgApi(run.stack.origin, org or run.org, token, run.stack.ca_bundle)


def record(run, journey, checks):
    """Turn {name: (pass, detail)} into the journey's named checks."""
    for name, (passed, detail) in checks.items():
        journey.expect(name, passed, detail)


def cost(run):
    """DC-06: serving plus idle equals billed, and cost minutes match settled usage."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    run.load("load", sessions=12, concurrency=1, session_seconds=10, dial_timeout_s=60)
    run.end()
    reader = api(run, org_key(run, f"{run.app}-costs", "apps:read,usage:read"))
    status, costs = reader.get("/costs", app=run.app, window="1h")
    j.expect("costs are readable with a usage:read key", status == 200, status)
    run.outcome["costs"] = costs
    if status == 200:
        usage_minutes = float((run.outcome.get("usage") or {}).get("session_minutes") or 0)
        record(run, j, cost_checks(costs, usage_minutes))


def budget_alert(run, *, clock=time.monotonic, sleep=time.sleep):
    """A budget crossed while serving announces each level once on the live stream."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    client = api(run, org_key(run, f"{run.app}-budget", "apps:read,usage:read,deploy:write"))

    def spent():
        status, costs = client.get("/costs", app=run.app, window="1h")
        if status != 200:
            raise RuntimeError(f"costs read refused: {status} {costs}")
        return costs["totals"]["billed_micros"]

    first, started = spent(), clock()
    sleep(60)
    now = spent()
    per_minute = (now - first) * 60 / max(1.0, clock() - started)
    limit, alert = budget_plan(now, per_minute)
    status, budget = client.request(
        "PUT",
        "/costs/budget",
        {"app": run.app},
        {"limit_micros": limit, "alert_percent": alert},
    )
    j.expect("a deploy:write key sets the app's budget", status == 200, status)
    run.outcome["steps"]["budget"] = {
        "spent_micros": now,
        "per_minute_micros": round(per_minute, 1),
        "limit_micros": limit,
        "alert_percent": alert,
    }
    run.begin()
    background = run.load(  # sessions keep the worker serving while the budget fills
        "load", sessions=24, concurrency=1, session_seconds=10, dial_timeout_s=60
    )
    alerts = follow_budget(client, run.app, deadline_s=8 * 60, clock=clock)
    run.end()
    run.outcome["alerts"] = alerts
    run.outcome["load_report"] = str(background)
    record(run, j, budget_checks(alerts, alert))
    status, budget = client.get("/costs/budget", app=run.app)
    j.expect(
        "the budget records the limit as alerted",
        status == 200 and (budget or {}).get("alerted_percent") == 100,
        budget,
    )


def follow_budget(client, app, *, deadline_s, clock=time.monotonic):
    """Read cost.budget events for the app from the live stream until 100% or the deadline."""
    alerts, end = [], clock() + deadline_s
    with client.stream("/events/stream", {"app": app, "since": "3600"}) as response:
        buffer = []
        while clock() < end:
            raw = response.readline()
            if not raw:
                break
            buffer.append(raw.decode())
            if raw.strip():
                continue
            for frame in parse_sse(buffer):
                event = json.loads(frame.get("data") or "null") or {}
                if frame.get("event") == "event" and event.get("kind") == "cost.budget":
                    fields = event.get("fields") or {}
                    alerts.append({"level": fields.get("level"), "at": event.get("at"), **fields})
            buffer = []
            if any(a["level"] == 100 for a in alerts):
                break
    return alerts


def app_output(run):
    """DC-04: a line the app prints reaches `app logs --follow` within the bound, once."""
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1, command_prefix=PRINTER)
    owner = api(run, org_key(run, f"{run.app}-output", "apps:read,deploy:write"))
    status, setting = owner.request(
        "PUT", f"/apps/{run.app}/app-output", body={"retention_hours": 1}
    )
    j.expect("app output is switched on for the app", status == 200, setting)
    logs_key = org_key(run, f"{run.app}-logs", "logs:read", app=run.app)
    run.begin()
    received, first_after_s = follow_output(run, logs_key, FOLLOW_S)
    run.end()
    (run.dir / "followed.jsonl").write_text(
        "".join(json.dumps({"arrival_ms": a, "text": t}) + "\n" for a, t in received)
    )
    run.outcome["steps"]["output_started_after_s"] = first_after_s
    j.expect(
        f"output starts within {START_BOUND_S} s of switching it on",
        first_after_s is not None,
        first_after_s,
    )
    record(run, j, output_checks(received))


def collect(lines, seconds, start_bound_s=START_BOUND_S, clock=time.monotonic):
    """Collect followed lines: wait for the first up to the bound, then `seconds` more.

    Reads (arrival_ms, text) pairs from the queue; None means the follower ended. Returns the
    pairs and the seconds from the start to the first app line (None if it never came).
    """
    received, started, first = [], clock(), None
    end = started + start_bound_s
    while (left := end - clock()) > 0:
        try:
            item = lines.get(timeout=min(left, 1.0))
        except queue.Empty:
            continue
        if item is None:
            break
        received.append(item)
        if first is None and LINE.match(item[1]):
            first = clock()
            end = first + seconds
    return received, (round(first - started, 1) if first is not None else None)


def pump(stdout, lines):
    """Forward the follower's JSON lines with their arrival time, then None at its end."""
    for line in stdout:
        try:
            text = json.loads(line).get("text", "")
        except ValueError:
            continue
        lines.put((time.time_ns() // 1_000_000, text))
    lines.put(None)


def follow_output(run, key, seconds):
    """Run the CLI follower; return its (arrival_ms, text) lines and the start delay."""
    process = subprocess.Popen(
        [
            str(run.stack.cli_path),
            "app",
            "logs",
            "--org",
            run.org,
            "--name",
            run.app,
            "--follow",
            "--since",
            "0",
            "--output",
            "json",
        ],
        cwd=run.dir,
        env=run.stack.cli_env(SEMA_API_KEY=key),
        stdout=subprocess.PIPE,
        stderr=(run.dir / "follow.stderr").open("ab"),
        text=True,
    )
    lines = queue.Queue()
    threading.Thread(target=pump, args=(process.stdout, lines), daemon=True).start()
    try:
        return collect(lines, seconds)
    finally:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()


def console_reads(run, *, clock=time.monotonic, sleep=time.sleep):
    """DC-05 and DC-02: console reads stay in their organization; ClickHouse agrees.

    Every read answers its own organization's key and refuses another's, and ClickHouse
    counts the same ended sessions PostgreSQL settled.
    """
    from workloads import Journey

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    run.load("load", sessions=10, concurrency=1, session_seconds=3, dial_timeout_s=60)
    run.end()
    scopes = "apps:read,usage:read"
    viewer = api(run, org_key(run, f"{run.app}-viewer", scopes))
    outsider_org = run.suite.extra_organization(f"{run.app}-outsider")
    outsider = api(run, org_key(run, f"{run.app}-outsider", scopes, org=outsider_org))
    anonymous = api(run, "")
    statuses = {}
    for name, path, params in READS:
        query = {k: v for k, v in (("app", run.app), ("window", "1h")) if k in params}
        own, _ = viewer.get(path, **query)
        other, _ = outsider.get(path, **query)
        statuses[name] = {"viewer": own, "outsider": other}
    statuses["anonymous"] = {"summary": anonymous.get("/summary")[0]}
    run.outcome["statuses"] = statuses
    j.expect(
        "every console read answers its own organization's key",
        all(s["viewer"] == 200 for n, s in statuses.items() if n != "anonymous"),
        {n: s["viewer"] for n, s in statuses.items() if n != "anonymous"},
    )
    j.expect(
        "another organization's key gets 404 on every read",
        all(s["outsider"] == 404 for n, s in statuses.items() if n != "anonymous"),
        {n: s["outsider"] for n, s in statuses.items() if n != "anonymous"},
    )
    j.expect("a read without a key gets 401", statuses["anonymous"]["summary"] == 401, statuses)
    settled = int((run.outcome.get("usage") or {}).get("session_count") or 0)
    listed = count_sessions(viewer, run.app)
    j.expect("the sessions list shows every settled session", listed == settled, (listed, settled))
    counted, waited, started = None, 0.0, clock()
    while waited <= CLICKHOUSE_CATCH_UP_S:
        status, series = viewer.get("/series", app=run.app, window="1h")
        counted = series_total(series) if status == 200 else None
        if counted == settled:
            break
        sleep(10)
        waited = clock() - started
    run.outcome["clickhouse"] = {"ended": counted, "settled": settled, "waited_s": round(waited)}
    j.expect(
        f"ClickHouse counts the settled sessions within {CLICKHOUSE_CATCH_UP_S} s",
        counted == settled and settled > 0,
        run.outcome["clickhouse"],
    )


def count_sessions(client, app, max_pages=50):
    """Count the app's sessions across keyset pages."""
    total, cursor = 0, None
    for _ in range(max_pages):
        query = {"app": app, **({"cursor": cursor} if cursor else {})}
        status, page = client.get("/sessions", **query)
        if status != 200:
            return None
        total += len(page.get("sessions") or [])
        cursor = page.get("next")
        if not cursor:
            return total
    return None


MVP_WORKLOADS = {
    "cost": cost,
    "budget-alert": budget_alert,
    "app-output": app_output,
    "console-reads": console_reads,
}
# R3 in the run matrix: cold start (the existing workload), then the four above.
R3 = ["cold-start", *MVP_WORKLOADS]
