import hashlib
import importlib.util
import json
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[3]
spec = importlib.util.spec_from_file_location(
    "fetch_artifacts", ROOT / "infra/worker-image-nebius/fetch_artifacts.py"
)
fetch_artifacts = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fetch_artifacts)


def source(tmp_path, files):
    data = {}
    for key, body in files.items():
        data[key] = {
            "file": f"{key}.bin",
            "url": f"https://example.test/{key}.bin",
            "sha256": hashlib.sha256(body).hexdigest(),
            "size": len(body),
        }
    path = tmp_path / "source.json"
    path.write_text(json.dumps(data))
    return path


def test_fetch_verifies_reuses_and_copies_the_manifest(tmp_path):
    bodies = {"driver": b"driver-bytes", "docker": b"docker-bytes"}
    src = source(tmp_path, bodies)
    reuse = tmp_path / "old"
    reuse.mkdir()
    (reuse / "docker.bin").write_bytes(b"docker-bytes")
    fetched = []

    def download(url, target, limit):
        fetched.append(url)
        target.write_bytes(bodies[url.rsplit("/", 1)[1].removesuffix(".bin")])

    report = fetch_artifacts.fetch(src, tmp_path / "out", reuse, download)
    assert [r["how"] for r in report] == ["downloaded", "reused"]
    assert fetched == ["https://example.test/driver.bin"]
    assert (tmp_path / "out/manifest.json").read_bytes() == src.read_bytes()


def test_fetch_refuses_tampered_bytes_and_unpinned_sources(tmp_path):
    src = source(tmp_path, {"driver": b"good"})
    with pytest.raises(fetch_artifacts.ArtifactError, match="differs"):
        fetch_artifacts.fetch(
            src, tmp_path / "out", None, lambda u, t, n: t.write_bytes(b"evil")
        )
    assert not (tmp_path / "out/driver.bin").exists()
    bad = tmp_path / "bad.json"
    bad.write_text(json.dumps({"driver": {"file": "../x", "url": "http://x", "sha256": "", "size": 0}}))
    with pytest.raises(fetch_artifacts.ArtifactError):
        fetch_artifacts.fetch(bad, tmp_path / "out2")


def test_the_r595_source_is_fetchable_as_written():
    pinned = fetch_artifacts.entries(
        json.loads((ROOT / "infra/worker-image-nebius/artifacts-r595.json").read_text())
    )
    assert {e["file"] for e in pinned} >= {
        "NVIDIA-Linux-x86_64-595.112.13.run",
        "nvidia-fabricmanager_595.112.13-1ubuntu1_amd64.deb",
        "libnvidia-nscq_595.112.13-1ubuntu1_amd64.deb",
    }
