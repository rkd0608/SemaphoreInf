"""Track emitted output and a contiguous heard prefix, including reordered acknowledgments."""

from dataclasses import asdict, dataclass


@dataclass(frozen=True, slots=True)
class EmittedChunk:
    """An output interval stamped by the gateway."""

    chunk_index: int
    start_seq: int
    end_seq: int
    emitted_clock_ns: int
    byte_length: int


@dataclass(frozen=True, slots=True)
class CommittedRange:
    """Heard prefix and the first output sequence cancelled during recovery."""

    start_seq: int
    end_seq: int
    played_through_clock_ns: int
    cancelled_from_seq: int = 0


class PlaybackLedger:
    """Merge only acknowledgments for actual emitted content; retain reordered evidence."""

    def __init__(self, session_id: str) -> None:
        """Create an empty output ledger."""
        self.session_id = session_id
        self._chunks: list[EmittedChunk] = []
        self._acks: list[tuple[int, int, int]] = []
        self._committed = 0
        self._prefix_start_seq = 0
        self._clock = 0
        self.ack_dedupes = 0
        self.cancelled_remainder_seq = 0

    def record_emission(
        self,
        *,
        chunk_index: int,
        start_seq: int,
        end_seq: int,
        emitted_clock_ns: int,
        byte_length: int,
    ) -> EmittedChunk:
        """Record an ordered, nonoverlapping output chunk."""
        if start_seq < 1 or end_seq < start_seq or byte_length < 0 or emitted_clock_ns < 0:
            raise ValueError("invalid emitted chunk")
        if self._chunks and (
            start_seq <= self._chunks[-1].end_seq
            or emitted_clock_ns < self._chunks[-1].emitted_clock_ns
        ):
            raise ValueError("output sequence and clock must advance")
        chunk = EmittedChunk(chunk_index, start_seq, end_seq, emitted_clock_ns, byte_length)
        if not self._prefix_start_seq:
            self._prefix_start_seq = start_seq
        self._chunks.append(chunk)
        return chunk

    def merge_ack(self, *, start_seq: int, end_seq: int, played_through_clock_ns: int) -> None:
        """Keep out-of-order acks until earlier emitted chunks have also been heard."""
        if played_through_clock_ns < 0:
            raise ValueError("invalid_ack_clock")
        if 0 < start_seq <= end_seq <= self.frontier_end_seq:
            self.ack_dedupes += 1
            return
        if not self._chunks or start_seq < self._chunks[0].start_seq or end_seq < start_seq:
            raise ValueError("ack does not name emitted output")
        selected = [c for c in self._chunks if c.start_seq >= start_seq and c.end_seq <= end_seq]
        if (
            not selected
            or selected[0].start_seq != start_seq
            or selected[-1].end_seq != end_seq
            or played_through_clock_ns < selected[-1].emitted_clock_ns
        ):
            raise ValueError("ack outside emitted output or before its emission")
        ack = (start_seq, end_seq, played_through_clock_ns)
        if ack in self._acks or end_seq <= self.frontier_end_seq:
            self.ack_dedupes += 1
            return
        self._acks.append(ack)
        while self._committed < len(self._chunks):
            chunk = self._chunks[self._committed]
            covering = [a for a in self._acks if a[0] <= chunk.start_seq and a[1] >= chunk.end_seq]
            if not covering:
                break
            self._clock = max(self._clock, max(a[2] for a in covering))
            self._committed += 1

    def committed_range(self) -> CommittedRange:
        """Return the heard prefix and the next unheard output sequence."""
        return CommittedRange(
            self._prefix_start_seq if self._committed else 0,
            self.frontier_end_seq,
            self._clock,
            self._chunks[self._committed].start_seq if self._committed < len(self._chunks) else 0,
        )

    def mark_remainder_cancelled(self) -> int:
        """Discard unheard output from the ledger after the engine cancels it."""
        self.cancelled_remainder_seq = self.committed_range().cancelled_from_seq
        self._chunks = self._chunks[: self._committed]
        if not self._chunks:
            self._prefix_start_seq = 0
        self._acks = [a for a in self._acks if a[1] <= self.frontier_end_seq]
        return self.cancelled_remainder_seq

    @property
    def emitted_chunks(self) -> tuple[EmittedChunk, ...]:
        """Return an immutable view of emitted chunks."""
        return tuple(self._chunks)

    @property
    def frontier_end_seq(self) -> int:
        """Last sequence belonging to the heard prefix."""
        return self._chunks[self._committed - 1].end_seq if self._committed else 0

    def export_state(self) -> dict:
        """Persist output/ack evidence together with the engine snapshot."""
        return {
            "chunks": [asdict(c) for c in self._chunks],
            "acks": self._acks,
            "prefix_start_seq": self._prefix_start_seq,
        }

    def compact(self) -> None:
        """Retain one heard anchor plus unacknowledged chunks, preserving prefix evidence."""
        if self._committed < 2:
            return
        anchor = self._chunks[self._committed - 1]
        self._chunks = self._chunks[self._committed - 1 :]
        self._committed = 1
        self._acks = [(anchor.start_seq, anchor.end_seq, self._clock)] + [
            a for a in self._acks if a[1] > anchor.end_seq
        ]

    @classmethod
    def from_state(cls, session_id: str, state: dict) -> "PlaybackLedger":
        """Revalidate restored evidence through the same emission and ack checks."""
        ledger = cls(session_id)
        for chunk in state["chunks"]:
            ledger.record_emission(**chunk)
        for start, end, clock in state["acks"]:
            ledger.merge_ack(start_seq=start, end_seq=end, played_through_clock_ns=clock)
        prefix = state.get("prefix_start_seq", ledger._prefix_start_seq)
        if (
            type(prefix) is not int
            or prefix < 0
            or (ledger._chunks and not 0 < prefix <= ledger._chunks[0].start_seq)
            or (not ledger._chunks and prefix != 0)
        ):
            raise ValueError("invalid_playback_prefix")
        ledger._prefix_start_seq = prefix
        return ledger
