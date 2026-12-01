"""Validate local Docker session samples and preserve their transport boundaries."""

import hashlib
import json
import math

from benchmark import direct_vs_proxied
from plan28_load import go_terminal_actions


def session_receipt(run, hashes, protocol="websocket"):
    """Require two complete arms with exactly matched usage and worker identities."""
    log = (run / "session-comparison.jsonl").read_bytes()
    hashes["session-comparison.jsonl"] = hashlib.sha256(log).hexdigest()
    prefix = "TestPgDockerSessionPathComparison/" + protocol
    metrics = (
        ("connect_ms", "echo_ms")
        if protocol == "websocket"
        else ("connect_ms", "ttft_ms", "complete_ms")
    )
    names = [
        "TestPgDockerSessionPathComparison",
        *[prefix + "/" + mode for mode in ("dial", "link")],
    ]
    if any(actions != ["pass"] for actions in go_terminal_actions(log, names).values()):
        raise ValueError("Session comparison lacks both unskipped Docker arms")
    arms = {}
    all_sessions = set()
    for mode in ("dial", "link"):
        name = "session-comparison-" + protocol + "-" + mode + ".json"
        raw = (run / name).read_bytes()
        hashes[name] = hashlib.sha256(raw).hexdigest()
        row = json.loads(raw)
        try:
            worker = row["worker"]
            if (
                row["mode"] != mode
                or row["protocol"] != protocol
                or row["samples"] != 100
                or row["warmup"] != 5
                or row["settled_usage_rows"] != 105
                or row["generation"] != 1
                or row["allocation_id"] != worker["allocation_id"]
                or row["revision_id"] != worker["revision"]
                or worker["agent_epoch"] != worker["artifact_verified_epoch"]
                or worker["agent_epoch"] < 1
            ):
                raise ValueError("Session comparison lost its cohort or worker identity")
            for key in (
                "image",
                "artifact_id",
                "app_id",
                "revision_id",
                "spec_sha256",
                "replica_id",
            ):
                if not row[key]:
                    raise ValueError("Session comparison lacks its release pins")
            for arm in ("direct", "platform"):
                values = row[arm]
                if len(values) != 100 or [r["index"] for r in values] != list(range(100)):
                    raise ValueError("Session comparison is missing ordered samples")
                for sample in values:
                    if any(
                        type(sample[k]) not in (int, float)
                        or not math.isfinite(sample[k])
                        or sample[k] <= 0
                        for k in metrics
                    ):
                        raise ValueError("Session comparison has invalid timings")
                    if protocol == "http_stream" and (
                        sample["events"] != 3
                        or not sample["connect_ms"] < sample["ttft_ms"] < sample["complete_ms"]
                        or sample["ttft_ms"] < 10
                        or sample["complete_ms"] < 30
                        or sample["complete_ms"] - sample["ttft_ms"] < 5
                    ):
                        raise ValueError("Stream comparison lacks complete ordered SSE output")
                    session = sample.get("session_id")
                    if arm == "platform":
                        if not session or session in all_sessions:
                            raise ValueError(
                                "Session comparison has a missing or repeated usage identity"
                            )
                        all_sessions.add(session)
                    elif session:
                        raise ValueError("Direct traffic unexpectedly received a platform session")
            arms[mode] = row
        except (KeyError, TypeError, AttributeError) as error:
            raise ValueError("Malformed session comparison") from error
    if any(
        arms["dial"][key] != arms["link"][key] for key in ("image", "artifact_id", "spec_sha256")
    ):
        raise ValueError("Dial and link measured different workload inputs")
    return {
        "allocations": [arms[mode]["allocation_id"] for mode in ("dial", "link")],
        "samples_per_arm": 100,
        "protocol": protocol,
        "scope": "Sequential local CPU sessions with five warmups; direct uses plaintext loopback, "
        "platform includes admission and authenticated worker ingress",
        "by_mode": {
            mode: {
                metric: direct_vs_proxied(
                    [r[metric] for r in row["direct"]], [r[metric] for r in row["platform"]]
                )
                for metric in metrics
            }
            for mode, row in arms.items()
        },
        "dial_vs_link": {
            metric: direct_vs_proxied(
                [r[metric] for r in arms["dial"]["platform"]],
                [r[metric] for r in arms["link"]["platform"]],
            )
            for metric in metrics
        },
    }
