"""The bake handles asynchronous completion and reconciles even unrecorded creates."""

import pytest
from nebius_gpu_bake import cleanup, inventory, wait_state
from staging_nebius import NebiusNotFound


def test_wait_state_polls_creating_then_ready_and_preserves_terminal_failure():
    rows = iter([{"status": {"state": "CREATING"}}, {"status": {"state": "READY"}}])
    sleeps = []
    assert (
        wait_state(lambda: next(rows), "READY", 10, clock=lambda: 0, sleep=sleeps.append)["status"][
            "state"
        ]
        == "READY"
    )
    assert sleeps == [3]
    with pytest.raises(RuntimeError, match="FAILED"):
        wait_state(lambda: {"status": {"state": "FAILED"}}, "READY", 10, clock=lambda: 0)
    with pytest.raises(TimeoutError):
        wait_state(
            lambda: pytest.fail("must not read after deadline"), "READY", 10, clock=lambda: 10
        )


class FakeCloud:
    """Provider listings retain foreign resources and expose the ambiguous create by label."""

    def __init__(self, *, deny_delete=False):
        self.calls = []
        self.deny_delete = deny_delete
        self.rows = {
            kind: [
                {"metadata": {"id": kind + "-owned", "labels": {"run": "r7img-test"}}},
                {"metadata": {"id": kind + "-foreign", "labels": {"run": "unrelated"}}},
            ]
            for kind in ("instance", "disk", "image", "security-group")
        }

    def __call__(self, *args):
        self.calls.append(args)
        _, kind, action, *_ = args
        if kind == "security-rule":
            if action == "list":
                assert "--all" in args
                group = args[args.index("--parent-id") + 1]
                if not any(r["metadata"]["id"] == group for r in self.rows["security-group"]):
                    raise NebiusNotFound(group)
                return {"items": []}
        if action == "list":
            assert "--all" in args
            return {"items": list(self.rows[kind])}
        if action == "delete":
            identity = args[args.index("--id") + 1]
            if self.deny_delete:
                raise RuntimeError("delete denied")
            self.rows[kind] = [r for r in self.rows[kind] if r["metadata"]["id"] != identity]
            return {}
        raise AssertionError(args)


def test_cleanup_finds_ambiguous_creates_by_label_and_keeps_only_the_qualified_image():
    cloud = FakeCloud()
    result = cleanup(
        cloud, {"project": "project", "run_id": "r7img-test"}, keep_image="image-owned"
    )
    assert result["verified_empty"]
    deleted = [a[a.index("--id") + 1] for a in cloud.calls if a[2] == "delete"]
    assert set(deleted) == {"instance-owned", "disk-owned", "security-group-owned"}
    assert all(
        any(r["metadata"]["id"].endswith("foreign") for r in rows) for rows in cloud.rows.values()
    )


def test_cleanup_failure_never_becomes_verified_even_if_a_later_read_succeeds():
    result = cleanup(FakeCloud(deny_delete=True), {"project": "project", "run_id": "r7img-test"})
    assert not result["verified_empty"]
    assert result["errors"] and result["remaining"]["instance"] == ["instance-owned"]
    with pytest.raises(RuntimeError, match="unconsumed page"):
        inventory(
            lambda *args: {"items": [], "next_page_token": "more"}, "project", "run", "instance"
        )


# Plan-23 Phase 2: the bake may pre-pull the pinned fixture runtime images so a worker's
# startup pull finds every layer already present (the mirror carries the same manifest digest).
import json  # noqa: E402

from nebius_gpu_bake import (  # noqa: E402
    PREPULL_DISK_GIB,
    bake_disk_gib,
    prepull_images,
    prepulled_record,
    provision_command,
    provision_timeout_s,
)

MODELS = {
    "speaches": {"image": "ghcr.io/speaches-ai/speaches@sha256:" + "a" * 64},
    "http_llm": {"image": "docker.io/vllm/vllm-openai@sha256:" + "b" * 64},
}
LLM = MODELS["http_llm"]["image"]
STT = MODELS["speaches"]["image"]


def test_prepull_is_optional_and_keeps_the_original_disk():
    assert prepull_images({}, MODELS) == []
    assert bake_disk_gib([]) == 60
    assert bake_disk_gib([LLM]) == PREPULL_DISK_GIB > 60


@pytest.mark.parametrize(
    "images",
    [
        ["docker.io/vllm/vllm-openai:latest"],
        ["docker.io/vllm/vllm-openai@sha256:" + "c" * 64],
        [LLM, LLM],
        [LLM + "; rm -rf /"],
        "docker.io/vllm/vllm-openai@sha256:" + "b" * 64,
        [LLM, STT, LLM.replace("b", "d"), STT.replace("a", "e"), LLM.replace("b", "f")],
    ],
)
def test_prepull_refuses_unpinned_foreign_duplicate_or_unsafe_refs(images):
    with pytest.raises(ValueError, match="prepull"):
        prepull_images({"prepull_images": images}, MODELS)


