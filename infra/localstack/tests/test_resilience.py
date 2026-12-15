"""The harness survives the operator's network and credentials (Plan 20 phase 5, items 7-12)."""

import json
import os
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import report  # noqa: E402
import resilience  # noqa: E402
import staging_suite  # noqa: E402
import workloads  # noqa: E402


def test_connectivity_and_credential_failures_are_told_apart_from_platform_failures():
    offline = [
        "aws sts failed: Could not connect to the endpoint URL: https://sts.amazonaws.com/",
        "URLError: <urlopen error [Errno 8] nodename nor servname provided, or not known>",
        "sema-app org list exited 1: could not reach the hosted authentication API",
        "RuntimeError: sema-app app suspend exited 1: dial tcp: lookup api: no such host",
        "ConnectionResetError: [Errno 54] Connection reset by peer",
    ]
    expired = [
        "aws sts failed: Error when retrieving token from sso: Token has expired and refresh"
        " failed",
        "An error occurred (ExpiredToken) when calling the GetCallerIdentity operation",
        "Unable to locate credentials. You can configure credentials by running aws login",
    ]
    platform = [
        "TimeoutError: app workers still live 300 s after suspend",
        "RuntimeError: sema-app deployment stage exited 1: HTTP 409 revision conflict",
        "AssertionError: 2 sessions admitted to a dead worker",
    ]
    assert all(resilience.connectivity_error(m) for m in offline)
    assert all(resilience.credentials_expired(m) for m in expired)
    assert not any(
        resilience.connectivity_error(m) or resilience.credentials_expired(m) for m in platform
    )


def test_wait_until_online_waits_with_backoff_and_stops_at_the_deadline():
    reasons = iter(["API unreachable", "AWS credentials expired", None])
    waits, lines = [], []
    waited = resilience.wait_until_online(
        lambda: next(reasons),
        seconds_left=lambda: 3600,
        log=lines.append,
        hint=lambda r: "sign in again" if "credentials" in r else None,
        pause=waits.append,
    )
    assert waits == [5, 10] and waited >= 0
    assert any("sign in again" in line for line in lines) and "online again" in lines[-1]
    # Already online: no wait at all.
    assert resilience.wait_until_online(lambda: None, seconds_left=lambda: 0, log=lines.append) < 1
    with pytest.raises(resilience.OfflineTooLong, match="deadline"):
        resilience.wait_until_online(
            lambda: "AWS unreachable", seconds_left=lambda: 0, log=lines.append, pause=waits.append
        )
    # Waits never pass the deadline.
    left = iter([3, 0])
    short = []
    with pytest.raises(resilience.OfflineTooLong):
        resilience.wait_until_online(
            lambda: "x", seconds_left=lambda: next(left), log=lines.append, pause=short.append
        )
    assert short == [3]
    assert [resilience.backoff(n) for n in range(6)] == [5, 10, 20, 40, 60, 60]


class FakeTarget:
    """A target whose connection can drop; it records what the suite asked."""

    name = "fake"
    faults = frozenset()
    max_workers = 1
    run_id = "fake"

    def __init__(self, directory, online=()):
        self.dir = directory
        self.online_answers = list(online)
        self.prepared = 0

    def online(self):
        return self.online_answers.pop(0) if self.online_answers else None

    def seconds_left(self):
        return 3600

    def before_workload(self):
        self.prepared += 1
        return {}

    def sampler(self):
        return None

    def reset_database_statistics(self):
        pass


@pytest.fixture
def no_waiting(monkeypatch):
    monkeypatch.setattr(resilience, "answer_within", lambda seconds, stream=None: None)


