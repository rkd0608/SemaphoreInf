"""The staging release pack embeds the built web console in the Linux API binary (ADR-096)."""

import json
from pathlib import Path

import pytest
import staging_pack


def test_go_build_adds_tags_only_when_given():
    assert staging_pack.go_build(Path("/out/x"), "./cmd/sema-app") == [
        "go",
        "build",
        "-trimpath",
        "-buildvcs=false",
        "-o",
        "/out/x",
        "./cmd/sema-app",
    ]
    assert staging_pack.go_build(Path("/out/x"), "./cmd/sema-app", "console")[4:6] == [
        "-tags",
        "console",
    ]


def console_tree(tmp_path, *, modules, built):
    console = tmp_path / "console"
    console.mkdir()
    if modules:
        (console / "node_modules").mkdir()
    if built:
        (console / "dist").mkdir()
        (console / "dist/index.html").write_text("<!doctype html>")
    return console


@pytest.mark.parametrize("modules", [True, False])
def test_console_build_installs_only_when_needed(tmp_path, monkeypatch, modules):
    console = console_tree(tmp_path, modules=modules, built=True)
    monkeypatch.setattr(staging_pack, "ROOT", tmp_path)
    calls = []
    staging_pack.build_console(lambda *args, **_: calls.append(args))
    expected = [("npm", "run", "build", "--prefix", str(console))]
    if not modules:
        expected.insert(0, ("npm", "ci", "--prefix", str(console)))
    assert calls == expected


def test_console_build_without_output_fails(tmp_path, monkeypatch):
    console_tree(tmp_path, modules=True, built=False)
    monkeypatch.setattr(staging_pack, "ROOT", tmp_path)
    with pytest.raises(RuntimeError, match=r"index.html"):
        staging_pack.build_console(lambda *args, **_: None)


def test_streaming_fixture_reuses_the_pinned_python_archive(tmp_path):
    echo = json.loads((staging_pack.ROOT / "apps/examples/echo.json").read_bytes())
    echo["artifacts"] = {"files": []}
    websocket = {"image_archive": "websocket.tar", "local_image": "frozen/python:w0"}
    fixture = staging_pack.write_http_stream_fixture(tmp_path, echo, websocket)
    spec = json.loads((tmp_path / fixture["spec"]).read_bytes())
    workload = json.loads((tmp_path / fixture["workload"]).read_bytes())
    assert all(fixture[name] == value for name, value in websocket.items())
    assert (spec["image"], spec["protocol"], spec["path"]) == (
        echo["image"],
        "http_stream",
        "/v1/generate",
    )
    assert "artifacts" not in spec and "request" in workload["probe"]
    compile(spec["command"][3], "streaming fixture", "exec")
