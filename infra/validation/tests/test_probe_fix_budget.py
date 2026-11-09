"""Final continuation preserves historical failures, aggregate lifetime and single claim."""

import concurrent.futures
import io
import json
from pathlib import Path
from types import SimpleNamespace

import modal
import pytest

from infra.validation import checkpoint


@pytest.mark.parametrize("phase,limit", [("prepare", 210), ("gpu", 540)])
def test_outer_execution_leaves_time_for_container_cleanup(phase, limit):
    calls = []
    processes = iter(
        [
            SimpleNamespace(stdout=[], wait=lambda: 0),
            SimpleNamespace(
                stdout=io.StringIO(
                    json.dumps(
                        {
                            "run_id": "final",
                            "phase": phase,
                            "status": "pass",
                        }
                    )
                ),
                wait=lambda: 0,
            ),
        ]
    )

    def execute(*args, **kwargs):
        calls.append(kwargs)
        return next(processes)

    checkpoint.execute(
        SimpleNamespace(exec=execute), phase, "final", cpu_timeout_s=240, gpu_timeout_s=600
    )
    assert calls == [{"timeout": limit}, {"timeout": 15}]


@pytest.fixture
def continuation(tmp_path, monkeypatch):
    folder = checkpoint.ROOT / "docs/verification"
    proof = tmp_path / "proof.json"
    proof.write_bytes((folder / "probe-fix-lifetime-20261106.json").read_bytes())
    evidence = json.loads(proof.read_text())
    original_stat = Path.stat
    for item in evidence["allocations"]:
        (tmp_path / item["report"]).write_bytes((folder / item["report"]).read_bytes())

    def historical_stat(path, *args, **kwargs):
        for item in evidence["allocations"]:
            if path == tmp_path / item["report"]:
                return SimpleNamespace(st_birthtime=item["birthtime"], st_mtime=item["mtime"])
        return original_stat(path, *args, **kwargs)

    monkeypatch.setattr(Path, "stat", historical_stat)
    ledger = tmp_path / "ledger.json"
    ledger.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": checkpoint.PROBE_FIX_CEILING,
                "resume_resolution_authorization": {
                    "prior_reserved_usd": 51.643328,
                    "agent_imposed_additional_compute_cap_usd": 3.25,
                    "maximum_h100_allocations": 1,
                },
                "entries": [
                    {"id": "earlier-reservations", "reserved_usd": 51.693328, "gpu": False},
                    {
                        "id": checkpoint.PROBE_FIX_ORIGINAL,
                        "reserved_usd": 2.833333,
                        "gpu": True,
                        "gpu_continuation_claimed_by": "8374a491d95c4d21bb77bae559e65169",
                        "gpu_hardware_replacement_claimed_by": "0f1bb5307ac045d5aaa5f3d79d0a92ae",
                    },
                    *[
                        {
                            "id": identity,
                            "reserved_usd": 0.125,
                            "gpu": False,
                            "original_reservation_id": checkpoint.PROBE_FIX_ORIGINAL,
                            "sandbox_terminated": True,
                        }
                        for identity in (
                            "8374a491d95c4d21bb77bae559e65169",
                            "0f1bb5307ac045d5aaa5f3d79d0a92ae",
                        )
                    ],
                ],
            }
        )
    )
    previous = json.loads((folder / checkpoint.PROBE_FIX_ANCHORS[-1][0]).read_text())
    candidate = {
        key: previous[key]
        for key in ("manifest_sha256", "profile_sha256", "extension", "scenario", "gpu")
    }
    candidate["component_gate"] = {"status": "pass"}
    return ledger, proof, candidate


