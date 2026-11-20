"""Focused check for the S3.1 exit/cleanup sticking point: the test shell must be recognisable."""

import shutil
import subprocess
from pathlib import Path

import pytest

from infra.validation import s3_onboarding


def test_customer_shell_is_marked_and_carries_no_operator_secrets(tmp_path):
    env = {"PATH": "/usr/bin:/bin", "SEMA_APP_DSN": "postgres://secret", "HOME": str(tmp_path)}
    customer = s3_onboarding.customer_env(env, Path("/opt/sema/bin"), 1111, 2222, "sk_test")
    assert customer["PS1"].startswith("[sema-onboarding]")
    assert "SEMA_APP_DSN" not in customer
    assert customer["SEMA_API_URL"] == "http://127.0.0.1:1111"
    assert customer["SEMA_GATEWAY_URL"] == "ws://127.0.0.1:2222"
    assert customer["PATH"].startswith("/opt/sema/bin")
    # The exact shell the wrapper launches renders the marker from the environment. The
    # onboarding wrapper is macOS-oriented; a runner without zsh skips only this rendering.
    zsh = shutil.which("zsh")
    if zsh is None:
        pytest.skip("zsh is required to render the onboarding prompt")
    rendered = subprocess.run(
        [zsh, "-f", "-i", "-c", 'print -P -- "$PS1"'],
        env=customer,
        capture_output=True,
        text=True,
        timeout=10,
        check=True,
    ).stdout
    assert rendered.startswith("[sema-onboarding] ")
