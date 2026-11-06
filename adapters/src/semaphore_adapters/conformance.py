"""Executable G1-G7 local conformance; GPU evidence is explicitly a separate result."""

import argparse
import json
import tempfile
import time
from pathlib import Path

from .adapter import DuplexSessionAdapter
from .checkpoint import CrashDuringWriteStore, RestoreFailure, verify_and_restore
from .fake_engine import FakeEngine
from .file_store import FileSnapshotStore
from .memory import MemoryLadderSeam, run_ladder
from .model_profile import load_profile
from .name_branching_guard import scan_module
from .negotiation import negotiate
from .recovery import recovery_method
from .vocabulary import dupe_check


def exercise(group: str, profile_path: Path) -> None:
    """Run meaningful invariant checks over the fake plant; never label it a GPU proof."""
    profile = load_profile(profile_path)
    engine = FakeEngine(profile.engine_capabilities)
    adapter = DuplexSessionAdapter("conformance", profile, engine)
    if group == "G1":
        dupe_check()
        assert not scan_module(Path(__file__).parent)
        assert negotiate(profile).resume_legal.enabled
        assert adapter.drain()[0].kind == "session.created"
    elif group == "G2":
        with tempfile.TemporaryDirectory() as directory:
            store = FileSnapshotStore(directory)
            adapter.send("input_audio_buffer.append", b"state-before-snapshot")
            adapter.checkpoint(store, 1)
            before = engine.session_state_bytes(adapter.session_id)
            engine.grow_state(adapter.session_id, 50)
            adapter.restore(store)
            assert engine.session_state_bytes(adapter.session_id) == before
        store = CrashDuringWriteStore()
        adapter.state_epoch = 0
        adapter.checkpoint(store, 1)
        store.arm_crash_after_blob()
        try:
            adapter.checkpoint(store, 2)
        except OSError:
            pass
        else:
            raise AssertionError("crash injection did not fire")
        assert len(store.manifests(adapter.session_id)) == 1
    elif group == "G3":
        engine.withdraw_lease(adapter.session_id)
        assert adapter.drain() == [] and adapter.fenced
        try:
            adapter.send("input_audio_buffer.append", b"zombie")
        except RuntimeError:
            pass
        else:
            raise AssertionError("fenced adapter emitted")
    elif group == "G4":
        with tempfile.TemporaryDirectory() as directory:
            store = FileSnapshotStore(directory)
            adapter.checkpoint(store, 1)
            engine.grow_state(adapter.session_id, 50)
            adapter.checkpoint(store, 2)
            (Path(directory) / store.manifests(adapter.session_id)[-1].blob_ref).write_bytes(b"bad")
            restored = verify_and_restore(store, adapter.session_id, declared_schema_version=1)
            assert restored.manifest.source_seq == 1
            try:
                verify_and_restore(store, adapter.session_id, declared_schema_version=2)
            except RestoreFailure as exc:
                assert exc.proto_reason == "STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED"
            else:
                raise AssertionError("schema mismatch accepted")
    elif group == "G5":
        assert adapter.on_media_lead(600_000_000) == "lead_high"
        assert not engine.sessions[adapter.session_id].generating
        assert adapter.on_media_lead(300_000_000) == "lead_high"
        assert adapter.on_media_lead(100_000_000) == "nominal"
    elif group == "G6":
        seam = MemoryLadderSeam(
            on_truncate=lambda n: n // 2,
            on_summarize=lambda n: n // 2,
            on_compress=lambda n: n // 2,
            on_offload=lambda n: n // 2,
            on_recompute=lambda n: 0,
        )
        result = run_ladder(profile, seam, resident_bytes=profile.persistence.max_state_bytes + 1)
        assert result.resident_bytes <= profile.persistence.max_state_bytes
    elif group == "G7":
        assert recovery_method(profile, engine_intact=True, snapshot_valid=False) == "rebind"
        assert recovery_method(profile, engine_intact=False, snapshot_valid=True) == "restore"
        assert (
            recovery_method(profile, engine_intact=False, snapshot_valid=False)
            == "state_unrecoverable"
        )
    else:
        raise ValueError(group)


MAPPING = {
    "G1": (["I3"], []),
    "G2": (["I5"], ["CH-30"]),
    "G3": (["I1", "I4"], ["CH-07"]),
    "G4": (["I5"], ["CH-12"]),
    "G5": (["I6"], ["CH-15"]),
    "G6": ([], ["CH-14"]),
    "G7": ([], ["CH-13"]),
}


def main() -> None:
    """Emit stable JSON-lines evidence; --require-gpu fails on missing hardware evidence."""
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--profile", type=Path, default=Path(__file__).parents[2] / "profiles/fake_duplex.yaml"
    )
    parser.add_argument("--require-gpu", action="store_true")
    args = parser.parse_args()
    failed = False
    for group, (invariants, chaos) in MAPPING.items():
        start = time.perf_counter()
        status, detail = "pass", "deterministic fake engine; no model qualification"
        try:
            exercise(group, args.profile)
        except Exception as exc:
            status, detail, failed = "fail", str(exc), True
        result = {
            "group": group,
            "variant": "no_gpu",
            "profile": args.profile.stem,
            "status": status,
            "checks": [{"id": f"{group}.local", "status": status, "detail": detail}],
            "invariants": invariants,
            "chaos": chaos,
            "gpu_required": False,
            "duration_ms": round((time.perf_counter() - start) * 1000, 3),
        }
        print(json.dumps(result))
        print(
            json.dumps(
                {
                    **result,
                    "variant": "gpu",
                    "status": "skipped",
                    "gpu_required": True,
                    "duration_ms": 0,
                    "checks": [
                        {
                            "id": f"{group}.gpu",
                            "status": "skipped",
                            "detail": "missing pinned engine deployment, GPU host and "
                            "measured state/latency fixtures; see adapters/GPU.md",
                        }
                    ],
                }
            )
        )
    raise SystemExit(1 if failed or args.require_gpu else 0)


if __name__ == "__main__":
    main()
