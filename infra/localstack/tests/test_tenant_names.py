"""Tenant B's app name must be unique per attempt: app names are unique platform-wide."""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "validation"))
import workloads  # noqa: E402


def test_a_first_attempt_keeps_the_plain_tenant_b_name():
    assert workloads.tenant_b_app("tenants") == "tenantb"


def test_a_rerun_gives_tenant_b_the_same_attempt_suffix_as_tenant_a():
    assert workloads.tenant_b_app("tenantsrbe2fbaa8") == "tenantbrbe2fbaa8"
    assert workloads.tenant_b_app("tenantsr2") == "tenantbr2"
    assert workloads.tenant_b_app("tenantsrbe2fbaa8") != workloads.tenant_b_app("tenantsr36f15c4d")


def test_tenant_b_names_fit_the_app_name_bound():
    assert len(workloads.tenant_b_app("tenants" + "x" * 30)) == 20


def _run(name, app):
    from types import SimpleNamespace

    return SimpleNamespace(name=name, app=app)


def test_a_companion_app_keeps_its_plain_name_on_a_first_attempt():
    assert workloads.companion_app(_run("cm-05-orgs", "cm05orgs"), "cm05b") == "cm05b"
    assert workloads.companion_app(_run("archive", "archive"), "toarchive") == "toarchive"


def test_a_companion_app_is_unique_per_rerun():
    first = workloads.companion_app(_run("cm-05-orgs", "cm05orgsr1a2b3c4d"), "cm05b")
    second = workloads.companion_app(_run("cm-05-orgs", "cm05orgsr9f8e7d6c"), "cm05b")
    assert first != second and first != "cm05b"
    assert first.startswith("cm05br") and len(first) <= 20
