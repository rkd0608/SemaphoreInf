"""Require an explicitly selected, pinned source checkout for engine source checks."""

import importlib.util
import os
import subprocess
import sys
from pathlib import Path

import pytest


@pytest.fixture(autouse=True)
def deferred_settlement_module(monkeypatch):
    value = os.environ.get("SEMA_ENGINE_SOURCE")
    if not value:
        return None
    source = Path(value)
    release_name = "vllm_omni.engine.session_release"
    release_spec = importlib.util.spec_from_file_location(
        release_name, source / "vllm_omni/engine/session_release.py"
    )
    release = importlib.util.module_from_spec(release_spec)
    monkeypatch.setitem(sys.modules, release_name, release)
    release_spec.loader.exec_module(release)
    name = "vllm_omni.worker.deferred_settlement"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/deferred_settlement.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def source():
    value = os.environ.get("SEMA_ENGINE_SOURCE")
    if not value:
        pytest.skip("set SEMA_ENGINE_SOURCE to the pinned patched engine checkout")
    root = Path(value)
    actual = subprocess.check_output(["git", "-C", str(root), "rev-parse", "HEAD"], text=True)
    assert actual.strip() == "5917730a4b02aedb44d374173cdc1b10484ccd52"
    return root


@pytest.fixture
def vllm_source():
    """Use the exact reviewed dependency source; this does not attest an image wheel."""
    value = os.environ.get("SEMA_VLLM_SOURCE")
    if not value:
        pytest.skip("set SEMA_VLLM_SOURCE to the reviewed vLLM v0.32.0 checkout")
    path = Path(value).resolve()
    commit = subprocess.check_output(
        ["git", "-C", str(path), "rev-parse", "HEAD"], text=True
    ).strip()
    assert commit == "5df63a7203cdb9328d824a27b682e77c7b9928be"
    return path


@pytest.fixture
def barrier_module(source):
    spec = importlib.util.spec_from_file_location(
        "native_barrier_under_test", source / "vllm_omni/engine/duplex/session/quiesce.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def output_ownership(source, vllm_source, monkeypatch):
    """Load the real output contract and ownership module, without vLLM initialization."""
    from abc import ABC, abstractmethod

    from infra.engine.tests.test_state_inventory import ast_module

    ast_module(
        vllm_source,
        "vllm/v1/outputs.py",
        {"ModelRunnerOutput", "AsyncModelRunnerOutput"},
        "vllm.v1.outputs",
        monkeypatch,
        scope={"ABC": ABC, "abstractmethod": abstractmethod},
    )
    spec = importlib.util.spec_from_file_location(
        "output_ownership_under_test", source / "vllm_omni/worker/async_output_ownership.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module
