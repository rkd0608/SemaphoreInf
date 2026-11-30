"""Capture a read-only operator snapshot and join pinned-generation readiness evidence.

Sampling reads an existing app; it never deploys, allocates, alters capacity or deletes.
The admin token is read only from SEMA_APP_ADMIN_TOKEN and never written to the record.
Client and database clocks are related by HTTP brackets and an explicit drift policy.
"""

from __future__ import annotations

import argparse
import hashlib
import ipaddress
import json
import math
import os
import re
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import UTC, datetime, timedelta
from itertools import pairwise
from pathlib import Path

from benchmark import _instant


def _stamp():
    return datetime.now(UTC).isoformat(timespec="microseconds")


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise ValueError("capacity snapshot redirects are refused")


def capture(api, org, app, start, end, token, *, opener=None):
    """Bracket one bounded authenticated read, with credential-free output and errors."""
    origin = urllib.parse.urlsplit(api)
    try:
        loopback = ipaddress.ip_address(origin.hostname or "").is_loopback
    except ValueError:
        loopback = False
    if (
        not origin.hostname
        or origin.username is not None
        or origin.password is not None
        or origin.query
        or origin.fragment
        or origin.path not in ("", "/")
        or (origin.scheme != "https" and not (origin.scheme == "http" and loopback))
    ):
        raise ValueError("capacity API must be an HTTPS origin or numeric loopback HTTP origin")
    if not token or "\n" in token or "\r" in token:
        raise ValueError("a process-only operator credential is required")
    if not org or not app or len(org) > 128 or len(app) > 128:
        raise ValueError("bounded organization and app identities are required")
    if not timedelta(0) < _instant(end) - _instant(start) <= timedelta(hours=24):
        raise ValueError("capacity snapshot window must be positive and at most 24 hours")
    path = "/v1/operator/orgs/" + urllib.parse.quote(org, safe="")
    path += "/apps/" + urllib.parse.quote(app, safe="") + "/capacity-evidence"
    url = api.rstrip("/") + path + "?" + urllib.parse.urlencode({"from": start, "to": end})
    request = urllib.request.Request(url, headers={"Authorization": "Bearer " + token})
    client_sent = _stamp()
    begun = time.monotonic_ns()
    try:
        # Do not inherit HTTP(S)_PROXY: the explicit operator endpoint is the whole route.
        opener = opener or urllib.request.build_opener(
            urllib.request.ProxyHandler({}), _NoRedirect()
        )
        with opener.open(request, timeout=10) as response:
            if response.status != 200:
                raise ValueError("capacity snapshot requires HTTP 200")
            raw = response.read(8 * 1024 * 1024 + 1)
    except urllib.error.HTTPError as error:
        raise ValueError(f"capacity snapshot HTTP status {error.code}") from None
    except (urllib.error.URLError, TimeoutError, OSError):
        raise ValueError("capacity snapshot transport failed") from None
    elapsed = (time.monotonic_ns() - begun) / 1_000_000
    client_received = _stamp()
    if len(raw) > 8 * 1024 * 1024:
        raise ValueError("capacity snapshot exceeds the response bound")
    body = json.loads(raw)
    if body.get("ok") is not True or not isinstance(body.get("data"), dict):
        raise ValueError("invalid capacity snapshot envelope")
    evidence = body["data"]
    if (
        evidence.get("schema_version") != 1
        or evidence.get("organization") != org
        or evidence.get("app") != app
    ):
        raise ValueError("capacity snapshot scope does not match the request")
    _validate_shape(evidence)
    return {
        "client_sent_at": client_sent,
        "client_received_at": client_received,
        "elapsed_monotonic_ms": elapsed,
        "evidence": evidence,
    }


