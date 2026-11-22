"""Run staging tools with one refreshable AWS login and explicit Nebius preflight."""

import argparse
import json
import os
import re
import shlex
import shutil
import subprocess
import tempfile
from pathlib import Path

CREDENTIAL_ENV = (
    "AWS_ACCESS_KEY_ID",
    "AWS_SECRET_ACCESS_KEY",
    "AWS_SESSION_TOKEN",
    "AWS_SECURITY_TOKEN",
    "AWS_ROLE_ARN",
    "AWS_WEB_IDENTITY_TOKEN_FILE",
    "AWS_ROLE_SESSION_NAME",
    "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
    "AWS_CONTAINER_CREDENTIALS_FULL_URI",
)


def bridge_environment(profile, region, directory, *, environ=None, aws=None):
    """Write only credential-process configuration; credential values stay in SDK pipes."""
    env = dict(os.environ if environ is None else environ)
    if not re.fullmatch(r"[A-Za-z0-9_.-]+", profile):
        raise ValueError("invalid AWS profile name")
    if not re.fullmatch(r"[a-z0-9-]+", region):
        raise ValueError("invalid AWS region")
    aws = aws or shutil.which("aws")
    if not aws:
        raise ValueError("AWS CLI is not installed")
    source = env.get(
        "SEMA_AWS_SOURCE_CONFIG", env.get("AWS_CONFIG_FILE", str(Path.home() / ".aws/config"))
    )
    command = ["/usr/bin/env"]
    for name in CREDENTIAL_ENV:
        env.pop(name, None)
        command += ["-u", name]
    command += [
        f"AWS_CONFIG_FILE={source}",
        aws,
        "configure",
        "export-credentials",
        "--profile",
        profile,
        "--format",
        "process",
    ]
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    fd, path = tempfile.mkstemp(prefix="aws-login-bridge-", suffix=".ini", dir=directory)
    bridge_profile = "sema-login-bridge-" + profile
    section = "profile " + bridge_profile
    with os.fdopen(fd, "w") as stream:
        stream.write(
            f"[{section}]\nregion = {region}\ncredential_process = {shlex.join(command)}\n"
        )
    env.update(
        AWS_CONFIG_FILE=path,
        AWS_PROFILE=bridge_profile,
        AWS_REGION=region,
        AWS_DEFAULT_REGION=region,
        AWS_EC2_METADATA_DISABLED="true",
        SEMA_AWS_SOURCE_CONFIG=source,
        SEMA_AWS_LOGIN_PROFILE=profile,
    )
    return env


def preflight(
    env, expected_account, *, nebius_profile=None, nebius_image=None, nebius_project=None
):
    """Check actual caller/image access; never print credentials or exporter output."""
    login_profile = env.get("SEMA_AWS_LOGIN_PROFILE", env["AWS_PROFILE"])
    exported = subprocess.run(
        [
            "aws",
            "configure",
            "export-credentials",
            "--profile",
            env["AWS_PROFILE"],
            "--format",
            "process",
        ],
        env=env,
        capture_output=True,
        text=True,
        timeout=30,
    )
    if exported.returncode:
        raise RuntimeError("AWS auth preflight failed: temporary credential export rejected")
    credentials = json.loads(exported.stdout)
    if not all(
        credentials.get(key)
        for key in ("AccessKeyId", "SecretAccessKey", "SessionToken", "Expiration")
    ):
        raise RuntimeError("AWS auth preflight failed: temporary credentials are incomplete")
    del credentials, exported
    result = subprocess.run(
        ["aws", "sts", "get-caller-identity", "--output", "json"],
        env=env,
        capture_output=True,
        text=True,
        timeout=45,
    )
    if result.returncode:
        raise RuntimeError(
            f"AWS auth preflight failed; refresh aws login --profile {login_profile}"
        )
    caller = json.loads(result.stdout)
    if caller.get("Account") != expected_account:
        raise RuntimeError("AWS account differs from the frozen staging plan")
    print(
        f"AWS auth verified: account {caller['Account']} via refreshable credential_process",
        flush=True,
    )
    if nebius_image:
        cli = shutil.which("nebius")
        if not cli or not nebius_profile or not nebius_project:
            raise RuntimeError("Nebius image preflight requires CLI, profile and project")
        result = subprocess.run(
            [
                cli,
                "compute",
                "image",
                "get",
                "--id",
                nebius_image,
                "--profile",
                nebius_profile,
                "--format",
                "json",
            ],
            env=env,
            capture_output=True,
            text=True,
            timeout=45,
        )
        if result.returncode:
            raise RuntimeError(f"Nebius image auth preflight failed for profile {nebius_profile}")
        image = json.loads(result.stdout)
        if (
            image.get("metadata", {}).get("parent_id") != nebius_project
            or image.get("status", {}).get("state") != "READY"
        ):
            raise RuntimeError("Nebius image is not READY in the frozen project")
        print(
            f"Nebius auth verified: profile {nebius_profile}, image {nebius_image} READY",
            flush=True,
        )


def main():
    """Preflight or exec a staging command, preserving its TTY and signal handling."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--profile", required=True)
    parser.add_argument("--region", default="us-east-1")
    parser.add_argument("--expected-account", required=True)
    parser.add_argument("--state-dir", type=Path, required=True)
    parser.add_argument("--nebius-profile")
    parser.add_argument("--nebius-image")
    parser.add_argument("--nebius-project")
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    env = bridge_environment(args.profile, args.region, args.state_dir)
    preflight(
        env,
        args.expected_account,
        nebius_profile=args.nebius_profile,
        nebius_image=args.nebius_image,
        nebius_project=args.nebius_project,
    )
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if command:
        # No parent wrapper intercepts signals: the staging process retains stdin and cleanup.
        os.execvpe(command[0], command, env)


if __name__ == "__main__":
    main()
