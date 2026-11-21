"""R3 MVP-data checks without a target: cost, budgets, app output and console reads."""

import io
import json
import sys
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import mvp_data  # noqa: E402
import workloads  # noqa: E402


def passed(checks):
    return {name: ok for name, (ok, _) in checks.items()}


def test_cost_split_and_minutes_must_reconcile():
    good = {
        "totals": {
            "billed_micros": 1000,
            "session_micros": 600,
            "idle_micros": 400,
            "session_minutes": 2.0,
        },
        "groups": [{"billed_micros": 1000, "session_micros": 600, "idle_micros": 400}],
    }
    assert all(passed(mvp_data.cost_checks(good, 2.01)).values())
    bad = json.loads(json.dumps(good))
    bad["groups"][0]["idle_micros"] = 399
    bad["totals"]["unpriced"] = 1
    checks = passed(mvp_data.cost_checks(bad, 3.0))
    assert not checks["serving plus idle equals billed for the totals and every group"]
    assert not checks["the worker was billed at a known price"]
    assert not checks["cost session-minutes match settled usage"]


def test_budget_plan_alerts_after_about_a_minute_and_fills_in_about_four():
    limit, alert = mvp_data.budget_plan(spent=900, per_minute=383)
    assert limit == 900 + 1532
    assert 900 < limit * alert / 100 <= 900 + 383 + limit / 100
    with pytest.raises(ValueError, match="no price"):
        mvp_data.budget_plan(spent=900, per_minute=0)


def test_sse_frames_are_parsed_across_comments_and_multiline_data():
    raw = [
        ": heartbeat\n",
        "id: 7\n",
        "event: event\n",
        'data: {"kind":"cost.budget",\n',
        'data: "fields":{"level":50}}\n',
        "\n",
        "event: end\n",
        'data: "lifetime"\n',
        "\n",
    ]
    frames = mvp_data.parse_sse(raw)
    assert frames[0]["id"] == "7" and frames[0]["event"] == "event"
    assert json.loads(frames[0]["data"])["fields"]["level"] == 50
    assert frames[1] == {"event": "end", "data": '"lifetime"'}


def test_budget_alerts_must_arrive_once_each_in_rising_order():
    ok = mvp_data.budget_checks([{"level": 61}, {"level": 100}], 61)
    assert all(passed(ok).values())
    repeated = passed(mvp_data.budget_checks([{"level": 61}, {"level": 61}], 61))
    assert not repeated["no level is announced twice"]
    assert not repeated["the limit (100%) arrives on the live stream"]


class Stream:
    """A server-sent event response that yields scripted lines."""

    def __init__(self, text):
        self.body = io.BytesIO(text.encode())

    def readline(self):
        return self.body.readline()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False


def event(kind, **fields):
    data = json.dumps({"kind": kind, "at": "2026-11-21T00:00:00Z", "fields": fields})
    return f"id: 1\nevent: event\ndata: {data}\n\n"


def test_follow_budget_keeps_only_budget_events_and_stops_at_the_limit():
    text = (
        ": heartbeat\n\n"
        + event("session.ended")
        + event("cost.budget", level=61, limit_micros=10)
        + event("cost.budget", level=100, limit_micros=10)
        + event("cost.budget", level=100, limit_micros=10)
    )

    class Client:
        def stream(self, path, query):
            assert path == "/events/stream" and query["app"] == "budgetalert"
            return Stream(text)

    alerts = mvp_data.follow_budget(Client(), "budgetalert", deadline_s=60)
    assert [a["level"] for a in alerts] == [61, 100]


def test_output_checks_find_delay_gaps_and_duplicates():
    lines = [(1000 + 1000 * n + 40, f"r3-line seq={n} t={1000 + 1000 * n}") for n in range(1, 41)]
    assert all(passed(mvp_data.output_checks([*lines, (0, "other output")])).values())
    gapped = [line for line in lines if "seq=5 " not in line[1]] + [lines[3]]
    checks = passed(mvp_data.output_checks(gapped))
    assert not checks["no line is missing between the first and last delivered"]
    assert not checks["no line is delivered twice"]
    slow = [(arrival + 2500, text) for arrival, text in lines]
    assert not passed(mvp_data.output_checks(slow))["p95 print-to-follower delay under 2000 ms"]
    assert not passed(mvp_data.output_checks([]))["printed lines reach the follower"]


