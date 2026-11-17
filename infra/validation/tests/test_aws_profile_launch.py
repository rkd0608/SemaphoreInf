"""The paid-run launcher must let its command finish teardown after Ctrl-C.

Each test starts the launcher in its own process group, as a terminal does, and interrupts the
whole group the way Ctrl-C does. The child stands in for the W0 runner: it reports ready, then
on interrupt takes a moment to "tear down" before writing a marker and exiting.
"""

import os
import signal
import subprocess
import sys
import time
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]

CHILD = """
import signal, sys, time
from pathlib import Path
work = Path(sys.argv[1])
interrupts = []
def interrupted(number, _frame):
    interrupts.append(number)
signal.signal(signal.SIGINT, interrupted)
signal.signal(signal.SIGTERM, interrupted)
(work / "ready").write_text("ready")
while not interrupts:
    time.sleep(0.02)
time.sleep(1.0)  # teardown takes a while; a second Ctrl-C may arrive meanwhile
(work / "torn-down").write_text(",".join(str(n) for n in interrupts))
sys.exit(7)
"""

SUPERVISOR = """
import sys
sys.path.insert(0, sys.argv[1])
from aws_profile_launch import supervise
raise SystemExit(supervise([sys.executable, "-c", sys.argv[2], sys.argv[3]], dict()))
"""


def start(tmp_path: Path) -> subprocess.Popen:
    launcher = subprocess.Popen(
        [sys.executable, "-c", SUPERVISOR, str(HERE), CHILD, str(tmp_path)],
        start_new_session=True,
    )
    deadline = time.monotonic() + 10
    while not (tmp_path / "ready").exists():
        if time.monotonic() > deadline or launcher.poll() is not None:
            launcher.kill()
            pytest.fail("the child never started")
        time.sleep(0.02)
    return launcher


def finish(launcher: subprocess.Popen) -> int:
    try:
        return launcher.wait(timeout=10)
    finally:
        if launcher.poll() is None:
            os.killpg(launcher.pid, signal.SIGKILL)


def test_ctrl_c_lets_the_command_finish_its_teardown(tmp_path):
    launcher = start(tmp_path)
    os.killpg(launcher.pid, signal.SIGINT)
    assert finish(launcher) == 7
    assert (tmp_path / "torn-down").read_text() == str(int(signal.SIGINT))


def test_a_second_ctrl_c_during_teardown_still_waits(tmp_path):
    launcher = start(tmp_path)
    os.killpg(launcher.pid, signal.SIGINT)
    time.sleep(0.3)
    os.killpg(launcher.pid, signal.SIGINT)
    assert finish(launcher) == 7
    assert (tmp_path / "torn-down").exists()


def test_sigterm_to_the_launcher_is_forwarded_and_awaited(tmp_path):
    launcher = start(tmp_path)
    os.kill(launcher.pid, signal.SIGTERM)
    assert finish(launcher) == 7
    assert (tmp_path / "torn-down").read_text() == str(int(signal.SIGTERM))
