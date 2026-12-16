"""Plan 38 M7: per-size fixtures, campaign rows and the qualified-size record."""

import re
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import llm_fixture
import multi_gpu_campaign as mg
import raw_vllm
import r7_pack

ROOT = Path(__file__).resolve().parents[3]


def test_tensor_parallel_one_is_the_pinned_command_unchanged():
    assert mg.serve_command(1) == llm_fixture.COMMAND
    assert "--tensor-parallel-size" not in llm_fixture.COMMAND
    for n in (2, 4, 8):
        cmd = mg.serve_command(n)
        assert cmd[: len(llm_fixture.COMMAND)] == llm_fixture.COMMAND
        assert cmd[len(llm_fixture.COMMAND) :] == ["--tensor-parallel-size", str(n)]
    for bad in (0, 3, 16, True, "2"):
        with pytest.raises(ValueError):
            mg.serve_command(bad)


def test_each_set_size_gets_a_platform_fixture_using_every_gpu(tmp_path):
    sources = {}
    for key in ("gpu_echo", "speaches", "http_llm"):
        (tmp_path / key).mkdir()
        (tmp_path / key / "weights.bin").write_bytes(key.encode())
        sources[key] = tmp_path / key
    base = r7_pack.fixture_specs(sources, "H100")
    single = list(base.values())
    for n in mg.GPU_SET_SIZES:
        specs = mg.set_fixture_specs(base, n)
        assert set(specs) == {"gpu_echo", "http_llm"}
        for spec in specs.values():
            assert spec["gpu"] == {"type": "H100", "count": n}
            assert spec["name"].endswith(f"-{n}gpu")
        assert specs["http_llm"]["command"] == mg.serve_command(n)
    one = mg.set_fixture_specs(base, 1)
    with pytest.raises(ValueError):
        mg.set_fixture_specs(base, 3)
    # The 1-GPU row is the pinned R7 fixture under a per-size name, nothing else.
    for key, name in (("gpu_echo", "r7-gpu-echo"), ("http_llm", "r7-http-llm")):
        base = next(s for s in single if s["name"] == name)
        assert {**one[key], "name": name} == base


def test_the_campaign_covers_every_size_and_the_m6_matrix():
    rows = mg.campaign_rows()
    ids = [r["id"] for r in rows]
    assert len(ids) == len(set(ids))
    sizes = {r["gpus"] for r in rows}
    assert sizes == set(mg.GPU_SET_SIZES)
    for n in mg.GPU_SET_SIZES:
        assert f"echo-{n}gpu" in ids
        assert f"cold-start-t1-{n}gpu" in ids
        assert f"cold-start-t0-{n}gpu" in ids
        assert f"release-{n}gpu" in ids
    for n in (2, 4, 8):
        assert f"vllm-tp{n}" in ids and f"raw-vllm-tp{n}" in ids
    by_id = {r["id"]: r for r in rows}
    assert by_id["qwen3-omni-o2-2gpu"]["gpus"] == 2
    assert by_id["qwen3-omni-o2-2gpu"]["requires"] == "semafore-engines build"
    assert by_id["mixed-packing"]["gpus"] == 8 and by_id["mixed-packing"]["sets"] == [4, 2, 1, 1]
    for row in rows:
        assert row["tensor_parallel"] <= row["gpus"]
        assert row["arm"] in ("platform", "raw")
        if row["kind"].startswith("cold-start-t1") or row["kind"] == "echo":
            assert row["starts"] == 30
    # T0 (no host) is reported separately and never folded into a qualification gate.
    assert all(not r["gate"] for r in rows if r["kind"] == "cold-start-t0")
    assert all(r["gate"] for r in rows if r["kind"] != "cold-start-t0")


def test_a_size_is_qualified_only_when_every_gated_row_passes():
    rows = mg.campaign_rows()
    passing = {r["id"]: {"pass": True, "starts": r.get("starts", 1)} for r in rows if r["gpus"] == 2}
    assert mg.qualified_sizes(rows, passing) == [2]
    one_short = dict(passing, **{"echo-2gpu": {"pass": True, "starts": 29}})
    assert mg.qualified_sizes(rows, one_short) == []
    failed = dict(passing, **{"vllm-tp2": {"pass": False}})
    assert mg.qualified_sizes(rows, failed) == []
    missing = {k: v for k, v in passing.items() if k != "release-2gpu"}
    assert mg.qualified_sizes(rows, missing) == []
    t0_failed = dict(passing, **{"cold-start-t0-2gpu": {"pass": False}})
    assert mg.qualified_sizes(rows, t0_failed) == [2]


IMAGE = "registry/vllm@sha256:" + "a" * 64


def test_raw_baseline_mirrors_the_platform_set_shape():
    big = 1600 << 30
    assert mg.set_platform_limits(8, 64 << 30, 1) == raw_vllm.platform_limits(8, 64 << 30)
    assert "--shm-size 16384m" in mg.set_platform_limits(128, big, 1)
    assert "--shm-size 65536m" in mg.set_platform_limits(128, big, 4)
    assert "--shm-size 16256m" in mg.set_platform_limits(8, 64 << 30, 8)  # memory/4 still caps it
    assert mg.raw_set_start_command("10.0.0.5", IMAGE, 1) == raw_vllm.start_command("10.0.0.5", IMAGE)
    four = mg.raw_set_start_command("10.0.0.5", IMAGE, 4)
    assert "--gpus all" not in four
    assert " --gpus '\"device=0,1,2,3\"' " in four
    assert four.count("--tensor-parallel-size 4") == 1
    assert "16384 * " not in four and "min(memory // 4, 65536)" in four
    with pytest.raises(ValueError):
        mg.raw_set_start_command("10.0.0.5", IMAGE, 3)


def test_a_set_command_refuses_a_pinned_command_of_another_shape(monkeypatch):
    monkeypatch.setattr(raw_vllm, "start_command", lambda host, image: "docker run --gpus all x")
    with pytest.raises(ValueError, match="changed shape"):
        mg.raw_set_start_command("10.0.0.5", IMAGE, 2)


def test_a_receipt_with_a_non_integer_start_count_fails_closed():
    row = {"id": "echo-2gpu", "starts": 30}
    for starts in ("30", None, 30.0, True):
        assert not mg._passed(row, {"pass": True, "starts": starts})


def test_docs_name_exactly_the_qualified_sizes_and_providers():
    sentence = mg.qualified_sentence()
    assert sentence == "Qualified so far: 1 GPU per replica (H100 on Nebius)."
    for page in ("app-json.mdx", "scaling.mdx"):
        text = (ROOT / "docs-site/src/pages" / page).read_text()
        assert sentence in text, page
        assert not re.search(r"Qualified so far: (?!1 GPU per replica \(H100 on Nebius\)\.)", text)
