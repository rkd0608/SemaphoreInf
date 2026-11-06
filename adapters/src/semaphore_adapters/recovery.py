"""Choose recovery from declared costs without silently cold-starting a lost session."""

from .model_profile import ModelProfile


def recovery_method(profile: ModelProfile, *, engine_intact: bool, snapshot_valid: bool) -> str:
    """Prefer resident rebind, otherwise the cheaper supported explicit recovery path."""
    if engine_intact and profile.engine_capabilities.supports_session_resume:
        return "rebind"
    if snapshot_valid and profile.persistence.checkpointable:
        if profile.persistence.restore_ms_p95 <= profile.persistence.recompute_cost_ms:
            return "restore"
        if any(p.value == "recompute" for p in profile.policy.memory_policies):
            return "degraded_from_replay"
        return "restore"
    return "state_unrecoverable"
