"""Catalog engine base images pre-pulled into worker images (ADR-150 item 3, ADR-153)."""

import json

import engine_prepull as ep
import pytest

LLM13 = "docker.io/vllm/vllm-openai@sha256:" + "1" * 64
LLM128 = "docker.io/vllm/vllm-openai@sha256:" + "2" * 64


def catalog(*engines):
    return {"schema_version": 1, "engines": list(engines)}


def engine(ref, image, cuda, gpu_types, status="published"):
    return {"ref": ref, "image": image, "cuda": cuda, "gpu_types": gpu_types, "status": status}


FIXTURE = catalog(
    engine("vllm@0.35-cu13", LLM13, "13.2", ["H100"]),
    engine("vllm@0.32-cu129", "", "12.9", ["H100", "L4"], status="pending_build"),
    engine("vllm@0.10-cu128", LLM128, "12.8", ["H100", "L40S"], status="proven"),
)


@pytest.mark.parametrize(
    "gpu_type, cuda_max, expected",
    [
        ("H100", "13.2", [LLM13, LLM128]),  # R595 runs both
        ("H100", "12.9", [LLM128]),  # R575 cannot run the CUDA 13.2 image
        ("L40S", "12.9", [LLM128]),
        ("L4", "12.9", []),  # its only engine is not built yet
        ("A10G", "13.2", []),
    ],
)
def test_selects_built_images_by_gpu_type_and_driver_cuda(gpu_type, cuda_max, expected):
    assert ep.catalog_engine_images(FIXTURE, gpu_type, cuda_max) == expected


@pytest.mark.parametrize(
    "bad",
    [
        "docker.io/vllm/vllm-openai:v0.35.0",  # a tag can move under the image
        "docker.io/vllm/vllm-openai@sha256:" + "A" * 64,
        LLM13 + "; rm -rf /",
        "docker.io/vllm/vllm-openai:v0.35.0@sha256:" + "1" * 64,  # tag plus digest: refused too
    ],
)
def test_refuses_any_catalog_image_that_is_not_digest_pinned(bad):
    with pytest.raises(ValueError, match="digest-pinned"):
        ep.catalog_engine_images(catalog(engine("x@1", bad, "12.8", ["H100"])), "H100", "13.2")


def test_duplicate_images_are_listed_once_in_catalog_order():
    twice = catalog(
        engine("a@1", LLM128, "12.8", ["H100"]), engine("b@1", LLM128, "12.8", ["H100"])
    )
    assert ep.catalog_engine_images(twice, "H100", "12.9") == [LLM128]


def test_malformed_catalog_or_cuda_is_refused():
    with pytest.raises(ValueError):
        ep.catalog_engine_images({"engines": "nope"}, "H100", "13.2")
    with pytest.raises(ValueError):
        ep.catalog_engine_images(catalog(engine("a@1", LLM128, "twelve", ["H100"])), "H100", "13.2")
    with pytest.raises(ValueError):
        ep.catalog_engine_images(FIXTURE, "H100", "13")


def test_profile_images_follow_the_profiles_pinned_driver():
    # The real repository catalog and profiles: R575 (CUDA 12.9) and R595 (CUDA 13.2).
    real = json.loads((ep.ROOT / ep.ENGINE_CATALOG_PATH).read_text())
    r575 = ep.profile_engine_images(ep.ROOT / "infra/worker-ami/gpu/h100.json", real)
    r595 = ep.profile_engine_images(ep.ROOT / "infra/worker-ami/gpu/h100-r595.json", real)
    assert set(r575) < set(r595)
    assert all(ep.PINNED_IMAGE.fullmatch(ref) for ref in r595)
    cu13 = next(e["image"] for e in real["engines"] if e["ref"] == "vllm@0.35-cu13")
    assert cu13 in r595 and cu13 not in r575


def test_the_checked_in_ami_list_matches_the_catalog():
    """infra/worker-ami/prepull-images.json is generated; regenerate with --write on drift."""
    assert json.loads((ep.ROOT / ep.AMI_PREPULL_PATH).read_text()) == ep.ami_prepull_document()


def test_ami_list_covers_every_gpu_profile_with_digest_pinned_refs():
    document = ep.ami_prepull_document()
    assert document["catalog"] == ep.ENGINE_CATALOG_PATH
    assert set(document["profiles"]) == {
        "a10g.json", "h100-r595.json", "h100.json", "l4.json", "l40s.json"
    }
    for refs in document["profiles"].values():
        assert len(refs) <= ep.MAX_PREPULL_IMAGES
        assert all(ep.PINNED_IMAGE.fullmatch(ref) for ref in refs)


def test_cli_prints_one_profiles_refs_space_separated(capsys):
    assert ep.main(["infra/worker-ami/gpu/h100-r595.json"]) == 0
    printed = capsys.readouterr().out.split()
    assert printed == ep.ami_prepull_document()["profiles"]["h100-r595.json"]


def test_cli_check_reports_drift(tmp_path, monkeypatch):
    stale = tmp_path / "prepull-images.json"
    stale.write_text(json.dumps({"profiles": {}}))
    monkeypatch.setattr(ep, "AMI_PREPULL_PATH", stale)
    assert ep.main(["--check"]) == 1
    assert ep.main(["--write"]) == 0
    assert ep.main(["--check"]) == 0
