"""Explicitly fake, bounded JSON-lines process harness carrying protobuf envelopes."""

import argparse
import base64
import json
import sys
import time
from pathlib import Path

from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.adapter import DuplexSessionAdapter
from semaphore_adapters.fake_engine import FakeEngine
from semaphore_adapters.file_store import FileSnapshotStore
from semaphore_adapters.model_profile import load_profile

from .runtime import Lease, Runner


class DevLeaseClient:
    """Local integration authority mirror; never used for production ownership."""

    def __init__(self, session_id: str, runner_id: str, epoch: int) -> None:
        """Initialize from the parent gateway's directory-confirmed lease."""
        self.session_id, self.runner_id, self.epoch = session_id, runner_id, epoch
        self.deadline = 0

    def refresh(self, session_id: str, runner_id: str) -> Lease:
        """Do not extend locally: only the parent may supply a newly confirmed lease."""
        return Lease(self.session_id, self.runner_id, self.epoch, self.deadline)


def main() -> None:
    """Run only with --fake; real sidecar operation uses the asynchronous binding."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--fake", action="store_true", required=True)
    parser.add_argument("--session", required=True)
    parser.add_argument("--runner", default="dev-runner")
    parser.add_argument("--epoch", type=int, default=1)
    parser.add_argument("--profile", default="adapters/profiles/fake_duplex.yaml")
    parser.add_argument("--snapshots", default="/tmp/semaphore-snapshots")
    args = parser.parse_args()
    profile = load_profile(Path(args.profile))
    engine = FakeEngine(profile.engine_capabilities)
    adapter = DuplexSessionAdapter(args.session, profile, engine)
    leases = DevLeaseClient(args.session, args.runner, args.epoch)
    runner = Runner(
        args.session, args.runner, args.epoch, leases, adapter, FileSnapshotStore(args.snapshots)
    )
    for line in sys.stdin:
        if len(line) > 2 * 1024 * 1024:
            raise ValueError("process frame too large")
        request = json.loads(line)
        try:
            op = request.get("op", "frame")
            if op == "lease":
                if (
                    request.get("session_id") != args.session
                    or request.get("runner_id") != args.runner
                    or type(request.get("epoch")) is not int
                    or request["epoch"] < runner.epoch
                    or type(request.get("expires_at_unix_ns")) is not int
                ):
                    raise ValueError("lease_identity_mismatch")
                monotonic_start = time.monotonic_ns()
                remaining = request["expires_at_unix_ns"] - time.time_ns()
                if not 0 < remaining <= 30_000_000_000:
                    raise ValueError("invalid_lease_expiry")
                leases.epoch = request["epoch"]
                leases.deadline = monotonic_start + remaining
                if leases.epoch != runner.epoch:
                    runner.rebind(leases.epoch)
                else:
                    runner.refresh()
                output = []
            elif op == "tick":
                output = [runner.tick()]
            else:
                env = Envelope.FromString(base64.b64decode(request["data"], validate=True))
                output = runner.handle(env)
                engine.advance_ms(100)
                output.extend(runner.drain())
            response = {
                "ready": op == "lease",
                "session_id": args.session,
                "runner_id": args.runner,
                "epoch": runner.epoch,
                "id": request.get("id", 0),
                "frames": [base64.b64encode(e.SerializeToString()).decode() for e in output],
            }
        except Exception as exc:
            response = {"id": request.get("id", 0), "error": str(exc), "frames": []}
        print(json.dumps(response), flush=True)


if __name__ == "__main__":
    main()
