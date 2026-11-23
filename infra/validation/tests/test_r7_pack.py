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