@pytest.mark.parametrize(
    "fault",
    [
        None,
        "source",
        "profile",
        "scenario",
        "gpu",
        "timestamp",
        "causal_order",
        "report_bytes",
        "budget",
        "ceiling",
        "envelope",
        "cleanup",
        "claim",
    ],
)
def test_final_claim_fails_closed_and_retains_all_envelopes(continuation, fault):
    ledger, proof, candidate = continuation
    state = json.loads(ledger.read_text())
    ceiling = checkpoint.PROBE_FIX_CEILING
    if fault in {"source", "profile", "scenario", "gpu"}:
        key = {"source": "manifest_sha256", "profile": "profile_sha256"}.get(fault, fault)
        candidate[key] = "changed"
    elif fault in {"timestamp", "causal_order"}:
        evidence = json.loads(proof.read_text())
        if fault == "timestamp":
            evidence["allocations"][1]["mtime"] += 1000
        else:
            evidence["initial_write_before_gpu_creation"] = False
        proof.write_text(json.dumps(evidence))
    elif fault == "report_bytes":
        with (proof.parent / checkpoint.PROBE_FIX_ANCHORS[-1][0]).open("a") as stream:
            stream.write(" ")
    elif fault == "budget":
        ceiling = 54.80
    elif fault == "ceiling":
        ceiling += 1
        state["approved_compute_allowance_usd"] += 1
    elif fault == "envelope":
        state["entries"][-3]["reserved_usd"] = 1
    elif fault == "cleanup":
        state["entries"][-1]["sandbox_terminated"] = False
    elif fault == "claim":
        state["entries"][-3]["probe_fix_claimed_by"] = "consumed"
    ledger.write_text(json.dumps(state))
    before = ledger.read_bytes()
    if fault:
        with pytest.raises(ValueError, match="probe_fix"):
            checkpoint.reserve_probe_fix(ledger, ceiling, proof, candidate)
        assert ledger.read_bytes() == before
    else:
        original, claim, _ = checkpoint.reserve_probe_fix(ledger, ceiling, proof, candidate)
        after = json.loads(ledger.read_text())
        assert original == checkpoint.PROBE_FIX_ORIGINAL
        assert after["entries"][-1]["id"] == claim
        assert after["entries"][-1]["reserved_usd"] == 0.10
        assert round(sum(entry["reserved_usd"] for entry in after["entries"]), 6) == 54.876661
        assert after["entries"][:-4] == state["entries"][:-3]
        retained = dict(after["entries"][-4])
        assert retained.pop("probe_fix_claimed_by") == claim
        assert retained == state["entries"][-3]
        assert after["entries"][-3:-1] == state["entries"][-2:]
        with pytest.raises(ValueError, match="probe_fix"):
            checkpoint.reserve_probe_fix(ledger, ceiling, proof, candidate)


def test_concurrent_claims_admit_only_one(continuation):
    ledger, proof, candidate = continuation

    def claim():
        try:
            checkpoint.reserve_probe_fix(ledger, checkpoint.PROBE_FIX_CEILING, proof, candidate)
            return True
        except ValueError:
            return False

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        assert sorted(pool.map(lambda unused: claim(), range(2))) == [False, True]


@pytest.mark.parametrize("cpu_pass", [False, True])
def test_launcher_enforces_cpu_first_deadlines_and_cleanup(continuation, monkeypatch, cpu_pass):
    ledger, proof, candidate = continuation
    calls = []
    terminated = []
    monkeypatch.setenv("MODAL_TOKEN_ID", "test")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *args: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *args, **kwargs: object())
    monkeypatch.setattr(modal.Volume, "from_name", lambda *args, **kwargs: object())
    image = SimpleNamespace(run_commands=lambda *args: object())
    monkeypatch.setattr(modal.Image, "from_registry", lambda *args: image)

    def create(*args, **kwargs):
        calls.append(kwargs)
        return SimpleNamespace(object_id="test", terminate=lambda **kwargs: terminated.append(True))

    def execute(sandbox, phase, run_id, **kwargs):
        assert kwargs == {"cpu_timeout_s": 240, "gpu_timeout_s": 600}
        return {"phase": phase, "status": "pass" if cpu_pass else "fail"}

    monkeypatch.setattr(modal.Sandbox, "create", create)
    monkeypatch.setattr(checkpoint, "upload", lambda *args: None)
    monkeypatch.setattr(checkpoint, "execute", execute)
    result = checkpoint.launch(
        b"",
        candidate,
        ledger,
        checkpoint.PROBE_FIX_CEILING,
        proof.parent / "final.json",
        probe_fix_lifetime_proof=proof,
    )
    assert [call["timeout"] for call in calls] == ([240, 600] if cpu_pass else [240])
    assert [call["gpu"] for call in calls] == ([None, "H100!"] if cpu_pass else [None])
    assert len(terminated) == len(calls)
    assert result["additional_compute_envelope_usd"] == 0.10
    assert result["no_retries"] is True