def _validate_shape(evidence):
    root = {
        "schema_version",
        "organization",
        "app",
        "app_id",
        "revision_id",
        "spec_sha256",
        "observed_at",
        "from",
        "to",
        "sessions",
        "replicas",
        "events",
        "truncated",
    }
    if set(evidence) != root or type(evidence["truncated"]) is not bool:
        raise ValueError("unexpected capacity snapshot fields")
    shapes = {
        "sessions": (
            {
                "session_id",
                "revision_id",
                "replica_id",
                "allocation_id",
                "generation",
                "state",
                "admitted_at",
            },
            {"started_at", "ended_at"},
            1000,
        ),
        "replicas": (
            {
                "replica_id",
                "revision_id",
                "agent_id",
                "agent_epoch",
                "generation",
                "state",
                "capacity",
                "held",
                "gateway_path_healthy",
                "lease_live",
            },
            set(),
            256,
        ),
        "events": (
            {"seq", "replica_id", "agent_epoch", "generation", "kind", "name", "at"},
            set(),
            10000,
        ),
    }
    for key, (required, optional, bound) in shapes.items():
        rows = evidence[key]
        if (
            not isinstance(rows, list)
            or len(rows) > bound
            or any(
                not isinstance(row, dict) or not required <= set(row) <= required | optional
                for row in rows
            )
        ):
            raise ValueError("unexpected or oversized capacity snapshot rows")


def write_record(path, value):
    """Create private, exclusive records even when the caller has an unusual umask."""
    raw = (json.dumps(value, indent=2, allow_nan=False) + "\n").encode()
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(descriptor, "wb") as stream:
        os.fchmod(stream.fileno(), 0o600)
        stream.write(raw)


def validate_clock_policy(policy):
    """Require explicit finite clock uncertainty bounds, without inferred defaults."""
    bounds = {
        "max_drift_ppm": (0, 10000),
        "max_distance_ms": (1, 3600000),
        "max_wall_error_ms": (0, 1000),
    }
    for key, (low, high) in bounds.items():
        value = policy.get(key)
        if type(value) not in (int, float) or not math.isfinite(value) or not low <= value <= high:
            raise ValueError("declare bounded finite clock policy: " + key)


def _samples(samples, scope, policy):
    required = {"organization", "app", "app_id", "revision_id", "spec_sha256"}
    if (
        set(scope) != required
        or any(not isinstance(v, str) or not v for v in scope.values())
        or not re.fullmatch(r"[0-9a-f]{64}", scope["spec_sha256"])
    ):
        raise ValueError("complete frozen capacity scope and native spec digest required")
    clean = []
    for sample in samples:
        evidence = sample["evidence"]
        _validate_shape(evidence)
        if evidence.get("schema_version") != 1 or any(
            evidence.get(k) != v for k, v in scope.items()
        ):
            raise ValueError("capacity snapshot scope or revision changed")
        sent, received = _instant(sample["client_sent_at"]), _instant(sample["client_received_at"])
        wall_ms = (received - sent).total_seconds() * 1000
        elapsed = sample["elapsed_monotonic_ms"]
        if (
            type(elapsed) not in (float, int)
            or not math.isfinite(elapsed)
            or not 0 <= elapsed <= 30000
            or wall_ms < 0
            or abs(wall_ms - elapsed) > policy["max_wall_error_ms"]
        ):
            raise ValueError("snapshot client clock stepped or bracket is invalid")
        db = _instant(evidence["observed_at"])
        clean.append((sent, received, db, evidence))
    return sorted(clean, key=lambda row: row[0])


def _request_bounds(requested, samples, policy):
    at = _instant(requested)
    nearby = [
        row
        for row in samples
        if max(abs((at - row[0]).total_seconds()), abs((at - row[1]).total_seconds())) * 1000
        <= policy["max_distance_ms"]
    ]
    if not any(received <= at for _, received, _, _ in nearby) or not any(
        sent >= at for sent, _, _, _ in nearby
    ):
        raise ValueError("request lacks nearby before-and-after clock samples")
    lower, upper = None, None
    for sent, received, db, _ in nearby:
        distance = max(abs((at - sent).total_seconds()), abs((at - received).total_seconds()))
        drift = timedelta(seconds=distance * policy["max_drift_ppm"] / 1_000_000)
        left, right = at + (db - received) - drift, at + (db - sent) + drift
        lower = left if lower is None else max(lower, left)
        upper = right if upper is None else min(upper, right)
    if lower > upper:
        raise ValueError("database/client clock bounds disagree")
    return lower, upper


