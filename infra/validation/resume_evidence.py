"""Observable resident-continuation evidence; no checkpoint or universal correctness claims."""

import base64


class SimulatedPlayback:
    """Explicit test consumer; delivery ACKs alone never advance its heard frontier."""

    def __init__(self) -> None:
        """Track only current-turn engine-declared audio durations and confirmed playback."""
        self.sent: dict[str, int] = {}
        self.confirmed: dict[str, int] = {}
        self.nonzero_audio = False

    async def consume(self, sidecar, response_id: str, payload: dict) -> int:
        """Validate PCM16 bytes, then explicitly simulate consumption without truncation."""
        raw = base64.b64decode(payload.get("delta", ""), validate=True)
        duration = payload.get("metadata", {}).get("audio_duration_ms")
        if (
            not raw
            or len(raw) % 2
            or type(duration) is not int
            or duration <= 0
            or duration < self.sent.get(response_id, 0)
        ):
            raise RuntimeError("checkpoint_invalid_fresh_audio_or_duration")
        await sidecar.acknowledge_playback(
            response_id=response_id, played_ms=duration, truncate=False
        )
        self.sent[response_id] = duration
        self.nonzero_audio |= any(raw)
        return len(raw)

    def observe(self, payload: dict) -> None:
        """Accept only confirmations within the test consumer's explicitly sent frontier."""
        payload = payload.get("event", payload)
        if not isinstance(payload, dict):
            raise RuntimeError("checkpoint_playback_confirmation_schema")
        identity = payload.get("response_id") or payload.get("item_id", "").removeprefix("item_")
        if identity not in self.sent:
            return
        played, committed = payload.get("played_ms"), payload.get("committed_ms")
        if (
            payload.get("truncate") is True
            or type(played) is not int
            or type(committed) is not int
            or played != committed
            or not 0 <= committed <= self.sent[identity]
        ):
            raise RuntimeError("checkpoint_playback_confirmation_mismatch")
        self.confirmed[identity] = max(self.confirmed.get(identity, 0), committed)

    def complete(self, identities: set[str]) -> bool:
        """Require confirmation of every fresh response's explicitly consumed audio."""
        return (
            bool(identities)
            and self.nonzero_audio
            and all(
                self.sent.get(identity, 0) > 0
                and self.confirmed.get(identity, 0) >= self.sent[identity]
                for identity in identities
            )
        )


def require_native_advance(before: dict, after: dict, session_id: str) -> dict:
    """Require live input/output advancement in the same native session, lease and turn epoch."""
    first, last = [
        (reply.get("barrier") or {}).get("validation_live_progress", {})
        for reply in (before, after)
    ]
    if (
        any(reply.get("ok") is not True for reply in (before, after))
        or any(
            p.get("status") != "observed"
            or p.get("phase") != "running"
            or p.get("session_id") != session_id
            for p in (first, last)
        )
        or type(first.get("native_lease_generation")) is not int
        or first["native_lease_generation"] <= 0
        or last.get("native_lease_generation") != first["native_lease_generation"]
    ):
        raise RuntimeError("checkpoint_live_session_identity_unconfirmed")
    previous, current = first.get("frontier", {}), last.get("frontier", {})
    names = ("input_seq", "input_turn_seq", "turn_epoch", "accepted_model_output_seq")
    if (
        any(type(frontier.get(k)) is not int for frontier in (previous, current) for k in names)
        or current["turn_epoch"] != previous["turn_epoch"]
        # input_turn_seq is per turn and legitimately resets. Only input_seq
        # and accepted_model_output_seq are monotonic within this fixed epoch.
        or current["input_turn_seq"] < 1
        or any(current[k] <= previous[k] for k in ("input_seq", "accepted_model_output_seq"))
    ):
        raise RuntimeError("checkpoint_live_input_output_did_not_advance")
    return {
        "status": "pass",
        "before": previous,
        "after": current,
        "scope": "live_frontend_progress_plus_separately_verified_new_completed_audio",
    }
