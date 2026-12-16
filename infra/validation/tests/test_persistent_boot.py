"""Permanent environments rerun each host's bootstrap at boot and on release."""

import staging_boot


def test_persistent_boot_keeps_inputs_but_not_one_time_checks():
    env = {"RUN_ID": "prod", "AGENT_SHA256": "a" * 64, "VERIFY_DATABASE_SETTINGS": "1"}
    command = staging_boot.persistent_boot(env, "#!/bin/sh\necho role\n")
    assert f">{staging_boot.BOOT_ENV}" in command
    persisted = command.split(f"printf '%s' ", 1)[1].split(f" >{staging_boot.BOOT_ENV}")[0]
    assert "AGENT_SHA256" in persisted and "VERIFY_DATABASE_SETTINGS" not in persisted
    assert "export VERIFY_DATABASE_SETTINGS=1" in command
    assert f"systemctl enable {staging_boot.BOOT_UNIT}" in command
    assert command.rstrip().endswith(f"/bin/sh {staging_boot.BOOT_SCRIPT}")
    assert "echo role" in command


def test_persistent_boot_refuses_its_own_delimiter():
    import pytest

    with pytest.raises(ValueError):
        staging_boot.persistent_boot({}, "SEMAFORE_BOOT_SCRIPT_END\n")