def test_a_workload_that_failed_on_the_connection_runs_once_more(tmp_path, monkeypatch, no_waiting):
    seen = []

    def flaky(run):
        seen.append((run.dir.name, run.app))
        if len(seen) == 1:
            raise RuntimeError(
                "sema-app org list exited 1: could not reach the hosted authentication API"
            )

    monkeypatch.setitem(workloads.WORKLOADS, "flaky", flaky)
    stack = FakeTarget(tmp_path)
    outcome = {}
    workloads.run_suite(stack, ["flaky"], outcome)
    result = outcome["workloads"]["flaky"]
    assert result["status"] == "complete" and outcome["status"] == "complete"
    assert result["attempts"][0]["status"] == "failed"
    # The retry has its own directory and app, so nothing of the first attempt is reused.
    assert seen == [("flaky", "flaky"), ("flaky-attempt2", "flakyr2")]
    assert stack.prepared == 2


def test_a_platform_failure_is_not_retried(tmp_path, monkeypatch, no_waiting):
    calls = []

    def broken(run):
        calls.append(run.dir.name)
        raise RuntimeError("HTTP 409 revision conflict")

    monkeypatch.setitem(workloads.WORKLOADS, "broken", broken)
    outcome = {}
    workloads.run_suite(FakeTarget(tmp_path), ["broken"], outcome)
    assert calls == ["broken"] and outcome["workloads"]["broken"]["status"] == "failed"
    assert outcome["status"] == "partial"


def test_a_failure_while_offline_is_retried_after_the_network_returns(
    tmp_path, monkeypatch, no_waiting
):
    calls = []

    def needs_network(run):
        calls.append(run.dir.name)
        if len(calls) == 1:
            raise RuntimeError("HTTP 500")  # an opaque error, but the target is offline now

    monkeypatch.setitem(workloads.WORKLOADS, "needs-network", needs_network)
    # online: before the workload, when classifying the failure, then twice before the retry.
    stack = FakeTarget(tmp_path, online=[None, "API unreachable", "API unreachable", None])
    outcome = {}
    workloads.run_suite(stack, ["needs-network"], outcome)
    result = outcome["workloads"]["needs-network"]
    assert calls == ["needs-network", "needs-network-attempt2"]
    assert (
        result["status"] == "complete"
        and result["attempts"][0]["error"] == "RuntimeError: HTTP 500"
    )


def test_offline_past_the_deadline_stops_the_suite(tmp_path, monkeypatch, no_waiting):
    monkeypatch.setitem(workloads.WORKLOADS, "never", lambda run: None)
    stack = FakeTarget(tmp_path, online=["AWS unreachable"] * 10)
    stack.seconds_left = lambda: 0
    with pytest.raises(resilience.OfflineTooLong):
        workloads.run_suite(stack, ["never"], {})


class FakeStaging:
    """Teardown that needs credentials and the network to verify."""

    def __init__(self, problems, results):
        self.problems, self.results, self.downs = list(problems), list(results), 0

    def aws_problem(self):
        return self.problems.pop(0) if self.problems else None

    def down(self):
        self.downs += 1
        return self.results.pop(0)


def test_teardown_waits_for_credentials_and_retries_until_verified():
    staging = FakeStaging(
        problems=["AWS credentials expired", "AWS credentials expired", None, None, None],
        results=[
            {
                "verified_empty": False,
                "errors": ["terraform destroy: Could not connect to the endpoint URL"],
            },
            {"verified_empty": True, "errors": []},
        ],
    )
    pauses, lines = [], []
    result = staging_suite.teardown_until_verified(
        staging, pause=lambda s: pauses.append(s), log=lines.append
    )
    assert result["verified_empty"] and staging.downs == 2 and len(result["attempts"]) == 2
    assert any("credentials expired" in line for line in lines)


def test_teardown_can_be_left_for_later_and_stays_unverified():
    staging = FakeStaging(problems=["AWS unreachable"] * 5, results=[])
    result = staging_suite.teardown_until_verified(
        staging, pause=lambda s: "later", log=lambda m: None
    )
    assert result == {"verified_empty": False, "deferred": True, "attempts": []}
    assert staging.downs == 0


