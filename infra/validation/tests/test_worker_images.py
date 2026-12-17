"""Worker image variants: the catalog's CUDA fact always follows the image's pinned driver."""

import json

import pytest
import staging_nebius as sn
import worker_images as wi

R575_SHA = "fb85f3d4b8757346d7168440c9aebb49b77711368ee1c3324bc89d769ae0de8b"
R595_SHA = "d33a0aab91cac2d421a658bfce58240bc4ad1ce21befae8799507893b3029309"


def h100_config(sha=R575_SHA, image="computeimage-e00q00k3ynmtj8rs8k"):
    return {"gpu": {"type": "H100", "count": 1}, "gpu_profile_sha256": sha, "image_id": image}


def test_driver_table_maps_branches_and_refuses_unknown_ones():
    assert wi.driver_cuda_max("575.57.08") == "12.9"
    assert wi.driver_cuda_max("595.112.13") == "13.2"
    for bad in ("620.73.04", "575", "", "575.57.08 ; rm -rf /"):
        with pytest.raises(wi.WorkerImageMismatch):
            wi.driver_cuda_max(bad)


def test_the_repository_variants_are_consistent():
    images = wi.load_images()
    assert images["h100-r575"]["cuda_driver_max"] == "12.9"
    assert images["h100-r575"]["status"] == "serving"
    assert images["h100-r595"]["cuda_driver_max"] == "13.2"
    assert wi.sha256_file(wi.ROOT / images["h100-r595"]["gpu_profile"]) == R595_SHA


def test_a_variant_whose_declared_cuda_disagrees_with_its_driver_fails():
    image = dict(wi.load_images()["h100-r575"], cuda_driver_max="13.2")
    with pytest.raises(wi.WorkerImageMismatch, match="differs from driver 575.57.08"):
        wi.check_variant("h100-r575", image)
    with pytest.raises(wi.WorkerImageMismatch, match="does not match"):
        wi.check_variant("h100-r575", dict(image, gpu_profile_sha256=R595_SHA))


def test_placement_cuda_derives_and_checks_the_declared_fact():
    assert wi.placement_cuda(h100_config()) == {"driver_max": "12.9"}
    assert wi.placement_cuda(h100_config(R595_SHA)) == {"driver_max": "13.2"}
    assert wi.placement_cuda(h100_config(), {"driver_max": "12.9"}) == {"driver_max": "12.9"}
    with pytest.raises(wi.WorkerImageMismatch, match="supports CUDA 12.9"):
        wi.placement_cuda(h100_config(), {"driver_max": "13.2"})
    # An operator-verified forward-compatibility major is kept.
    assert wi.placement_cuda(h100_config(), {"driver_max": "12.9", "forward_compatible_major": 13}) == {
        "driver_max": "12.9",
        "forward_compatible_major": 13,
    }
    # CPU placements carry no fact and may not declare one.
    assert wi.placement_cuda({"gpu": {"type": "", "count": 0}}) is None
    with pytest.raises(wi.WorkerImageMismatch):
        wi.placement_cuda({"gpu": {"type": "", "count": 0}}, {"driver_max": "12.9"})
    # A profile this checkout does not know: no fact, unless one is declared (then it fails).
    assert wi.placement_cuda(h100_config("b" * 64)) is None
    with pytest.raises(wi.WorkerImageMismatch, match="not a repository profile"):
        wi.placement_cuda(h100_config("b" * 64), {"driver_max": "12.9"})


def test_select_image_moves_image_and_profile_together_and_refuses_unbaked_images():
    images = wi.load_images()
    baked = dict(images, **{"h100-r595": dict(images["h100-r595"], image_id="computeimage-e00abcdef123", status="baked")})
    switched = wi.select_image(h100_config(), "h100-r595", baked)
    assert switched["image_id"] == "computeimage-e00abcdef123"
    assert switched["gpu_profile_sha256"] == R595_SHA
    assert wi.placement_cuda(switched) == {"driver_max": "13.2"}
    back = wi.select_image(switched, "h100-r575", baked)
    assert back == h100_config()
    with pytest.raises(wi.WorkerImageMismatch, match="pending_bake"):
        wi.select_image(h100_config(), "h100-r595", images)
    with pytest.raises(wi.WorkerImageMismatch, match="not L40S"):
        wi.select_image({"gpu": {"type": "L40S", "count": 1}}, "h100-r575", baked)
    # An 8-GPU NVSwitch worker needs fabric manager, which only a multi-GPU profile installs.
    with pytest.raises(wi.WorkerImageMismatch, match="multi-GPU variant"):
        wi.select_image(dict(h100_config(), gpu={"type": "H100", "count": 8}), "h100-r595", baked)


def test_fleet_catalog_declares_the_fact_for_known_profiles():
    catalog = {"profiles": [{"name": "nebius-h100", "config": h100_config()}, {"name": "aws-cpu", "config": {"gpu": {"type": "", "count": 0}}}]}
    out = sn.declare_cuda(json.loads(json.dumps(catalog)))
    assert out["profiles"][0]["cuda"] == {"driver_max": "12.9"}
    assert "cuda" not in out["profiles"][1]
    catalog["profiles"][0]["cuda"] = {"driver_max": "13.2"}
    with pytest.raises(wi.WorkerImageMismatch):
        sn.declare_cuda(catalog)


def test_the_r595_manifest_pins_driver_and_matching_fabric_manager():
    manifest = json.loads((wi.ROOT / "infra/worker-image-nebius/artifacts-r595.json").read_text())
    assert manifest["driver"]["file"] == "NVIDIA-Linux-x86_64-595.112.13.run"
    for part in ("fabricmanager", "nscq"):
        assert "595.112.13-1ubuntu1" in manifest[part]["file"]
    for artifact in manifest.values():
        assert artifact["url"].startswith("https://")
        assert len(artifact["sha256"]) == 64 and artifact["size"] > 0


def test_the_builder_script_installs_the_manifest_driver_with_open_modules():
    script = (wi.ROOT / "infra/worker-image-nebius/provision-r7-gpu.sh").read_text()
    assert "--kernel-module-type=open" in script
    assert "575.57.08" not in script  # the driver comes from the manifest, not the script
    assert "Open Kernel Module" in script and "driver-cuda.json" in script
    assert "nvidia-fabricmanager.service" in script
