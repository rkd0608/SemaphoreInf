"""ModelProfile loader — plan 02 section 10 spec (ADR-003), strict pydantic v2.

The YAML shape is validated EXACTLY as plan 02 section 10 declares:

```yaml
engine_capabilities:      # negotiated from the engine (never model-name branching)
  supports_multi_session: bool
  supports_session_resume: bool
  supports_playback_ack: bool
  supports_barge_in: bool
  chunk_period_ms: int    (> 0)
binding: sidecar | embedded          # ADR-006
persistence:              # OUR additions (what the upstream engine lacks)
  checkpointable: bool
  checkpoint_ms_p50: int  # all four cost knobs >= 0, each p50 <= its p95
  checkpoint_ms_p95: int
  restore_ms_p50: int
  restore_ms_p95: int
  max_state_bytes: int    (>= 0)
  safe_checkpoint_bounds: [streaming | turn_boundary | pause_only]
  state_schema_version: int  (>= 1)
  recompute_cost_ms: int     # cold-replay cost for resume-vs-cold compare
policy:
  pause_capable: bool       # LEAD_HIGH pause; false -> NOT packable (D8)
  memory_policies: [truncate, summarize, compress, offload, recompute]
economics:
  m_fixed_bytes: int        (>= 0)
  m_session_bytes_profile:
    p50: {bytes: int, context_len: int, fps: int, ...}   # named drivers,
    p95: {bytes: int, context_len: int, fps: int, ...}   # identical key sets
```

Strictness rules (ADR-003 "strict superset" + fail-fast doctrine, plan 06 sec 1.5):
- Unknown fields at any nesting level are errors, never treated as config-to-ignore.
- All declared fields are required; defaults would let an adapter silently under-declare.
- Session-identity fields (model_id, revision) are deliberately NOT part of the YAML: profile
  identity is external metadata passed by the caller (the ``model_profiles`` table keys on
  ``model_id``, plan 02 section 9). Decision code must never branch on names (ADR-013 wall 7);
  keeping identity out of the type makes that structurally about impossible, not merely reviewed.
"""

import json
from enum import StrEnum
from pathlib import Path
from typing import Self

import yaml
from pydantic import BaseModel, ConfigDict, Field, ValidationError, model_validator

__all__ = [
    "BindingMode",
    "CheckpointBoundary",
    "Economics",
    "EngineCapabilities",
    "MemoryPolicy",
    "ModelProfile",
    "PausePolicy",
    "PersistenceKnobs",
    "ProfileLoadError",
    "SessionBytesEstimate",
    "SessionBytesProfile",
    "load_profile",
    "load_profile_text",
]


class BindingMode(StrEnum):
    """Engine binding mode; sidecar is the ADR-006 default, embedded the documented exception."""

    SIDECAR = "sidecar"
    EMBEDDED = "embedded"


class CheckpointBoundary(StrEnum):
    """Where the adapter may legally checkpoint, per the persistence knobs ladder (02 sec 10)."""

    STREAMING = "streaming"
    TURN_BOUNDARY = "turn_boundary"
    PAUSE_ONLY = "pause_only"


class MemoryPolicy(StrEnum):
    """The state-size policy ladder steps (F16/CH-14); declared order is preference order."""

    TRUNCATE = "truncate"
    SUMMARIZE = "summarize"
    COMPRESS = "compress"
    OFFLOAD = "offload"
    RECOMPUTE = "recompute"


class _SpecModel(BaseModel):
    """Base for all profile models: strict, frozen, exact ints.

    ``strict=True`` keeps YAML coercion honest (no 1.0 -> True, no "40" -> 40) per the
    fail-fast doctrine; unknown fields raise instead of being ignored.
    """

    model_config = ConfigDict(extra="forbid", frozen=True, strict=True)


class EngineCapabilities(_SpecModel):
    """Engine-side capability flags — the ONLY per-engine surface negotiation may branch on."""

    supports_multi_session: bool
    supports_session_resume: bool
    supports_playback_ack: bool
    supports_barge_in: bool
    chunk_period_ms: int = Field(gt=0)


