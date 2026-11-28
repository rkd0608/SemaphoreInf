"""Unit tests for the release builder's download-origin handling (no Go build)."""

import argparse
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import build_cli_release as builder  # noqa: E402


@pytest.mark.parametrize(
    "raw,want",
    [
        ("https://downloads.example.com", "https://downloads.example.com"),
        ("https://downloads.example.com/sema/", "https://downloads.example.com/sema"),
        ("http://127.0.0.1:8080", "http://127.0.0.1:8080"),
    ],
)
def test_download_url_accepts(raw: str, want: str) -> None:
    assert builder.download_url(raw) == want


@pytest.mark.parametrize(
    "raw",
    [
        "http://downloads.example.com",
        "https://user:pw@downloads.example.com",
        "https://downloads.example.com/?a=1",
        'https://downloads.example.com/"; rm -rf ~; "',
        "https://downloads.example.com/$(id)",
        "ftp://downloads.example.com",
    ],
)
def test_download_url_refuses(raw: str) -> None:
    with pytest.raises(argparse.ArgumentTypeError):
        builder.download_url(raw)


def test_render_installer_bakes_exactly_one_default() -> None:
    script = builder.render_installer("https://downloads.example.com")
    assert 'SEMA_DEFAULT_DOWNLOAD_URL="https://downloads.example.com"' in script
    assert builder.DEFAULT_URL_LINE not in script


def test_publish_latest_writes_pointer_and_installer(tmp_path: Path) -> None:
    builder.publish_latest(tmp_path, "v0.1.0", "https://downloads.example.com")
    assert (tmp_path / "latest").read_text() == "v0.1.0\n"
    assert "downloads.example.com" in (tmp_path / "install").read_text()
    assert sorted(p.name for p in tmp_path.iterdir()) == ["install", "latest"]


def test_api_url_is_linked_into_the_binary(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """The hosted API origin reaches the linker as main.cliAPIURL (no Go build: capture argv)."""
    calls = []

    def fake_run(cmd, **kwargs):
        calls.append(cmd)
        Path(cmd[cmd.index("-o") + 1]).write_bytes(b"bin")

    monkeypatch.setattr(builder.subprocess, "run", fake_run)
    builder.build_release("v0.1.0", tmp_path, "https://dl.example.com", "https://api.example.com")
    flags = calls[0][calls[0].index("-ldflags") + 1]
    assert "-X main.cliAPIURL=https://api.example.com" in flags
    assert "-X main.cliDownloadURL=https://dl.example.com" in flags