def test_teardown_accepts_verified_cleanup_and_preserves_pending_key_receipt():
    receipt = {
        "verified_empty": False,
        "verified_cleanup": True,
        "pending_key_deletions": [
            {"arn": "key", "state": "PendingDeletion", "deletion_date": "later"}
        ],
        "errors": [],
    }
    staging = FakeStaging(problems=[None], results=[receipt])
    result = staging_suite.teardown_until_verified(
        staging, pause=lambda _: pytest.fail("unexpected retry"), log=lambda _: None
    )
    assert result["verified_empty"] is False
    assert result["verified_cleanup"] is True
    assert result["pending_key_deletions"] == receipt["pending_key_deletions"]
    assert staging.downs == 1


def test_teardown_stops_after_repeated_non_network_failures():
    failure = {"verified_empty": False, "errors": ["DependencyViolation: sg in use"]}
    staging = FakeStaging(problems=[], results=[dict(failure) for _ in range(5)])
    result = staging_suite.teardown_until_verified(
        staging, pause=lambda s: None, log=lambda m: None
    )
    assert not result["verified_empty"] and staging.downs == staging_suite.TEARDOWN_TRIES


def test_static_credentials_can_be_refreshed_at_the_prompt(monkeypatch):
    staging = FakeStaging(
        problems=["AWS credentials expired", None], results=[{"verified_empty": True, "errors": []}]
    )
    refreshed = []
    result = staging_suite.teardown_until_verified(
        staging, pause=lambda s: "keys", log=lambda m: None, prompt=lambda: refreshed.append(1)
    )
    assert result["verified_empty"] and refreshed == [1]
    monkeypatch.delenv("AWS_PROFILE", raising=False)
    assert "keys" in staging_suite.credential_hint("AWS credentials expired")
    monkeypatch.setenv("AWS_PROFILE", "staging")
    assert "aws login --profile staging" in staging_suite.credential_hint("AWS credentials expired")


def test_the_second_users_email_is_collected_at_launch(monkeypatch):
    monkeypatch.delenv(workloads.SECOND_EMAIL, raising=False)
    workloads.collect_launch_inputs(["steady-reuse"], ask=lambda _p: pytest.fail("asked"))
    answers = iter(["", "not-an-email", "second@example.test"])
    workloads.collect_launch_inputs(["team"], ask=lambda _p: next(answers), interactive=True)
    assert os.environ[workloads.SECOND_EMAIL] == "second@example.test"
    # Already known: not asked again.
    workloads.collect_launch_inputs(["team"], ask=lambda _p: pytest.fail("asked"), interactive=True)
    monkeypatch.setenv(workloads.SECOND_EMAIL, "oops")
    with pytest.raises(ValueError, match="not an email"):
        workloads.collect_launch_inputs(["team"], interactive=True)
    monkeypatch.delenv(workloads.SECOND_EMAIL)
    with pytest.raises(ValueError, match="needs"):
        workloads.collect_launch_inputs(["team"], interactive=False)
    with pytest.raises(ValueError, match="no valid email"):
        workloads.collect_launch_inputs(["team"], ask=lambda _p: "x", interactive=True)


def test_the_console_step_ends_only_on_done(tmp_path):
    read, write = os.pipe()
    os.write(write, b"\nyes\nDone\n")
    with os.fdopen(read) as stream:
        assert workloads.wait_for_done(5, stream=stream) == "done"
    os.close(write)
    read, write = os.pipe()
    os.close(write)
    with os.fdopen(read) as stream:
        assert workloads.wait_for_done(5, stream=stream) == "input_closed"
    read, write = os.pipe()
    with os.fdopen(read) as stream:
        os.write(write, b"\n")
        assert workloads.wait_for_done(0.2, stream=stream) == "timed_out"
    os.close(write)