class PersistenceKnobs(_SpecModel):
    """Persistence knobs — our additions the upstream engine lacks (plan 02 section 10)."""

    checkpointable: bool
    checkpoint_ms_p50: int = Field(ge=0)
    checkpoint_ms_p95: int = Field(ge=0)
    restore_ms_p50: int = Field(ge=0)
    restore_ms_p95: int = Field(ge=0)
    max_state_bytes: int = Field(ge=0)
    safe_checkpoint_bounds: list[CheckpointBoundary] = Field(min_length=1)
    state_schema_version: int = Field(ge=1)
    recompute_cost_ms: int = Field(ge=0)

    @model_validator(mode="after")
    def _cost_halves_ordered(self) -> Self:
        """Require p50 <= p95 for both cost families (declared vs measured honesty for G7)."""
        if self.checkpoint_ms_p50 > self.checkpoint_ms_p95:
            raise ValueError("checkpoint_ms_p50 must be <= checkpoint_ms_p95")
        if self.restore_ms_p50 > self.restore_ms_p95:
            raise ValueError("restore_ms_p50 must be <= restore_ms_p95")
        return self


class PausePolicy(_SpecModel):
    """Backpressure policy (D8): pause_capable false means the model is NOT packable."""

    pause_capable: bool
    memory_policies: list[MemoryPolicy]


class SessionBytesEstimate(_SpecModel):
    """One point of the m_session curve: total bytes plus the declared driver values.

    Driver names are open by design ("context_len, fps, ..." in plan 02 section 10); values are
    integers. Both p50 and p95 must declare the identical driver key set so the pair stays
    comparable without per-key defaulting.
    """

    bytes: int = Field(ge=0)
    drivers: dict[str, int]

    @model_validator(mode="after")
    def _drivers_non_empty(self) -> Self:
        """Require at least one declared driver (the profile must explain its variance source)."""
        if not self.drivers:
            raise ValueError(
                "m_session_bytes_profile estimates need >=1 driver (context_len, fps, ...)"
            )
        return self


class SessionBytesProfile(_SpecModel):
    """p50/p95 pair of the session-bytes curve (D7: reservations are measured p95)."""

    p50: SessionBytesEstimate
    p95: SessionBytesEstimate

    @model_validator(mode="after")
    def _pair_ordered(self) -> Self:
        """Enforce monotone percentile ordering and an identical driver key set."""
        if self.p50.bytes > self.p95.bytes:
            raise ValueError("m_session_bytes_profile p50.bytes must be <= p95.bytes")
        if set(self.p50.drivers) != set(self.p95.drivers):
            raise ValueError("m_session_bytes_profile p50/p95 must declare the same drivers")
        return self


class Economics(_SpecModel):
    """Per-session economics inputs (plan 02 section 10): fixed + session bytes profile."""

    m_fixed_bytes: int = Field(ge=0)
    m_session_bytes_profile: SessionBytesProfile


class ModelProfile(_SpecModel):
    """The adapter contract (ADR-003): engine caps + binding + persistence + policy + economics."""

    engine_capabilities: EngineCapabilities
    binding: BindingMode
    persistence: PersistenceKnobs
    policy: PausePolicy
    economics: Economics


class ProfileLoadError(ValueError):
    """Raised when a profile document fails plan 02 section 10 validation (with the reason)."""


def load_profile_text(text: str, *, profile_id: str = "") -> ModelProfile:
    """Validate one YAML document against the plan 02 section 10 ModelProfile shape.

    Args:
        text: YAML source containing exactly the ModelProfile mapping.
        profile_id: External identity metadata (the ``model_profiles.model_id`` key); never part
            of the validated shape, carried only in error messages.

    Raises:
        ProfileLoadError: On YAML parse failure, non-mapping documents, unknown fields, or any
            shape violation. The message names the offending fields (unknown-field strictness).
    """
    try:
        document = yaml.safe_load(text)
    except yaml.YAMLError as exc:
        raise ProfileLoadError(f"{profile_id}: YAML parse error: {exc}") from exc
    if not isinstance(document, dict):
        raise ProfileLoadError(
            f"{profile_id}: profile document must be a mapping, got {type(document).__name__}"
        )
    try:
        return ModelProfile.model_validate_json(json.dumps(document))
    except ValidationError as exc:
        raise ProfileLoadError(f"{profile_id}: {exc}") from exc


def load_profile(path: str | Path, *, profile_id: str = "") -> ModelProfile:
    """Load and validate a ModelProfile YAML file. See :func:`load_profile_text`."""
    source = Path(path)
    key = profile_id or source.stem
    return load_profile_text(source.read_text(encoding="utf-8"), profile_id=key)
