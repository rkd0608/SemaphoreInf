"""Run a paid-run command with refreshable temporary AWS credentials from a profile.

The command sees a private `credential_process` profile, so long runs refresh the source
profile's temporary credentials without writing them to disk. Usage:

    AWS_PROFILE=<source profile> python3 aws_profile_launch.py <command> [args...]

The command owns its own cleanup. On Ctrl-C the terminal interrupts the whole foreground
process group, so the command is already told to stop. This launcher must then wait for it to
finish its teardown, never kill it (2026-11-17 W0: `subprocess.run` killed the runner mid-teardown).
"""

import json
import os
import shlex
import signal
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

CREDENTIAL_VARIABLES = (
    "AWS_ACCESS_KEY_ID",
    "AWS_SECRET_ACCESS_KEY",
    "AWS_SESSION_TOKEN",
    "AWS_SECURITY_TOKEN",
    "AWS_DEFAULT_PROFILE",
)


def supervise(argv: list[str], env: dict[str, str]) -> int:
    """Run argv to completion and return its exit status.

    Terminal interrupts (SIGINT, SIGQUIT, SIGHUP) reach the child directly, so the launcher
    ignores them and keeps waiting. A SIGTERM aimed at the launcher alone is forwarded.
    """
    ignored = (signal.SIGINT, signal.SIGQUIT, signal.SIGHUP)
    previous = {number: signal.signal(number, signal.SIG_IGN) for number in ignored}
    try:
        child = subprocess.Popen(argv, env=env)
    except BaseException:
        for number, handler in previous.items():
            signal.signal(number, handler)
        raise

    def forward(number, _frame):
        if child.poll() is None:
            child.send_signal(number)

    previous[signal.SIGTERM] = signal.signal(signal.SIGTERM, forward)
    try:
        while True:
            try:
                return child.wait()
            except InterruptedError:
                continue
    finally:
        for number, handler in previous.items():
            signal.signal(number, handler)


def export_credentials() -> None:
    """Act as the private profile's credential_process for the source profile."""
    env = dict(os.environ)
    env["AWS_CONFIG_FILE"] = env["W0_AWS_SOURCE_CONFIG"]
    source = env.pop("W0_AWS_SOURCE_PROFILE")
    env.pop("AWS_PROFILE", None)
    env.pop("AWS_DEFAULT_PROFILE", None)
    os.execvpe(
        "aws",
        ["aws", "configure", "export-credentials", "--profile", source, "--format", "process"],
        env,
    )


def main(argv: list[str]) -> int:
    """Check the source profile yields temporary credentials, then supervise the command."""
    if argv == ["--export"]:
        export_credentials()
    if not argv:
        sys.exit("usage: AWS_PROFILE=<profile> aws_profile_launch.py <command> [args...]")
    source = os.environ["AWS_PROFILE"]
    source_config = os.environ.get("AWS_CONFIG_FILE", str(Path.home() / ".aws/config"))
    with TemporaryDirectory(prefix="sema-w0-credentials-") as scratch:
        config = Path(scratch) / "config"
        process = shlex.join([sys.executable, str(Path(__file__).resolve()), "--export"])
        config.write_text(
            f"[profile w0-refresh]\nregion = us-east-1\ncredential_process = {process}\n"
        )
        env = {key: value for key, value in os.environ.items() if key not in CREDENTIAL_VARIABLES}
        env.update(
            AWS_PROFILE="w0-refresh",
            AWS_CONFIG_FILE=str(config),
            W0_AWS_SOURCE_PROFILE=source,
            W0_AWS_SOURCE_CONFIG=str(Path(source_config).expanduser().resolve()),
        )
        probe = subprocess.run(
            [
                "aws",
                "configure",
                "export-credentials",
                "--profile",
                "w0-refresh",
                "--format",
                "process",
            ],
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
            check=False,
        )
        if probe.returncode or not json.loads(probe.stdout or "{}").get("SessionToken"):
            sys.exit(
                "The AWS profile did not return temporary credentials. "
                "Sign in with that profile first."
            )
        return supervise(argv, env)


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
