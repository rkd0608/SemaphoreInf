"""Plan 26 J7: the local stack's rehearsal mode (platform registry and the sourced env file)."""

import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import stack


def _stack(tmp_path, rehearsal):
    s = stack.Stack("20261129-0000-test", rehearsal=rehearsal)
    s.dir = tmp_path
    s.tls = tmp_path / "tls"
    s.spki = "c3BraQ=="
    return s


def test_platform_registry_is_on_only_for_a_rehearsal(tmp_path):
    assert _stack(tmp_path, rehearsal=False).platform_registry_env() == {}
    env = _stack(tmp_path, rehearsal=True).platform_registry_env()
    assert env["SEMA_PLATFORM_REGISTRY"] == f"127.0.0.1:{stack.PORTS['registry']}"
    assert env["SEMA_PLATFORM_REGISTRY_USERNAME"]
    assert len(env["SEMA_PLATFORM_REGISTRY_PASSWORD"]) == 32


def test_rehearsal_env_isolates_the_install_and_holds_no_secret(tmp_path):
    s = _stack(tmp_path, rehearsal=True)
    s.write_rehearsal_env()
    text = (tmp_path / "rehearsal.env").read_text()
    for secret in (s.registry_password, s.admin_token, s.pg_password, s.minio_password):
        assert secret not in text
    assert "SEMA_NO_MODIFY_PATH=1" in text
    assert s.download_origin in text
    # Sourcing it puts the run's install directory first and keeps a run-specific profile.
    script = f'. "{tmp_path / "rehearsal.env"}" && echo "$PATH" && echo "$SEMA_CLI_PROFILE"'
    out = subprocess.run(
        ["sh", "-c", script],
        capture_output=True,
        text=True,
        check=True,
    ).stdout.splitlines()
    assert out[0].startswith(str(tmp_path / "install-bin") + ":")
    assert out[1] == "rehearsal-20261129-0000-test"
    assert (tmp_path / "chrome-signin-rehearsal-20261129-0000-test.sh").exists()


def test_download_port_does_not_collide_with_other_stack_ports():
    ports = list(stack.PORTS.values()) + list(stack.METRICS.values())
    assert len(ports) == len(set(ports))