def test_counter_deltas_are_exact_and_survive_restarts():
    start = 100.0
    # Baseline 10 before the window, then +2, a restart to 1 (counts 1), then +3.
    assert report.counter_delta([(90, 8), (99, 10), (110, 12), (120, 1), (130, 4)], start) == 6
    # First seen inside the window: it started at zero.
    assert report.counter_delta([(110, 3), (120, 3)], start) == 3
    # Nothing new in the window.
    assert report.counter_delta([(90, 5), (100, 5)], start) == 0


def test_bucket_quantiles_follow_prometheus_interpolation():
    buckets = {0.1: 2.0, 0.5: 6.0, 1.0: 10.0, float("inf"): 10.0}
    assert report.bucket_quantile(0.5, buckets) == pytest.approx(0.1 + 0.4 * (3 / 4))
    assert report.bucket_quantile(0.1, buckets) == pytest.approx(0.05)
    assert report.bucket_quantile(1.0, buckets) == pytest.approx(1.0)
    # The open top bucket answers its lower edge.
    assert report.bucket_quantile(0.99, {1.0: 5.0, float("inf"): 10.0}) == 1.0
    assert report.bucket_quantile(0.5, {}) is None
    assert report.bucket_quantile(0.5, {1.0: 0.0, float("inf"): 0.0}) is None
    # A lazily created series can make deltas dip; cumulative counts are smoothed.
    assert report.bucket_quantile(0.5, {0.1: 4.0, 0.5: 3.0, float("inf"): 8.0}) is not None


def test_platform_metrics_report_whole_counts(monkeypatch):
    start, end = datetime.fromtimestamp(1000, UTC), datetime.fromtimestamp(1300, UTC)

    class Stack:
        def prometheus_url(self):
            return "http://prometheus.test"

    def fake_query(_stack, query, _at):
        series = {
            "semaphore_x_seconds_count": [({"job": "a"}, [(990, 4), (1100, 6), (1290, 7)])],
            "semaphore_x_seconds_bucket": [
                ({"le": "0.5"}, [(990, 2), (1290, 4)]),
                ({"le": "+Inf"}, [(990, 4), (1290, 7)]),
            ],
            "semaphore_y_total": [({}, [(1010, 2), (1200, 9)])],
        }
        name = query.split("[", 1)[0]
        return [
            {"metric": m, "values": [[t, str(v)] for t, v in pts]}
            for m, pts in series.get(name, [])
        ]

    monkeypatch.setattr(report, "prometheus", fake_query)
    monkeypatch.setattr(
        report,
        "metadata",
        lambda _s: {
            "semaphore_x_seconds": [{"type": "histogram"}],
            "semaphore_y_total": [{"type": "counter"}],
        },
    )
    summary = report.platform_metrics(Stack(), start, end)
    assert summary["semaphore_x_seconds"]["count"] == 3
    assert summary["semaphore_y_total"]["increase"] == 9
    assert summary["semaphore_x_seconds"]["p50"] == pytest.approx(0.5 * (1.5 / 2))
    json.dumps(summary)


def test_a_comparison_run_turns_the_client_retry_off(tmp_path, monkeypatch):
    class Loader(FakeTarget):
        origin, boot_allowance_s = "https://api.example.test", 0

        def cli_env(self, **extra):
            return extra

        def cli(self, *args, env=None, timeout=600, stop_grace=0):
            self.written = json.loads(Path(args[args.index("--workload") + 1]).read_text())
            return ""

    stack = Loader(tmp_path)
    suite = workloads.Suite(stack)
    suite.org = "org_1"
    for value, expected in (("", None), ("1", True)):
        monkeypatch.setenv(workloads.NO_EDGE_RETRY, value)
        outcome = {"steps": {}}
        run = workloads.Run(suite, "gateway-restart", outcome)
        run.keys = {"usage:read": "k", "sessions:mint": "m"}
        run.load("load", sessions=1, concurrency=1, session_seconds=1, dial_timeout_s=1)
        assert stack.written.get("no_edge_retry") is expected
        assert ("edge_retry" in outcome) is bool(expected)


