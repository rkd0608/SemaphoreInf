"""Strict wire-history proofs and continuous-session soak evidence; no cloud access."""

import hashlib
import io
import math
import wave
from dataclasses import dataclass, field


def history_proof(item: dict, *, item_id: str, text: str, marks: list, heard_ms: int) -> dict:
    """Prove a stored transcript at an exact engine-declared boundary, never interpolate.

    This verifies the public stored item, not private model KV or acoustic word alignment.
    Missing alignment is unsupported evidence, not a passing approximate transcript.
    """
    result = {"pass": False, "scope": "stored_item_engine_declared_boundary", "heard_ms": heard_ms}
    if (
        item.get("id") != item_id
        or item.get("role") != "assistant"
        or item.get("status") not in {"completed", "cancelled"}
    ):
        return {**result, "reason": "wrong_or_nonterminal_item"}
    boundaries = {
        mark["text_chars"]
        for mark in marks
        if isinstance(mark, dict)
        and type(mark.get("text_chars")) is int
        and type(mark.get("audio_end_ms")) is int
        and mark["audio_end_ms"] == heard_ms
        and 0 <= mark["text_chars"] <= len(text)
    }
    if len(boundaries) != 1 or not text:
        return {**result, "reason": "exact_alignment_boundary_unavailable"}
    keep = boundaries.pop()
    if keep == len(text):
        return {**result, "reason": "no_unheard_text_suffix_exercised"}
    expected = text[:keep].rstrip()
    parts = item.get("content", [])
    if not isinstance(parts, list) or not parts:
        return {**result, "reason": "missing_content"}
    transcripts = []
    for part in parts:
        if not isinstance(part, dict):
            return {**result, "reason": "invalid_content_part"}
        if part.get("type") in {"audio", "output_audio"}:
            transcripts.append(part.get("transcript"))
        elif part.get("type") in {"text", "output_text"} and part.get("text") != expected:
            return {**result, "reason": "unheard_text_part"}
    if len(transcripts) != 1 or not isinstance(transcripts[0], str):
        return {**result, "reason": "ambiguous_audio_transcript"}
    actual = transcripts[0]
    return {
        **result,
        "pass": actual == expected,
        "reason": "verified" if actual == expected else "heard_prefix_mismatch",
        "expected_characters": len(expected),
        "actual_characters": len(actual),
        "unheard_suffix_characters": len(text) - keep,
        "expected_sha256": hashlib.sha256(expected.encode()).hexdigest(),
        "actual_sha256": hashlib.sha256(actual.encode()).hexdigest(),
        "model_kv_context_verified": False,
        "acoustic_word_alignment_verified": False,
    }


def percentile(values: list[int], fraction: float) -> int:
    """Nearest-rank percentile over measured integers, without mutating samples."""
    if not values or not 0 < fraction <= 1:
        raise ValueError("percentile requires samples and a fraction in (0, 1]")
    return sorted(values)[math.ceil(len(values) * fraction) - 1]


