"""The release rollout command installs the current role script and the new agent hash."""

import importlib.util
import sys
from pathlib import Path

SPEC = importlib.util.spec_from_file_location(
    "semafore_deploy", Path(__file__).resolve().parents[1] / "semafore_deploy.py")
deploy = importlib.util.module_from_spec(SPEC)
sys.modules["semafore_deploy"] = deploy
SPEC.loader.exec_module(deploy)


def test_roll_command_installs_role_script_then_reruns_bootstrap():
    command = deploy.roll_command("relay", "b" * 64)
    script = (deploy.ROOT / "infra/staging/turn-bootstrap.sh").read_text().rstrip("\n")
    assert script in command
    assert command.index("cat >/opt/semaphore-boot/bootstrap.sh") < command.index("AGENT_SHA256=" + "b" * 64)
    assert command.rstrip().endswith("systemctl start sema-bootstrap.service")


def test_roll_command_uses_service_script_for_service_roles():
    script = (deploy.ROOT / "infra/staging/service-bootstrap.sh").read_text().rstrip("\n")
    for name in ("api", "controller", "gateway-a"):
        assert script in deploy.roll_command(name, "c" * 64)