def test_prepull_accepts_pinned_fixture_images_in_plan_order():
    assert prepull_images({"prepull_images": [LLM, STT]}, MODELS) == [LLM, STT]


# ADR-150 item 3 / ADR-153: without an explicit list the bake pre-pulls the catalog engine
# images for its GPU type and driver, so an app on a catalog engine fetches only its own layers.
ENGINE13 = "docker.io/vllm/vllm-openai@sha256:" + "3" * 64
ENGINE128 = "docker.io/vllm/vllm-openai@sha256:" + "4" * 64


def test_prepull_defaults_to_the_catalog_engine_images():
    assert prepull_images({}, MODELS, [ENGINE13, ENGINE128]) == [ENGINE13, ENGINE128]
    # An explicit list is used as given; [] opts out of the default.
    assert prepull_images({"prepull_images": []}, MODELS, [ENGINE13]) == []
    assert prepull_images({"prepull_images": [ENGINE128, STT]}, MODELS, [ENGINE13, ENGINE128]) == [
        ENGINE128,
        STT,
    ]
    with pytest.raises(ValueError, match="prepull"):
        prepull_images({"prepull_images": [ENGINE13]}, MODELS, [ENGINE128])


def test_catalog_engine_images_require_the_catalog_pin():
    plan = {"files": {}}
    with pytest.raises(ValueError, match="pkg/engines/catalog.json"):
        bake.require_catalog_pin(plan, [ENGINE13], [ENGINE13])
    bake.require_catalog_pin(plan, [STT], [ENGINE13])  # fixtures alone need no catalog pin
    bake.require_catalog_pin({"files": {"pkg/engines/catalog.json": "x"}}, [ENGINE13], [ENGINE13])


def test_plan_engine_images_follow_the_profile_driver():
    r595 = bake.plan_engine_images(
        {"kind": "nebius-r7-h100-image", "profile": "infra/worker-ami/gpu/h100-r595.json"}
    )
    r575 = bake.plan_engine_images(
        {"kind": "nebius-r7-h100-image", "profile": "infra/worker-ami/gpu/h100.json"}
    )
    assert r595 and set(r575) < set(r595)
    other = {"kind": "other", "profile": "infra/worker-ami/gpu/h100.json"}
    assert bake.plan_engine_images(other) == []


def test_the_bake_script_uses_pigz_and_parallel_downloads_and_keeps_hardening():
    script = (wi.ROOT / "infra/worker-image-nebius/provision-r7-gpu.sh").read_text()
    assert "pigz" in script and "command -v unpigz" in script
    daemon = script.split("cat > /etc/docker/daemon.json <<'JSON'\n", 1)[1].split("\nJSON", 1)[0]
    assert json.loads(daemon) == {
        "userns-remap": "default",
        "no-new-privileges": True,
        "features": {"cdi": True},
        "max-concurrent-downloads": 6,
    }
    # The daemon file is written before the toolkit merges its runtime into it.
    assert script.index("/etc/docker/daemon.json") < script.index("nvidia-ctk runtime configure")


def test_provision_command_passes_images_quoted_and_extends_the_bound():
    plain = provision_command("check", [])
    assert plain == "check && sudo bash /tmp/r7-build/provision-r7-gpu.sh"
    command = provision_command("check", [LLM, STT])
    assert command == (
        "check && sudo env R7_PREPULL_IMAGES='" + LLM + " " + STT + "' "
        "bash /tmp/r7-build/provision-r7-gpu.sh"
    )
    # Each image gets its own pull window (the script bounds each pull separately).
    assert provision_timeout_s([]) == 2400
    assert provision_timeout_s([LLM, STT]) - provision_timeout_s([LLM]) == (
        provision_timeout_s([LLM]) - 2400
    ) > 0


def test_prepulled_record_pairs_each_ref_with_its_id_and_repo_digest():
    out = "sha256:" + "1" * 64 + " vllm/vllm-openai@sha256:" + "b" * 64 + "\n"
    out += "sha256:" + "2" * 64 + " ghcr.io/speaches-ai/speaches@sha256:" + "a" * 64 + "\n"
    record = prepulled_record([LLM, STT], out)
    assert record[LLM] == {
        "id": "sha256:" + "1" * 64,
        "repo_digest": "vllm/vllm-openai@sha256:" + "b" * 64,
    }
    for bad in ("", "warning: x\n" + out, out.replace("sha256:" + "1" * 64, "abc")):
        with pytest.raises(RuntimeError, match="prepulled"):
            prepulled_record([LLM, STT], bad)
    with pytest.raises(RuntimeError, match="prepulled"):
        prepulled_record([LLM], out.replace("b" * 64, "c" * 64).splitlines()[0])


