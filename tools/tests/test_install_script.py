"""Tests for the curl | bash installer (tools/install.sh), run against a loopback origin."""

import functools
import hashlib
import http.server
import os
import subprocess
import threading
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
TEMPLATE = ROOT / "tools" / "install.sh"
VERSION = "v0.2.0"


def fake_binary(version: str, platform: str) -> bytes:
    return f"#!/bin/sh\necho 'sema-app {version} {platform}'\n".encode()


@pytest.fixture
def origin(tmp_path):
    """A loopback HTTP origin with the release layout; yields (url, root)."""
    root = tmp_path / "origin"
    root.mkdir()
    (root / "latest").write_text(VERSION + "\n")
    release = root / VERSION
    release.mkdir()
    sums = []
    for goos, arch in (("darwin", "arm64"), ("darwin", "amd64"), ("linux", "amd64"), ("linux", "arm64")):
        name = f"sema-app-{VERSION}-{goos}-{arch}"
        content = fake_binary(VERSION, f"{goos}/{arch}")
        (release / name).write_bytes(content)
        sums.append(f"{hashlib.sha256(content).hexdigest()}  {name}\n")
    (release / "SHA256SUMS").write_text("".join(sums))
    handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=str(root))
    handler.log_message = lambda *args: None
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_address[1]}", root
    server.shutdown()


def fake_uname(bin_dir: Path, system: str, machine: str) -> None:
    script = (
        "#!/bin/sh\n"
        f'case "$1" in -s) echo {system};; -m) echo {machine};; *) echo {system};; esac\n'
    )
    path = bin_dir / "uname"
    path.write_text(script)
    path.chmod(0o755)


def run_installer(tmp_path, url, *, system="Linux", machine="x86_64", shell="/bin/zsh", extra=None):
    home = tmp_path / "home"
    home.mkdir(exist_ok=True)
    bin_dir = tmp_path / "fakebin"
    bin_dir.mkdir(exist_ok=True)
    fake_uname(bin_dir, system, machine)
    env = {
        "HOME": str(home),
        "PATH": f"{bin_dir}:/usr/bin:/bin:/usr/sbin:/sbin",
        "SHELL": shell,
        "SEMA_DOWNLOAD_URL": url,
    }
    env.update(extra or {})
    result = subprocess.run(
        ["sh", str(TEMPLATE)], env=env, capture_output=True, text=True, timeout=60
    )
    return result, home


def test_installs_verified_binary_and_adds_path_once(tmp_path, origin):
    url, _ = origin
    result, home = run_installer(tmp_path, url)
    assert result.returncode == 0, result.stderr
    installed = home / ".local" / "bin" / "sema-app"
    assert installed.read_bytes() == fake_binary(VERSION, "linux/amd64")
    assert os.access(installed, os.X_OK)
    assert "sema-app auth login" in result.stdout
    rc = (home / ".zshrc").read_text()
    assert rc.count(".local/bin") == 1
    # A second run (an upgrade by reinstalling) must not add the line again.
    result, home = run_installer(tmp_path, url)
    assert result.returncode == 0, result.stderr
    assert (home / ".zshrc").read_text().count(".local/bin") == 1


@pytest.mark.parametrize(
    "system,machine,platform",
    [("Linux", "aarch64", "linux/arm64"), ("Darwin", "arm64", "darwin/arm64"), ("Darwin", "x86_64", "darwin/amd64")],
)
def test_detects_platform(tmp_path, origin, system, machine, platform):
    url, _ = origin
    result, home = run_installer(tmp_path, url, system=system, machine=machine)
    assert result.returncode == 0, result.stderr
    assert (home / ".local" / "bin" / "sema-app").read_bytes() == fake_binary(VERSION, platform)


def test_refuses_checksum_mismatch_and_installs_nothing(tmp_path, origin):
    url, root = origin
    (root / VERSION / f"sema-app-{VERSION}-linux-amd64").write_bytes(b"tampered")
    result, home = run_installer(tmp_path, url)
    assert result.returncode != 0
    assert "checksum" in result.stderr.lower()
    assert not (home / ".local" / "bin" / "sema-app").exists()


def test_refuses_unsupported_system(tmp_path, origin):
    url, _ = origin
    result, _ = run_installer(tmp_path, url, system="MINGW64_NT-10.0", machine="x86_64")
    assert result.returncode != 0
    assert "WSL" in result.stderr


def test_honours_install_dir_version_and_no_path_change(tmp_path, origin):
    url, _ = origin
    target = tmp_path / "custom-bin"
    result, home = run_installer(
        tmp_path,
        url,
        extra={"SEMA_INSTALL_DIR": str(target), "SEMA_VERSION": VERSION, "SEMA_NO_MODIFY_PATH": "1"},
    )
    assert result.returncode == 0, result.stderr
    assert (target / "sema-app").exists()
    assert not (home / ".zshrc").exists()
    assert str(target) in result.stdout


def test_refuses_malformed_version(tmp_path, origin):
    url, _ = origin
    result, _ = run_installer(tmp_path, url, extra={"SEMA_VERSION": "../../etc"})
    assert result.returncode != 0
    assert "version" in result.stderr.lower()


def test_refuses_plain_http_off_loopback(tmp_path):
    result, _ = run_installer(tmp_path, "http://downloads.example.test")
    assert result.returncode != 0
    assert "https" in result.stderr


def test_bash_on_linux_uses_bashrc(tmp_path, origin):
    url, _ = origin
    result, home = run_installer(tmp_path, url, shell="/bin/bash")
    assert result.returncode == 0, result.stderr
    assert ".local/bin" in (home / ".bashrc").read_text()
