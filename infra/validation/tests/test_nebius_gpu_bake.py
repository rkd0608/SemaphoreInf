"""The bake handles asynchronous completion and reconciles even unrecorded creates."""

import pytest
from nebius_gpu_bake import cleanup, inventory, wait_state
from staging_nebius import NebiusNotFound


def test_wait_state_polls_creating_then_ready_and_preserves_terminal_failure():
    rows = iter([{"status": {"state": "CREATING"}}, {"status": {"state": "READY"}}])
    sleeps = []
    assert (
        wait_state(lambda: next(rows), "READY", 10, clock=lambda: 0, sleep=sleeps.append)["status"][
            "state"
        ]
        == "READY"
    )
    assert sleeps == [3]
    with pytest.raises(RuntimeError, match="FAILED"):
        wait_state(lambda: {"status": {"state": "FAILED"}}, "READY", 10, clock=lambda: 0)
    with pytest.raises(TimeoutError):
        wait_state(
            lambda: pytest.fail("must not read after deadline"), "READY", 10, clock=lambda: 10
        )


class FakeCloud:
    """Provider listings retain foreign resources and expose the ambiguous create by label."""

    def __init__(self, *, deny_delete=False):
        self.calls = []
        self.deny_delete = deny_delete
        self.rows = {
            kind: [
                {"metadata": {"id": kind + "-owned", "labels": {"run": "r7img-test"}}},
                {"metadata": {"id": kind + "-foreign", "labels": {"run": "unrelated"}}},
            ]
            for kind in ("instance", "disk", "image", "security-group")
        }

    def __call__(self, *args):
        self.calls.append(args)
        _, kind, action, *_ = args
        if kind == "security-rule":
            if action == "list":
                assert "--all" in args
                group = args[args.index("--parent-id") + 1]
                if not any(r["metadata"]["id"] == group for r in self.rows["security-group"]):
                    raise NebiusNotFound(group)
                return {"items": []}
        if action == "list":
            assert "--all" in args
            return {"items": list(self.rows[kind])}
        if action == "delete":
            identity = args[args.index("--id") + 1]
            if self.deny_delete:
                raise RuntimeError("delete denied")
            self.rows[kind] = [r for r in self.rows[kind] if r["metadata"]["id"] != identity]
            return {}
        raise AssertionError(args)


def test_cleanup_finds_ambiguous_creates_by_label_and_keeps_only_the_qualified_image():
    cloud = FakeCloud()
    result = cleanup(
        cloud, {"project": "project", "run_id": "r7img-test"}, keep_image="image-owned"
    )
    assert result["verified_empty"]
    deleted = [a[a.index("--id") + 1] for a in cloud.calls if a[2] == "delete"]
    assert set(deleted) == {"instance-owned", "disk-owned", "security-group-owned"}
    assert all(
        any(r["metadata"]["id"].endswith("foreign") for r in rows) for rows in cloud.rows.values()
    )


def test_cleanup_failure_never_becomes_verified_even_if_a_later_read_succeeds():
    result = cleanup(FakeCloud(deny_delete=True), {"project": "project", "run_id": "r7img-test"})
    assert not result["verified_empty"]
    assert result["errors"] and result["remaining"]["instance"] == ["instance-owned"]
    with pytest.raises(RuntimeError, match="unconsumed page"):
        inventory(
            lambda *args: {"items": [], "next_page_token": "more"}, "project", "run", "instance"
        )