def test_series_total_and_session_pages():
    assert mvp_data.series_total({"counts": {"session.ended": [0, 3, 2]}}) == 5
    assert mvp_data.series_total(None) == 0
    pages = {
        None: {"sessions": [1, 2], "next": "c1"},
        "c1": {"sessions": [3], "next": ""},
    }

    class Client:
        def get(self, path, **query):
            assert path == "/sessions" and query["app"] == "a"
            return 200, pages[query.get("cursor")]

    assert mvp_data.count_sessions(Client(), "a") == 3


def test_envelope_reads_data_or_error():
    assert mvp_data.envelope(b'{"ok":true,"data":{"x":1}}') == {"x": 1}
    assert mvp_data.envelope(b'{"ok":false,"data":null,"error":"nope"}') == "nope"
    assert mvp_data.envelope(b"not json") is None


def test_the_printer_prefix_keeps_the_fixture_and_prints_numbered_lines(tmp_path):
    source = "print('serving')\n"
    namespace = {}
    exec(compile(mvp_data.PRINTER, "printer", "exec"), namespace)  # starts the daemon thread
    assert "_r3_lines" in namespace

    class Stack:
        max_workers, assets, dir = 2, tmp_path, tmp_path

    (tmp_path / "websocket-spec.json").write_text(
        json.dumps(
            {
                "command": ["python", "-u", "-c", source],
                "env": [],
                "session": {},
                "health": {},
            }
        )
    )

    class Suite:
        stack = Stack()

        def publish(self, kind):
            return Path("proof"), "image@sha256:x"

    run = workloads.Run(Suite(), "app-output", {"steps": {}}, org="org_x")
    spec = json.loads(run.spec(warm=1, max_replicas=1, command_prefix=mvp_data.PRINTER).read_text())
    assert spec["command"][:3] == ["python", "-u", "-c"]
    assert spec["command"][3] == mvp_data.PRINTER + source
    plain = json.loads(run.spec(warm=1, max_replicas=1).read_text())
    assert plain["command"][3] == source


def test_r3_names_registered_workloads():
    assert mvp_data.R3 == ["cold-start", "cost", "budget-alert", "app-output", "console-reads"]
    assert set(mvp_data.R3) <= set(workloads.WORKLOADS)


class Clock:
    """A manual clock the collector reads; each queue read advances it one second."""

    def __init__(self):
        self.now = 0.0


class TimedQueue:
    """Hands out scripted items at their times; empty reads advance the clock."""

    def __init__(self, clock, items):
        self.clock, self.items = clock, sorted(items, key=lambda item: item[0])

    def get(self, timeout):
        if self.items and self.items[0][0] <= self.clock.now:
            return self.items.pop(0)[1]
        self.clock.now += timeout
        raise mvp_data.queue.Empty


def test_collect_waits_for_output_to_start_then_measures_from_the_first_line():
    clock = Clock()
    # Output switched on, nothing for 61 s (the agent's off pause), then a line a second.
    items = [(61 + n, (0, f"r3-line seq={n} t=0")) for n in range(1, 200)]
    received, first_after = mvp_data.collect(
        TimedQueue(clock, items), seconds=60, start_bound_s=90, clock=lambda: clock.now
    )
    assert first_after == 62.0
    assert 58 <= len(received) <= 62


def test_collect_gives_up_at_the_start_bound_and_on_follower_exit():
    clock = Clock()
    received, first_after = mvp_data.collect(
        TimedQueue(clock, []), seconds=60, start_bound_s=90, clock=lambda: clock.now
    )
    assert received == [] and first_after is None and clock.now >= 90
    clock = Clock()
    received, first_after = mvp_data.collect(
        TimedQueue(clock, [(0, (0, "other")), (1, None)]), 60, 90, clock=lambda: clock.now
    )
    assert received == [(0, "other")] and first_after is None and clock.now < 5
