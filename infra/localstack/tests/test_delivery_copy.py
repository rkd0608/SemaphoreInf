"""Fresh allocation identity and retained copy identity are independent requirements."""

import copy
import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import delivery_copy as dc
import target as caps
import workloads


def plan():
    return {
        "plan28_copy_reuse": {"placement": "nebius-cpu", "lifecycle_timeout_s": 600},
        "max_wall_clock_s": 1800,
        "inputs": {"nebius": {}, "capacity": {}},
    }


@pytest.mark.parametrize("failure", [None, "allocation", "copy", "release", "usage", "image"])
def test_two_workers_must_reuse_exact_copy_after_confirmed_release(tmp_path, monkeypatch, failure):
    monkeypatch.setattr(dc, "validate_controls", lambda _: plan()["plan28_copy_reuse"])
    digest = "sha256:" + "a" * 64
    copied = {
        "placement": "nebius-cpu",
        "revision_id": "rev",
        "artifact_sha256": "artifact",
        "object_ref": "versioned-object",
        "copied_at": "2026-12-10T00:00:00Z",
        "image_digest": digest,
    }
    (tmp_path / "websocket-spec.json").write_text(
        json.dumps(
            {
                "gpu": {"count": 0},
                "artifacts": {
                    "mount_path": "/semaphore/artifacts",
                    "files": [{"path": "weights", "size": 1, "sha256": digest}],
                },
            }
        )
    )
    phase = {"n": 0}
    events, usage, outcome = (
        [],
        [],
        {"steps": {"deploy": {"revision": "rev", "artifact_id": "artifact"}}},
    )

    def allocations():
        aid = "old" if phase["n"] == 0 or failure == "allocation" else "new"
        return [
            {
                "app": "app",
                "allocation_id": aid,
                "placement": "nebius-cpu",
                "state": "running",
                "running_image": "wrong" if failure == "image" else digest,
            }
        ]

    def get_copy(_):
        value = copy.deepcopy(copied)
        if phase["n"] and failure == "copy":
            value["copied_at"] = "new-copy"
        return {"placement": "nebius-cpu", "copy": value}

    def reply(run, label, started):
        events.append(label)
        usage.append(
            {
                "session_id": label,
                "app_id": "inc",
                "revision_id": "wrong" if failure == "usage" else "rev",
            }
        )
        return {"session_id": label}

    def release():
        events.append("release")
        outcome["release"] = {"last_status": {"verified": failure != "release"}}

    def api(*args):
        assert events[-1] == "release"
        events.append("resume")
        phase["n"] = 1

    monkeypatch.setattr(workloads, "first_prepared_reply", reply)
    run = SimpleNamespace(
        app="app",
        org="org",
        outcome=outcome,
        stack=SimpleNamespace(
            runner=SimpleNamespace(plan={}),
            copy_placement="nebius-cpu",
            faults={caps.PLACEMENTS, caps.PLACEMENT_COPIES},
            assets=tmp_path,
            placements={"nebius-cpu": {"provider": "nebius"}},
            seconds_left=lambda: 1800,
            allocations=allocations,
            placement_copy_of=get_copy,
            api=api,
        ),
        deploy=lambda **_: None,
        begin=lambda: None,
        checkpoint=lambda: None,
        release=release,
        wait_slots=lambda *a, **k: None,
        status=lambda: {
            "app_id": "inc",
            "active_revision_id": "rev",
            "resolved_image": {"reference": "repo@" + digest},
        },
        end=lambda: outcome.update(usage={"sessions": usage}),
    )
    if failure:
        with pytest.raises(ValueError):
            dc.run_copy_reuse(run)
        assert outcome["steps"]["copy_reuse"].get("verified") is not True
    else:
        dc.run_copy_reuse(run)
        assert events == ["copy-0", "release", "resume", "copy-1"]
        assert outcome["steps"]["copy_reuse"]["verified"] is True


def test_cpu_controls_refuse_gpu_only_m0_and_missing_bounds():
    p = plan()
    p["inputs"]["nebius"] = {"gpu": {"type": "H100"}}
    with pytest.raises(ValueError, match="CPU copy placement"):
        dc.validate_controls(p)
    p.pop("plan28_copy_reuse")
    with pytest.raises(ValueError, match="frozen"):
        dc.validate_controls(p)


def test_valid_cpu_controls_and_budget_refusals():
    p = plan()
    p["inputs"]["nebius"] = {"cap": 1}
    assert dc.validate_controls(p)["placement"] == "nebius-cpu"
    p["max_wall_clock_s"] = 1000
    with pytest.raises(ValueError, match="two lifecycle"):
        dc.validate_controls(p)
    p["max_wall_clock_s"] = 1800
    p["plan28_copy_reuse"]["lifecycle_timeout_s"] = True
    with pytest.raises(ValueError, match="300 to 900"):
        dc.validate_controls(p)