def test_arrival_order_treats_near_simultaneous_requests_as_ties():
    def row(requested, admitted):
        return {
            "requested_at": f"2026-11-18T20:33:{requested}-05:00",
            "admitted_at": f"2026-11-18T20:33:{admitted}-05:00",
        }

    # The 2026-11-19 run: two requests 38 microseconds apart, the second admitted first.
    tie = [
        row("33.143447", "37.287969"),
        row("33.143485", "33.239127"),
        row("37.241935", "41.419304"),
        row("41.290097", "45.489071"),
    ]
    assert workloads.served_in_arrival_order(tie)
    # A request clearly later that overtakes an earlier one is out of order.
    overtaken = [row("33.000000", "40.000000"), row("34.000000", "35.000000")]
    assert not workloads.served_in_arrival_order(overtaken)
    assert workloads.served_in_arrival_order(
        [row("33.000000", "34.000000"), row("35.000000", "36.000000")]
    )


def test_a_non_tls_answer_on_the_api_port_is_not_an_outage():
    """run-bench-4 (2026-11-26): plain HTTP on 443 read as offline for 70 paid minutes."""
    assert resilience.edge_protocol_error("[SSL: RECORD_LAYER_FAILURE] record layer failure")
    assert resilience.edge_protocol_error("[SSL: WRONG_VERSION_NUMBER] wrong version number")
    assert resilience.edge_protocol_error("[SSL: HTTP_REQUEST] http request")
    for transient in (
        "API unreachable: <urlopen error [Errno 8] nodename nor servname provided>",
        "AWS unreachable",
        "AWS credentials expired",
        "[SSL: UNEXPECTED_EOF_WHILE_READING] EOF occurred in violation of protocol",
        # A captive portal, VPN reconnect or skewed clock: keep the ordinary wait.
        "[SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: Hostname mismatch",
        "[SSL: SSLV3_ALERT_HANDSHAKE_FAILURE] ssl/tls alert handshake failure",
        "the server said: The plain HTTP request was sent to HTTPS port",
    ):
        assert not resilience.edge_protocol_error(transient)


def test_the_patterns_never_read_the_untrusted_probe_output():
    text = "API reachable?" + resilience.EDGE_PROBE_MARK + " NOT TLS: b'RECORD_LAYER_FAILURE'"
    assert not resilience.edge_protocol_error(text)


def test_wait_until_online_stops_after_two_minutes_of_plain_text_answers():
    waits = []
    reason = (
        "API answered in plain text: [SSL: RECORD_LAYER_FAILURE] record layer failure"
        + resilience.EDGE_PROBE_MARK
        + " x"
    )
    with pytest.raises(resilience.EdgeMisbehaving, match="not in TLS") as stopped:
        resilience.wait_until_online(
            lambda: reason, seconds_left=lambda: 3600, log=lambda _l: None, pause=waits.append
        )
    # 5+10+20+40+60 s: long enough to ride out a blip, far short of the hour left. The
    # caller's OfflineTooLong handling (stop and tear down) still applies.
    assert waits == [5, 10, 20, 40, 60]
    assert sum(waits) >= resilience.EDGE_PROTOCOL_WINDOW_S
    assert isinstance(stopped.value, resilience.OfflineTooLong)
    assert "edge probe: x" in str(stopped.value)


def test_an_interleaved_outage_resets_the_plain_text_window():
    edge = "API answered in plain text: [SSL: RECORD_LAYER_FAILURE] record layer failure"
    # Backoff is at its 60 s cap after the outage: two more answers stay under the window.
    reasons = iter([edge] * 5 + ["AWS unreachable"] + [edge] * 2 + [None])
    waited = resilience.wait_until_online(
        lambda: next(reasons),
        seconds_left=lambda: 3600,
        log=lambda _l: None,
        pause=lambda _s: None,
    )
    assert waited >= 0
