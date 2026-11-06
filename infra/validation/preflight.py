"""Offline qualification readiness; cannot allocate compute or promote fake evidence."""

import argparse
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def readiness(pins: dict, audit: dict) -> dict:
    """Separate a baseline experiment from full Wave-2 qualification capability."""
    pin_keys = (
        "engine_image",
        "engine_commit",
        "engine_contract_version",
        "model",
        "model_revision",
    )
    matching = all(
        pins.get(key) and audit.get("pins", {}).get(key) == pins[key] for key in pin_keys
    )
    missing = []
    if not matching:
        missing.append("capability_audit_missing_or_pins_changed")
    baseline_missing = list(missing)
    if audit.get("native_resource_release", {}).get("status") != "implemented_and_contract_tested":
        baseline_missing.append("explicit_native_resource_release_contract")
        missing.append("explicit_native_resource_release_contract")
    for name in ("checkpoint_export_import", "reversible_pause"):
        if audit.get(name, {}).get("status") != "implemented_and_contract_tested":
            missing.append(name)
    # Existing probe implements public-history + soak only. Until actual state hooks
    # and their real-engine probes exist, metadata flags cannot unlock a seal run.
    missing.extend(
        [
            "complete_state_inventory_and_quiesce_probe",
            "real_engine_restore_continuation_and_fault_probes",
            "private_heard_context_probe",
            "per_session_allocator_profile_probe",
            "integrated_real_engine_control_plane_gpu_probe",
            "native_slot_reuse_probe",
        ]
    )
    return {
        "schema_version": 1,
        "pins": pins,
        "audit_pins_match": matching,
        "cloud_contacted": False,
        "compute_reserved_usd": 0,
        "full_wave2_run_allowed": not missing,
        "full_wave2_sealed": False,
        "blockers": missing,
        "baseline_run_allowed": not baseline_missing,
        "baseline_blockers": baseline_missing,
        # Hardware results are outcomes of qualification, not prerequisites to
        # executing it. Keep these separate to avoid a circular GPU-run gate.
        "pending_gpu_evidence": [
            "continuous_hour_through_integrated_stack",
            "real_state_continuation_and_restore",
            "private_heard_context",
            "session_allocator_profiles",
            "native_release_and_slot_reuse",
            "native_journal_consumption_under_load",
        ],
        "native_event_receipts": (
            "dedicated authenticated RPC and ordered native ACK; locally tested"
        ),
        "baseline_scope": "public stored history and continuous single-session soak only",
        "baseline_requires_new_budget_approval": True,
        "baseline_closes_full_wave2": False,
        "native_stop_implementation": (
            "requires explicit resources_released=true; experimental patch locally tested, "
            "not present in current image"
        ),
        "local_protocol_or_fake_tests_are_gpu_evidence": False,
    }


def current_readiness() -> dict:
    """Load the exact repository pins and reviewed capability audit without cloud access."""
    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())
    try:
        audit = json.loads(
            (ROOT / "docs/verification/gpu-engine-capability-audit.json").read_text()
        )
    except (OSError, ValueError):
        audit = {}
    return readiness(pins, audit)


def main() -> None:
    """Print one readiness report; --require-seal-ready exits nonzero on blockers."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--require-seal-ready", action="store_true")
    args = parser.parse_args()
    report = current_readiness()
    print(json.dumps(report, indent=2))
    if args.require_seal_ready and not report["full_wave2_run_allowed"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