def _join_one(row, snapshot, samples, scope, policy):
    if snapshot.get("truncated") is not False:
        raise ValueError("capacity snapshot is truncated")
    pins = [s for s in snapshot["sessions"] if s["session_id"] == row["session_id"]]
    if len(pins) != 1:
        raise ValueError("missing or duplicate admission pin")
    pin = pins[0]
    if (
        pin["revision_id"] != scope["revision_id"]
        or not pin.get("allocation_id")
        or type(pin["generation"]) is not int
        or pin["generation"] < 1
    ):
        raise ValueError("admission revision/allocation/generation pin is incomplete")
    if pin["state"] != "ended" or not pin.get("ended_at"):
        raise ValueError("admission has not settled")
    lower, upper = _request_bounds(row["requested_at"], samples, policy)
    if not _instant(snapshot["from"]) <= lower <= upper <= _instant(snapshot["to"]):
        raise ValueError("request clock bounds fall outside the captured inventory window")
    admitted = _instant(pin["admitted_at"])
    if lower > admitted or _instant(pin["ended_at"]) > _instant(snapshot["observed_at"]):
        raise ValueError("admission/observation times disagree with client clock bounds")
    client_admitted = row.get("admitted_at") or row.get("upgraded_at")
    if client_admitted:
        _, response_upper = _request_bounds(client_admitted, samples, policy)
        if admitted > response_upper:
            raise ValueError("database admission is later than the client admission response")
    replicas = [r for r in snapshot["replicas"] if r["replica_id"] == pin["replica_id"]]
    if (
        len(replicas) != 1
        or replicas[0]["agent_id"] != pin["allocation_id"]
        or replicas[0]["revision_id"] != pin["revision_id"]
    ):
        raise ValueError("replica allocation/revision lineage differs from the admission")
    events = [
        e
        for e in snapshot["events"]
        if e["replica_id"] == pin["replica_id"] and _instant(e["at"]) <= admitted
    ]
    events.sort(key=lambda e: e["seq"])
    if len({e["seq"] for e in events}) != len(events) or any(
        _instant(a["at"]) > _instant(b["at"]) for a, b in pairwise(events)
    ):
        raise ValueError("replica timeline ordering is ambiguous")
    healthy = [
        e
        for e in events
        if e["kind"] == "gateway_path"
        and e["name"] == "healthy"
        and e["generation"] == pin["generation"]
    ]
    if not healthy or len({e["agent_epoch"] for e in healthy}) != 1:
        raise ValueError("missing readiness history or ambiguous worker epoch")
    event = healthy[-1]
    if type(event["agent_epoch"]) is not int or event["agent_epoch"] < 1:
        raise ValueError("invalid worker epoch in readiness timeline")
    ready = [
        e
        for e in events
        if e["seq"] < event["seq"]
        and e["kind"] == "state"
        and e["name"] == "ready"
        and e["agent_epoch"] == event["agent_epoch"]
        and e["generation"] == pin["generation"]
    ]
    if not ready:
        raise ValueError("readiness transition is missing from the retained timeline")
    if any(
        e["seq"] > event["seq"]
        and (
            e["agent_epoch"] != event["agent_epoch"]
            or e["generation"] != pin["generation"]
            or (e["kind"] == "state" and e["name"] != "ready")
        )
        for e in events
    ):
        raise ValueError("generation readiness was invalidated before admission")
    ready_at = _instant(event["at"])
    if ready_at < lower:
        classification = "ready_before_request"
    elif ready_at > upper:
        classification = "ready_after_request"
    else:
        classification = "unknown_clock_overlap"
    return {
        "classification": classification,
        "replica_id": pin["replica_id"],
        "allocation_id": pin["allocation_id"],
        "generation": pin["generation"],
        "agent_epoch": event["agent_epoch"],
        "admittable_at": event["at"],
        "database_request_lower": lower.isoformat(),
        "database_request_upper": upper.isoformat(),
    }


