"""Engine-independent directory lease contracts and the trusted parent-process mirror."""

import time
from dataclasses import dataclass
from typing import Protocol


@dataclass(frozen=True)
class Lease:
    """Directory-confirmed ownership with a local monotonic validity deadline."""

    session_id: str
    runner_id: str
    epoch: int
    deadline_ns: int


class LeaseClient(Protocol):
    """Authority seam; an implementation must never extend a lease from local belief."""

    def refresh(self, session_id: str, runner_id: str) -> Lease:
        """Return a previously confirmed lease or obtain one from the directory."""
        ...


class ParentLease:
    """Mirror exact confirmations from the authenticated supervising agent over its pipe.

    This is not an independent authority. No refresh call extends the deadline. A
    resumed/expired process must be replaced; later confirmations cannot un-fence it.
    """

    def __init__(self, session_id: str, runner_id: str, epoch: int) -> None:
        """Start unarmed; startup arguments alone confer no lease."""
        self.session_id, self.runner_id, self.epoch = session_id, runner_id, epoch
        self.deadline_ns = 0

    def install(self, request: dict) -> None:
        """Validate identity and conservatively convert a directory wall-time deadline."""
        if (
            request.get("session_id") != self.session_id
            or request.get("runner_id") != self.runner_id
            or type(request.get("epoch")) is not int
            or not self.epoch <= request["epoch"] < 2**63
            or type(request.get("expires_at_unix_ns")) is not int
        ):
            raise ValueError("lease_identity_mismatch")
        monotonic_start = time.monotonic_ns()
        remaining = request["expires_at_unix_ns"] - time.time_ns()
        if not 0 < remaining <= 30_000_000_000:
            raise ValueError("invalid_lease_expiry")
        self.epoch = request["epoch"]
        self.deadline_ns = monotonic_start + remaining

    def refresh(self, session_id: str, runner_id: str) -> Lease:
        """Read the exact parent-confirmed deadline without renewing it."""
        if session_id != self.session_id or runner_id != self.runner_id:
            raise ValueError("lease_identity_mismatch")
        return Lease(self.session_id, self.runner_id, self.epoch, self.deadline_ns)