@dataclass
class SoakEvidence:
    """Track one engine session continuously; repeated fresh sessions cannot pass.

    Input must remain paced and output must recur throughout the run. Memory is a whole-device
    observation, never a per-session allocator reservation inside a preallocated engine pool.
    """

    session_id: str
    requested_s: float
    input_gap_limit_s: float = 2.5
    output_gap_limit_s: float = 90
    warmup_s: float = 300
    growth_limit_mib: int = 2048
    last_input_s: float = 0
    last_output_s: float = 0
    audio_chunks: int = 0
    input_chunks: int = 0
    memory: list[tuple[float, int]] = field(default_factory=list)
    host_memory: list[dict] = field(default_factory=list)
    errors: list[str] = field(default_factory=list)
    max_input_gap_s: float = 0
    max_output_gap_s: float = 0

    def __post_init__(self) -> None:
        """Require an actual session identity and a positive bounded workload duration."""
        if not self.session_id or self.requested_s <= 0:
            raise ValueError("soak requires an engine session identity and positive duration")

    def sample(self, elapsed: float, used_mib: int, host: dict | None = None) -> None:
        """Keep ordered GPU measurements; gaps and invalid counters cannot qualify a soak."""
        previous = self.memory[-1][0] if self.memory else 0
        if elapsed < previous or elapsed - previous > 10 or used_mib < 0:
            self.errors.append("invalid_or_missing_memory_samples")
        self.memory.append((elapsed, used_mib))
        if host is not None:
            self.host_memory.append({"elapsed_s": round(elapsed, 3), **host})
            used, limit = host.get("used_bytes"), host.get("limit_bytes")
            if (
                isinstance(used, int)
                and isinstance(limit, int)
                and limit > 0
                and used * 100 >= limit * 95
            ):
                self.errors.append("host_memory_near_limit")

    def input(self, elapsed: float, session_id: str) -> None:
        """Count one paced real-audio input; fail on identity changes or service gaps."""
        if session_id != self.session_id:
            self.errors.append("engine_session_changed")
        gap = elapsed - self.last_input_s
        self.max_input_gap_s = max(self.max_input_gap_s, gap)
        if gap < 0 or gap > self.input_gap_limit_s:
            self.errors.append("input_cadence_gap")
        self.last_input_s = elapsed
        self.input_chunks += 1

    def output(self, elapsed: float) -> None:
        """Require recurring generated audio, not an idle open socket."""
        self.max_output_gap_s = max(self.max_output_gap_s, elapsed - self.last_output_s)
        self.last_output_s = elapsed
        self.audio_chunks += 1

    def check(self, elapsed: float) -> bool:
        """Stop early on idle workload or unacceptable memory growth after warmup."""
        if elapsed - self.last_input_s > self.input_gap_limit_s:
            self.errors.append("input_cadence_gap")
        if elapsed - self.last_output_s > self.output_gap_limit_s:
            self.errors.append("no_recurring_audio")
        warm = [used for at, used in self.memory if at >= self.warmup_s]
        if warm and max(warm) - min(warm[:12]) > self.growth_limit_mib:
            self.errors.append("post_warmup_gpu_memory_growth")
        return not self.errors

    def report(self, elapsed: float) -> dict:
        """Return measured evidence while retaining unsupported qualification gates."""
        self.check(elapsed)
        self.max_input_gap_s = max(self.max_input_gap_s, elapsed - self.last_input_s)
        self.max_output_gap_s = max(self.max_output_gap_s, elapsed - self.last_output_s)
        used = [value for _, value in self.memory]
        enough_samples = len(self.memory) >= max(1, int(self.requested_s // 10))
        return {
            "pass": elapsed >= self.requested_s
            and not self.errors
            and self.input_chunks > 0
            and self.audio_chunks > 0
            and enough_samples,
            "engine_session_id": self.session_id,
            "elapsed_s": round(elapsed, 3),
            "requested_s": self.requested_s,
            "input_chunks": self.input_chunks,
            "audio_chunks": self.audio_chunks,
            "max_input_gap_s": round(self.max_input_gap_s, 3),
            "max_output_gap_s": round(self.max_output_gap_s, 3),
            "errors": sorted(set(self.errors)),
            "memory_samples": [
                {"elapsed_s": round(at, 3), "used_mib": value} for at, value in self.memory
            ],
            "memory_sample_coverage_sufficient": enough_samples,
            "observed_device_used_bytes_p50": percentile(used, 0.5) * 1024**2 if used else None,
            "observed_device_used_bytes_p95": percentile(used, 0.95) * 1024**2 if used else None,
            "observed_device_used_bytes_max": max(used) * 1024**2 if used else None,
            "host_memory_samples": self.host_memory,
            "host_memory_peak_bytes": max(
                (sample["used_bytes"] for sample in self.host_memory), default=None
            ),
            "measurement_scope": "whole_device_single_session_including_engine_preallocation",
            "per_session_allocator_reservation_verified": False,
            "packable": False,
        }


def observation_profile(report: dict) -> dict:
    """Describe measured deployment memory without fabricating an admission ModelProfile."""
    soak = report.get("soak", {})
    names = (
        "observed_device_used_bytes_p50",
        "observed_device_used_bytes_p95",
        "observed_device_used_bytes_max",
    )
    return {
        "schema_version": 1,
        "pins": report["pins"],
        "hardware": report.get("hardware", []),
        "measurement_scope": "whole_device_single_session_including_engine_preallocation",
        "memory": {name: soak.get(name) for name in names},
        "continuous_session_soak_passed": soak.get("pass", False),
        "stored_item_history_passed": report.get("history_gate", {}).get("pass", False),
        "admission_eligible": False,
        "packable": False,
        "per_session_p95_reservation_bytes": None,
        "checkpoint_restore_cost_ms": None,
        "lossless_pause_verified": False,
        "missing_contracts": [
            "per_session_allocator_measurement",
            "full_session_export_import",
            "reversible_generation_pause",
            "model_kv_heard_context_verification",
        ],
    }


def decode_stimulus(encoded: bytes, expected_sha256: str) -> tuple[bytes, dict]:
    """Verify the upstream response-required PCM16 fixture and pad its final second intact."""
    actual = hashlib.sha256(encoded).hexdigest()
    if actual != expected_sha256:
        raise ValueError("response-required fixture SHA256 mismatch")
    with wave.open(io.BytesIO(encoded)) as source:
        if (
            source.getframerate(),
            source.getnchannels(),
            source.getsampwidth(),
            source.getcomptype(),
        ) != (16000, 1, 2, "NONE"):
            raise ValueError("fixture must be mono 16kHz PCM16")
        pcm = source.readframes(source.getnframes())
    if not 32000 <= len(pcm) <= 10 * 32000:
        raise ValueError("fixture must contain 1-10 seconds of speech")
    original_bytes = len(pcm)
    pcm += bytes(-len(pcm) % 32000)
    return pcm, {
        "wave_sha256": actual,
        "pcm_sha256": hashlib.sha256(pcm).hexdigest(),
        "sample_rate_hz": 16000,
        "bytes": len(pcm),
        "unpadded_bytes": original_bytes,
    }
