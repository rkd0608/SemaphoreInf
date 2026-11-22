"""Staging CLI/SDK credentials share a refreshable source without writing token values."""

import json
import os
import shlex
import subprocess
from pathlib import Path
from types import SimpleNamespace

import pytest

from tools.with_staging_auth import CREDENTIAL_ENV, bridge_environment, preflight


def test_bridge_reinvokes_original_exporter_and_never_stores_tokens(tmp_path):
    aws = tmp_path / "fake aws"
    aws.write_text(
        "#!/usr/bin/env python3\nimport json,os\n"
        "assert os.environ['AWS_CONFIG_FILE'].endswith('source config')\n"
        "assert 'AWS_SESSION_TOKEN' not in os.environ\n"
        "print(json.dumps({'Version':1,'AccessKeyId':'fake-access',"
        "'SecretAccessKey':'fake-secret','SessionToken':'fake-session'}))\n"
    )
    aws.chmod(0o700)
    env = {
        **os.environ,
        "AWS_CONFIG_FILE": str(tmp_path / "source config"),
        **dict.fromkeys(CREDENTIAL_ENV, "stale-value"),
    }
    actual = bridge_environment("w0-console", "us-east-1", tmp_path, environ=env, aws=str(aws))
    config = Path(actual["AWS_CONFIG_FILE"])
    text = config.read_text()
    assert actual["AWS_PROFILE"] == "sema-login-bridge-w0-console"
    assert actual["SEMA_AWS_LOGIN_PROFILE"] == "w0-console"
    assert "--profile w0-console" in text
    assert "fake-secret" not in text and "fake-session" not in text and "stale-value" not in text
    assert config.stat().st_mode & 0o777 == 0o600
    assert not any(name in actual for name in CREDENTIAL_ENV)
    command = shlex.split(text.split("credential_process = ")[1].strip())
    for _ in range(2):
        result = subprocess.run(command, env=actual, capture_output=True, text=True, check=True)
        assert json.loads(result.stdout)["SessionToken"] == "fake-session"
    nested = bridge_environment("w0-console", "us-east-1", tmp_path, environ=actual, aws=str(aws))
    assert nested["SEMA_AWS_SOURCE_CONFIG"] == env["AWS_CONFIG_FILE"]


def test_default_profile_and_invalid_profile(tmp_path):
    env = bridge_environment("default", "us-east-1", tmp_path, environ={}, aws="/bin/aws")
    assert (
        Path(env["AWS_CONFIG_FILE"]).read_text().startswith("[profile sema-login-bridge-default]\n")
    )
    with pytest.raises(ValueError):
        bridge_environment("bad\nprofile", "us-east-1", tmp_path, environ={}, aws="/bin/aws")


def test_auth_preflight_checks_both_actual_account_and_nebius_project(monkeypatch, capsys):
    token = {
        "AccessKeyId": "fake-access",
        "SecretAccessKey": "fake-secret",
        "SessionToken": "fake-session",
        "Expiration": "2099-01-01T00:00:00Z",
    }
    responses = iter(
        [
            token,
            {"Account": "123456789012"},
            {"metadata": {"parent_id": "project-good"}, "status": {"state": "READY"}},
        ]
    )
    monkeypatch.setattr("tools.with_staging_auth.shutil.which", lambda _: "/bin/nebius")
    monkeypatch.setattr(
        subprocess,
        "run",
        lambda *a, **k: SimpleNamespace(returncode=0, stdout=json.dumps(next(responses))),
    )
    preflight(
        {"AWS_PROFILE": "test"},
        "123456789012",
        nebius_profile="test",
        nebius_project="project-good",
        nebius_image="image-good",
    )
    assert "Nebius auth verified" in capsys.readouterr().out
    monkeypatch.setattr(
        subprocess,
        "run",
        lambda args, **k: SimpleNamespace(
            returncode=0,
            stdout=json.dumps(token if "export-credentials" in args else {"Account": "wrong"}),
        ),
    )
    with pytest.raises(RuntimeError, match="account differs"):
        preflight({"AWS_PROFILE": "test"}, "123456789012")


def test_failed_auth_does_not_print_captured_secret(monkeypatch, capsys):
    monkeypatch.setattr(
        subprocess,
        "run",
        lambda *a, **k: SimpleNamespace(
            returncode=1, stdout="private-token", stderr="private-token"
        ),
    )
    with pytest.raises(RuntimeError, match="AWS auth preflight failed") as error:
        preflight({"AWS_PROFILE": "test"}, "123456789012")
    assert "private-token" not in str(error.value)
    assert "private-token" not in capsys.readouterr().out


def test_preflight_refuses_missing_temporary_token_before_sts(monkeypatch):
    calls = []

    def fake_run(args, **kwargs):
        calls.append(args)
        return SimpleNamespace(returncode=0, stdout='{"AccessKeyId":"fake-access"}')

    monkeypatch.setattr(subprocess, "run", fake_run)
    with pytest.raises(RuntimeError, match="temporary credentials are incomplete"):
        preflight({"AWS_PROFILE": "test"}, "123456789012")
    assert len(calls) == 1 and "export-credentials" in calls[0]