# -- named worker image variants (ADR-148) ----------------------------------------------------

import json as _json

import nebius_gpu_bake as bake
import worker_images as wi


def r595_plan():
    image = wi.load_images()["h100-r595"]
    return {
        "worker_image": "h100-r595",
        "profile": image["gpu_profile"],
        "artifact_manifest": image["artifact_manifest"],
        "driver_cuda": "infra/worker-ami/gpu/driver-cuda.json",
        "files": {
            image["gpu_profile"]: image["gpu_profile_sha256"],
            "infra/worker-ami/gpu/driver-cuda.json": wi.sha256_file(wi.DRIVER_CUDA_PATH),
        },
    }


def r595_inputs():
    profile = _json.loads((wi.ROOT / "infra/worker-ami/gpu/h100-r595.json").read_text())
    artifacts = _json.loads((wi.ROOT / "infra/worker-image-nebius/artifacts-r595.json").read_text())
    return profile, artifacts


def test_worker_image_bake_accepts_the_reviewed_variant():
    profile, artifacts = r595_inputs()
    bake.check_worker_image(r595_plan(), "H100", profile, artifacts)


@pytest.mark.parametrize(
    "mutate, message",
    [
        (lambda plan, prof, art: plan.update(worker_image="h100-r575"), "not a pending"),
        (lambda plan, prof, art: plan.update(profile="infra/worker-ami/gpu/h100.json"), "pinned profile"),
        (lambda plan, prof, art: art["driver"].update(sha256="0" * 64), "reviewed manifest"),
        (lambda plan, prof, art: plan.pop("driver_cuda"), "driver CUDA table"),
    ],
)
def test_worker_image_bake_refuses_any_disagreement(mutate, message):
    plan = r595_plan()
    profile, artifacts = r595_inputs()
    mutate(plan, profile, artifacts)
    with pytest.raises(ValueError, match=message):
        bake.check_worker_image(plan, "H100", profile, artifacts)


def test_reported_cuda_reads_the_nvidia_smi_banner():
    banner = "| NVIDIA-SMI 595.112.13   Driver Version: 595.112.13   CUDA Version: 13.2     |"
    assert bake.reported_cuda(banner) == "13.2"
    with pytest.raises(RuntimeError):
        bake.reported_cuda("no driver")


def test_public_base_selection_uses_frozen_catalog_and_gpu(tmp_path, monkeypatch):
    import json
    import nebius_gpu_bake as bake

    monkeypatch.setattr(bake, "ROOT", tmp_path)
    path = tmp_path / bake.CATALOG_PATH
    path.parent.mkdir(parents=True)
    base = "registry.example/audio/runtime@sha256:" + "1" * 64
    entry = {"upstream": {"image": base}, "gpu_types": ["L40S"]}
    path.write_text(json.dumps({"engines": [entry]}))
    plan = {"kind": "nebius-r7-l40s-image", "prepull_images": [base, STT]}
    with pytest.raises(ValueError, match="pinned"):
        prepull_images(plan, MODELS)
    plan["files"] = {bake.CATALOG_PATH: bake.digest(path)}
    assert prepull_images(plan, MODELS) == [base, STT]
    with pytest.raises(ValueError, match="prepull"):
        prepull_images(dict(plan, kind="nebius-r7-h100-image"), MODELS)
    for ref in (base.replace("registry.example", "tenant.example"), ["invalid"]):
        with pytest.raises(ValueError, match="prepull"):
            prepull_images(dict(plan, prepull_images=[ref]), MODELS)
    path.write_text("{}")
    with pytest.raises(ValueError, match="pinned"):
        prepull_images(plan, MODELS)


def test_bake_registration_preserves_watchers_and_blocks_second_job(tmp_path, monkeypatch):
    import json
    import nebius_gpu_bake as bake

    monkeypatch.setattr(bake, "ROOT", tmp_path)
    path = tmp_path / bake.harness.STATE
    path.parent.mkdir(parents=True)
    watcher = {"kind": "local-background-watcher", "id": "observer"}
    path.write_text(json.dumps({"active_resources": [watcher], "safe_to_handoff": True}))
    job = bake.Bake({"run_id": "test", "max_wall_clock_s": 7200, "project": "test",
                     "plan_sha256": "test"}, tmp_path, "session")
    job.register()
    state = json.loads(path.read_text())
    assert not state["safe_to_handoff"]
    assert state["active_resources"][0] == watcher
    with pytest.raises(RuntimeError, match="resolve active jobs"):
        job.register()
    monkeypatch.setattr(bake, "cleanup", lambda *a, **kw: {"verified_empty": True})
    job.finish()
    assert json.loads(path.read_text())["active_resources"] == [watcher]
