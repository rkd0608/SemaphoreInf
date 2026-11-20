"""The staging release pack embeds the built web console in the Linux API binary (ADR-096)."""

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
