"""Plan 31 M0 voice: the Haru supplement pins every byte the retained stack deploys."""

import json

import haru_supplement as hs
import pytest

IMAGE = "014498623375.dkr.ecr.eu-north-1.amazonaws.com/semaphore-fixtures/haru-voice@sha256:" + "a" * 64


def filled(tmp_path):
    bundle = tmp_path / hs.BUNDLE
    (bundle / "model").mkdir(parents=True)
    (bundle / "model/config.json").write_text("{}")
    (bundle / "voice.wav").write_bytes(b"RIFF")
    return tmp_path


def test_a_built_supplement_loads_with_its_pins(tmp_path):
    directory = filled(tmp_path)
    hs.build(directory, IMAGE)
    fixture, pins = hs.load(directory)
    spec = json.loads((directory / hs.SPEC).read_text())
    assert spec["image"] == IMAGE and spec["gpu"] == {"type": "H100", "count": 1}
    assert spec["placement"] == {"providers": ["nebius"], "gpu_types": ["H100"]}
    assert {a["path"] for a in spec["artifacts"]["files"]} == {"model/config.json", "voice.wav"}
    assert fixture["remote_image"] == IMAGE and fixture["artifact_dir"].endswith(hs.BUNDLE)
    assert pins["files"] == 2 and len(pins["manifest_sha256"]) == 64


@pytest.mark.parametrize("change", ["bundle", "extra", "spec"])
def test_any_changed_byte_is_refused(tmp_path, change):
    directory = filled(tmp_path)
    hs.build(directory, IMAGE)
    if change == "bundle":
        (directory / hs.BUNDLE / "voice.wav").write_bytes(b"RIFX")
    elif change == "extra":
        (directory / hs.BUNDLE / "model/extra.bin").write_bytes(b"x")
    else:
        spec = json.loads((directory / hs.SPEC).read_text())
        spec["env"].append("X=1")
        (directory / hs.SPEC).write_text(json.dumps(spec))
    with pytest.raises(ValueError, match="differs"):
        hs.load(directory)


def test_an_unpinned_image_or_empty_bundle_is_refused(tmp_path):
    with pytest.raises(ValueError, match="needs model"):
        hs.build(tmp_path, IMAGE)
    directory = filled(tmp_path)
    with pytest.raises(ValueError, match="digest-pinned"):
        hs.build(directory, "ghcr.io/x/haru:latest")
