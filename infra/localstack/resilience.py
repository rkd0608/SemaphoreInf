"""Survive the operator's network and credentials during a run (Plan 20 phase 5).

The second staging suite run lost the Mac's network mid-run: every later workload failed on a
forced sign-in, and teardown gave up after one credential refresh. This module tells a
connectivity or credential failure apart from a real one, waits for the network and fresh
credentials instead of failing, and bounds every wait by the run's deadline.
"""

from __future__ import annotations

import re
import select
import sys
import time
from collections.abc import Callable

# Errors that mean the operator could not reach the API or AWS, not that the platform failed.
_CONNECTIVITY = re.compile(
    r"URLError|Connection (?:refused|reset|aborted)|timed out|Temporary failure in name"
    r"|nodename nor servname|Name or service not known|Network is unreachable|No route to host"
    r"|Could not connect to the endpoint URL|could not reach the hosted|RemoteDisconnected"
    r"|Failed to establish a new connection|EOF occurred in violation|Connect timeout"
    r"|connection was closed|getaddrinfo|i/o timeout|no such host|network is down",
    re.IGNORECASE,
)
# Errors that mean the AWS credentials of this process lapsed or could not be refreshed.
_EXPIRED = re.compile(
    r"ExpiredToken|RequestExpired|token (?:included in the request )?(?:is|has) expired"
    r"|Token has expired and refresh failed|Error when retrieving token|aws login"
    r"|InvalidClientTokenId|UnrecognizedClientException|security token .* invalid"
    r"|Unable to locate credentials|credentials? (?:have|has) expired",
    re.IGNORECASE,
)


def connectivity_error(text: str) -> bool:
    """Whether an error's text says the network, not the platform, failed."""
    return bool(_CONNECTIVITY.search(text or ""))


def credentials_expired(text: str) -> bool:
    """Whether an error's text says the AWS credentials lapsed."""
    return bool(_EXPIRED.search(text or ""))


class OfflineTooLong(Exception):
    """The network or credentials did not come back before the run had to stop."""


# TLS failures where a peer DID answer the ClientHello, but not in TLS: plain HTTP on 443
# (OpenSSL 3.2+ reports RECORD_LAYER_FAILURE, older ones WRONG_VERSION_NUMBER or
# HTTP_REQUEST). Waiting does not fix these: bench attempt run-bench-4 (2026-11-26) waited
# 70 paid minutes on RECORD_LAYER_FAILURE. Certificate and alert errors are deliberately NOT
# here: a captive portal, VPN reconnect or skewed clock produces them and the operator can fix
# those in a minute, so they keep the ordinary wait.
_EDGE_PROTOCOL = re.compile(
    r"RECORD_LAYER_FAILURE|WRONG_VERSION_NUMBER|packet length too long"
    r"|\[SSL: HTTPS?_(?:PROXY_)?REQUEST\]"
)
# Where online() appends untrusted probe output; the patterns never look past it.
EDGE_PROBE_MARK = "; edge probe:"
# Scheduled waiting on consecutive edge-protocol answers before the wait stops: the backoff
# 5+10+20+40+60 s crosses it after five pauses (about two and a quarter minutes).
EDGE_PROTOCOL_WINDOW_S = 120


def edge_protocol_error(text: str) -> bool:
    """Whether a TLS error says something answered on the port, just not in TLS."""
    return bool(_EDGE_PROTOCOL.search((text or "").split(EDGE_PROBE_MARK, 1)[0]))


class EdgeMisbehaving(OfflineTooLong):
    """The API's address answered, but not in TLS: an interceptor or wrong target, not an outage.

    A subclass of OfflineTooLong so every caller stops and tears down exactly as at a deadline.
    """


def backoff(attempt: int, *, first: float = 5, most: float = 60) -> float:
    """Seconds before check number attempt+1: first, doubling, at most most."""
    return min(most, first * (2 ** max(0, attempt)))


def answer_within(seconds: float, stream=None) -> str | None:
    """A line typed on an interactive stream within seconds, or None."""
    stream = stream or sys.stdin
    if not stream.isatty():
        time.sleep(seconds)
        return None
    ready, _, _ = select.select([stream], [], [], seconds)
    return stream.readline().strip() if ready else None


def wait_until_online(
    check: Callable[[], str | None],
    *,
    seconds_left: Callable[[], float],
    log: Callable[[str], None],
    hint: Callable[[str], str | None] = lambda _reason: None,
    pause: Callable[[float], str | None] | None = None,
) -> float:
    """Wait until check() reports no problem; return how long it took.

    check returns None when online, or the reason it is not. Each wait doubles up to a minute;
    pressing Enter checks again at once. When seconds_left() runs out, OfflineTooLong is raised
    so the caller can stop and tear down. hint(reason) may add an instruction, such as signing
    in to AWS again.
    """
    pause = pause or answer_within
    started = time.monotonic()
    reason = check()
    attempt = 0
    edge_waited = None  # scheduled seconds of consecutive edge-protocol answers
    while reason:
        if not edge_protocol_error(reason):
            edge_waited = None
        elif edge_waited is None:
            edge_waited = 0.0
        elif edge_waited >= EDGE_PROTOCOL_WINDOW_S:
            raise EdgeMisbehaving(
                f"the API address kept answering for {edge_waited:.0f} s, but not in TLS "
                f"(an interceptor or a wrong target, not an outage): {reason}"
            )
        left = seconds_left()
        if left <= 0:
            raise OfflineTooLong(f"still offline at the run's deadline: {reason}")
        wait = min(backoff(attempt), left)
        extra = hint(reason)
        log(f"offline ({reason}); checking again in {wait:.0f} s, or press Enter")
        if extra:
            log(extra)
        paused_at = time.monotonic()
        typed = pause(wait)
        if edge_waited is not None:
            # A full pause counts as scheduled; pressing Enter counts only the time it took,
            # so checking again early never shortens the window.
            edge_waited += wait if typed is None else time.monotonic() - paused_at
        attempt += 1
        reason = check()
    waited = time.monotonic() - started
    if attempt:
        log(f"online again after {waited:.0f} s")
    return waited
