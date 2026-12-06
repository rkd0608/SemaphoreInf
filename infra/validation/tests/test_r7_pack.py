from r7_pack import fixture_specs
from staging_boot import digest
from staging_w0 import validate
from test_staging_w0 import frozen  # noqa: F401


def test_r7_fixtures_are_gpu_bound_offline_and_digest_pinned(tmp_path):
    sources = {}
    for kind in ("gpu_echo", "speaches", "http_llm"):
        source = tmp_path / kind
        source.mkdir()
        (source / "model.bin").write_bytes(b"pinned fixture")
        sources[kind] = source
    specs = fixture_specs(sources)
    assert specs["gpu_echo"]["image"].startswith("docker.io/library/python@sha256:")
    for spec in specs.values():
        assert "@sha256:" in spec["image"]
        assert spec["gpu"] == {"type": "L40S", "count": 1}
        assert spec["placement"] == {"providers": ["nebius"], "gpu_types": ["L40S"]}
        assert spec["artifacts"]["files"][0]["sha256"] == "sha256:" + digest(
            sources["gpu_echo"] / "model.bin"
        )
    assert "HF_HUB_OFFLINE=1" in specs["speaches"]["env"]
    assert "WHISPER__INFERENCE_DEVICE=cuda" in specs["speaches"]["env"]
    assert specs["http_llm"]["protocol"] == "http_stream"
    assert "/semaphore/artifacts/model" in specs["http_llm"]["command"]


def test_remote_gpu_fixture_requires_r7_capacity(frozen):  # noqa: F811
    plan, assets, _ = frozen
    plan["kind"] = "aws-staging-suite"
    from staging_capacity import resolve

    plan["inputs"]["capacity"] = resolve(window="w1")
    plan["inputs"]["run_id"] = plan["inputs"]["terraform"]["run_id"] = "s5-test"
    # This specific malformed fixture must be refused before any registry/cloud call.
    plan["fixtures"]["websocket"]["remote_image"] = "registry.test/app@sha256:" + "a" * 64
    from ec2_run import plan_digest

    plan["plan_sha256"] = plan_digest(plan)
    import pytest

    with pytest.raises(ValueError, match="remote GPU fixture"):
        validate(plan, assets)


def test_haru_is_packed_only_once_its_image_is_digest_pinned(monkeypatch):
    """Plan 31 M0: an unbuilt voice image never enters a pack as a placeholder."""
    import r7_pack

    monkeypatch.setitem(r7_pack.MODELS, "haru", {**r7_pack.MODELS["haru"], "image": ""})
    assert r7_pack.packed_kinds() == ("gpu_echo", "speaches", "http_llm")
    pinned = "registry.example/semafore/haru-voice@sha256:" + "b" * 64
    monkeypatch.setitem(r7_pack.MODELS, "haru", {**r7_pack.MODELS["haru"], "image": pinned})
    assert r7_pack.packed_kinds()[-1] == "haru"


def test_haru_spec_serves_the_wrapper_with_its_weights_and_voice(tmp_path, monkeypatch):
    import wave

    import r7_pack

    pinned = "registry.example/semafore/haru-voice@sha256:" + "c" * 64
    monkeypatch.setitem(r7_pack.MODELS, "haru", {**r7_pack.MODELS["haru"], "image": pinned})
    sources = {}
    for kind in ("gpu_echo", "speaches", "http_llm", "haru"):
        sources[kind] = tmp_path / kind
        sources[kind].mkdir()
        (sources[kind] / "model.bin").write_bytes(b"pinned")
    r7_pack.write_voice(sources["haru"] / "voice.wav")
    with wave.open(str(sources["haru"] / "voice.wav")) as clip:
        assert (clip.getframerate(), clip.getnchannels()) == (24000, 1)
        assert clip.getnframes() == r7_pack.HARU_VOICE_SECONDS * 24000
    spec = fixture_specs(sources, "H100")["haru"]
    assert spec["image"] == pinned
    assert spec["protocol"] == "websocket" and spec["path"] == "/session"
    assert spec["health"]["path"] == "/health"
    assert spec["gpu"] == {"type": "H100", "count": 1}
    assert {f["path"] for f in spec["artifacts"]["files"]} == {"model.bin", "voice.wav"}


def test_model_downloads_keep_their_pinned_size_bound():
    import r7_pack

    assert r7_pack.MODELS["haru"]["max_bytes"] == 12 * 1024**3
    assert "max_bytes" not in r7_pack.MODELS["http_llm"]  # still the 2 GiB default