def join_readiness(load, samples, scope, policy):
    """Join admission pins to readiness; never replace absent evidence with a latency heuristic.

    This proves when the selected generation became admittable. It does not establish a
    continuously live lease or an available slot at request time, so warm_hit_rate stays null.
    """
    validate_clock_policy(policy)
    rows = [row for row in load["sessions"] if row.get("session_id")]
    output, problems = [], []
    try:
        cleaned = _samples(samples, scope, policy)
        after = [evidence for sent, _, _, evidence in cleaned if sent >= _instant(load["ended_at"])]
        if not after:
            raise ValueError("missing post-load snapshot")
        snapshot = after[-1]
    except (KeyError, TypeError, ValueError) as error:
        cleaned, snapshot = [], None
        problems.append(str(error))
    seen = set()
    for row in rows:
        record = {"index": row["index"], "attempt": row["attempt"], "session_id": row["session_id"]}
        try:
            if row["session_id"] in seen:
                raise ValueError("duplicate client session identity")
            seen.add(row["session_id"])
            if snapshot is None:
                raise ValueError("no usable scoped post-load snapshot")
            record.update(_join_one(row, snapshot, cleaned, scope, policy))
        except (KeyError, TypeError, ValueError) as error:
            record.update(classification="unknown", reason=str(error))
        output.append(record)
    before = sum(r["classification"] == "ready_before_request" for r in output)
    after = sum(r["classification"] == "ready_after_request" for r in output)
    unknown = len(output) - before - after
    initial = None
    if cleaned:
        pre = [
            (received, evidence)
            for _, received, _, evidence in cleaned
            if 0
            <= (_instant(load["started_at"]) - received).total_seconds() * 1000
            <= policy["max_distance_ms"]
        ]
        if pre and pre[-1][1].get("truncated") is False:
            received_at, before_sample = pre[-1]
            live = [r for r in before_sample["replicas"] if r["state"] not in {"lost", "removed"}]
            initial = {
                "observed_at": before_sample["observed_at"],
                "age_at_load_start_ms": (_instant(load["started_at"]) - received_at).total_seconds()
                * 1000,
                "ready_idle_replicas": sum(
                    r["state"] == "ready"
                    and r["held"] == 0
                    and r["lease_live"] is True
                    and r["gateway_path_healthy"] is True
                    and r["revision_id"] == scope["revision_id"]
                    for r in live
                ),
                "busy_replicas": sum(r["held"] > 0 for r in live),
                "recycling_replicas": sum(r["state"] == "recycling" for r in live),
                "foreign_replicas": sum(r["revision_id"] != scope["revision_id"] for r in live),
                "evidence_ref": "sha256:"
                + hashlib.sha256(
                    json.dumps(before_sample, sort_keys=True, separators=(",", ":")).encode()
                ).hexdigest(),
            }
    return {
        "schema_version": 1,
        "definition": "selected generation admittable transition relative to client request",
        "clock_policy": policy,
        "clock_basis": "HTTP brackets plus declared maximum clock drift; not a clock certification",
        "sessions": output,
        "admitted_samples": len(output),
        "ready_before_request": before,
        "ready_after_request": after,
        "unknown": unknown,
        "ready_before_request_rate": before / len(output) if output and not unknown else None,
        "warm_hit_rate": None,
        "warm_hit_limit": "continuous slot/lease eligibility history is not established",
        "observed_initial_capacity": initial,
        "problems": problems,
    }


def main():
    """Capture one private sample or join explicit local evidence; never launch workloads."""
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    sample = commands.add_parser("sample")
    for name in ("api", "org", "app", "from", "to"):
        sample.add_argument("--" + name, required=True)
    sample.add_argument("--out", type=Path, required=True)
    joining = commands.add_parser("join")
    joining.add_argument("--input", type=Path, required=True)
    joining.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if args.command == "sample":
        result = capture(
            args.api,
            args.org,
            args.app,
            getattr(args, "from"),
            args.to,
            os.environ.get("SEMA_APP_ADMIN_TOKEN", ""),
        )
    else:
        data = json.loads(args.input.read_text())
        result = join_readiness(
            data["load_report"], data["samples"], data["scope"], data["clock_policy"]
        )
    write_record(args.out, result)


if __name__ == "__main__":
    main()
