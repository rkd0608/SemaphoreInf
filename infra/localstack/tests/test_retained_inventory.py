"""Provider inventory exhausts pages and never mistakes partial scope for full cleanup."""

import hashlib
import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import retained_inventory as inventory


def runner(aws):
    return SimpleNamespace(
        aws=aws, inputs={"account_id": "123"}, run_id="s5-test", region="eu-north-1"
    )


def empty(*args, **kwargs):
    if args[0] == "sts":
        return json.dumps({"Account": "123"})
    if args[0] == "resourcegroupstaggingapi":
        return '{"ResourceTagMappingList":[]}'
    return json.dumps({next(key for op, key in inventory.EC2.values() if op == args[1]): []})


def test_inventory_uses_native_pages_and_preserves_whole_records(tmp_path):
    calls = []

    def aws(*args, **kwargs):
        calls.append(args)
        if args[1] == "describe-volumes":
            if "--next-token" not in args:
                return json.dumps(
                    {"Volumes": [{"VolumeId": "vol-one", "Size": 120}], "NextToken": "next"}
                )
            return json.dumps({"Volumes": [{"VolumeId": "vol-two", "Size": 40}]})
        return empty(*args, **kwargs)

    directory = tmp_path / "inventory"
    result = inventory.collect_inventory(runner(aws), directory)
    assert result["searched_categories_complete"] and not result["full_retained_inventory_verified"]
    assert result["categories"]["volumes"]["records"][1]["VolumeId"] == "vol-two"
    assert len([c for c in calls if c[1] == "describe-volumes"]) == 2
    for path, digest in result["raw_sha256"].items():
        assert hashlib.sha256((directory / path).read_bytes()).hexdigest() == digest
    assert json.loads((directory / "volumes-0.json").read_bytes())["Volumes"][0]["Size"] == 120


@pytest.mark.parametrize("fault", ["auth", "identity", "token", "missing"])
def test_failed_or_incomplete_calls_never_report_complete_inventory(tmp_path, fault):
    calls = []

    def aws(*args, **kwargs):
        calls.append(args)
        if args[0] == "sts" and fault == "identity":
            return '{"Account":"foreign"}'
        if args[0] == "resourcegroupstaggingapi":
            if fault == "auth":
                raise RuntimeError("AccessDenied: inventory forbidden")
            if fault == "token":
                return '{"ResourceTagMappingList":[],"PaginationToken":"repeated"}'
            if fault == "missing":
                return "{}"
        return empty(*args, **kwargs)

    result = inventory.collect_inventory(runner(aws), tmp_path / "inventory")
    assert result["errors"] and not result["full_retained_inventory_verified"]
    assert not result.get("searched_categories_complete", False)
    assert not any(c[0] == "ec2" for c in calls)


def test_nebius_inventory_is_project_and_run_scoped_and_rejects_partial_all(tmp_path):
    run = runner(empty)
    run.inputs["nebius"] = {"project": "project-test"}
    calls = []

    def nebius(*args, **kwargs):
        calls.append(args)
        return {"items": [], "next_page_token": "unfinished"}

    result = inventory.collect_inventory(run, tmp_path / "inventory", nebius_cli=nebius)
    assert result["errors"][-1]["category"] == "nebius_instance"
    assert calls[0] == ("compute", "instance", "list", "--parent-id", "project-test", "--all")
    assert not result["searched_categories_complete"]


@pytest.mark.parametrize("present", [True, False])
def test_raw_controls_are_joined_by_id_even_with_different_run_labels(tmp_path, present):
    run = runner(empty)
    run.inputs["nebius"] = {"project": "project-test"}
    run.plan = {"plan28_dispatch": {"raw_controls": {"bench-llm": {"resource_id": "raw-control"}}}}

    def nebius(*args, **kwargs):
        if args[1] == "instance" and present:
            return {
                "items": [
                    {
                        "metadata": {
                            "id": "raw-control",
                            "labels": {"semaphore-cluster": "different-run"},
                        }
                    }
                ]
            }
        return {"items": []}

    result = inventory.collect_inventory(run, tmp_path / "inventory", nebius_cli=nebius)
    assert result["searched_categories_complete"] == present
    if present:
        assert result["categories"]["nebius_instance"]["records"] == []
        assert (
            result["categories"]["raw_controls"]["records"]["bench-llm"]["metadata"]["id"]
            == "raw-control"
        )
    else:
        assert "raw control" in result["errors"][-1]["error"]


@pytest.mark.parametrize("fault", [None, "scope", "page", "symlink"])
def test_closeout_rehashes_pages_and_rejects_scope_or_content_drift(tmp_path, fault):
    root = tmp_path / "work"
    root.mkdir()
    report = inventory.collect_inventory(runner(empty), root / "retained-inventory")
    plan = {"inputs": {"run_id": "s5-test", "account_id": "123", "region": "eu-north-1"}}
    result = {"teardown": {"provider_inventory": report}}
    if fault == "scope":
        plan["inputs"]["region"] = "other"
    if fault == "page":
        (root / "retained-inventory/volumes-0.json").write_text("{}")
    if fault == "symlink":
        page = root / "retained-inventory/volumes-0.json"
        outside = tmp_path / "outside.json"
        outside.write_bytes(page.read_bytes())
        page.unlink()
        page.symlink_to(outside)
    if fault:
        with pytest.raises(ValueError):
            inventory.inventory_receipt(plan, result, root)
    else:
        receipt = inventory.inventory_receipt(plan, result, root)
        assert receipt["status"] == "scoped-complete"
        assert not receipt["full_retained_inventory_verified"]
