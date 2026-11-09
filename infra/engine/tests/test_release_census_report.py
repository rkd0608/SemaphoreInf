"""One failed release census reports every refusing owner; outcome stays fail-closed (CPU only)."""

import ast
import asyncio
import logging
import re

import pytest

from infra.engine.tests.test_finished_model_state import talker as talker
from infra.engine.tests.test_idle_sampling_processors import sampling as sampling
from infra.engine.tests.test_idle_worker_feedback import feedback as feedback
from infra.engine.tests.test_scheduler_ownership import census as census
from infra.engine.tests.test_session_release import native as native
from infra.engine.tests.test_session_release import orchestrator as orchestrator
from infra.engine.tests.test_session_release import release as release
from infra.engine.tests.test_session_release import stage_native
from infra.engine.tests.test_session_release import worker as worker
from infra.engine.tests.test_session_release import worker_module as worker_module
from infra.engine.tests.test_state_inventory import inspection as inspection
from infra.engine.tests.test_vocoder_prompt_retirement import model as model
from infra.engine.tests.test_vocoder_prompt_retirement import seed


def reasons_of(exc_info) -> list[str]:
    message = str(exc_info.value)
    assert message.startswith("session_release:")
    return message[len("session_release:") :].split(";")


def test_single_refusal_keeps_its_historical_message(release):
    census = release.Census()
    census.check("kv_pool_policy", lambda: False)
    with pytest.raises(RuntimeError) as exc_info:
        census.close()
    assert str(exc_info.value) == "session_release:kv_pool_policy"
    release.Census().close()  # no refusal, no exception


def test_scheduler_census_reports_every_independent_owner_without_mutation(release, native):
    scheduler = stage_native(release, native, 2).scheduler
    scheduler.running = ["private-request"]
    scheduler._stream_audio = {"private-request": object()}
    scheduler.finished_req_ids_dict = {0: {"private-request"}}
    scheduler.kv_cache_manager.coordinator.single_type_managers[0].req_to_blocks[
        "private-request"
    ] = []
    with pytest.raises(RuntimeError) as exc_info:
        release.inspect_scheduler(native, ["private-request"])
    reasons = reasons_of(exc_info)
    for reason in (
        "owner_remaining:running",
        "owner_remaining:_stream_audio",
        "finished_output_ledger",
        "kv_request_mapping_remaining",
    ):
        assert reason in reasons
    assert len(reasons) == len(set(reasons))
    assert "private-request" not in str(exc_info.value)
    assert scheduler.running == ["private-request"] and scheduler.finished_req_ids_dict == {
        0: {"private-request"}
    }


def test_guarded_checks_do_not_run_on_a_malformed_owner(release, native):
    pool = native.scheduler.kv_cache_manager.block_pool
    pool.blocks = None  # schema refusal must not cascade into iteration errors
    with pytest.raises(RuntimeError) as exc_info:
        release.inspect_scheduler(native, ["private-request"])
    reasons = reasons_of(exc_info)
    assert "kv_pool_schema" in reasons
    assert not [r for r in reasons if r.startswith(("kv_null_block", "orphan_kv", "kv_free_page"))]


def test_refusal_text_never_echoes_values(release):
    assert release.refusal_reasons(
        "probe", KeyError("duplex-f6deba172fb94a0f8fd8f7563961f5d1")
    ) == ["probe:KeyError"]
    assert release.refusal_reasons(
        "probe", RuntimeError("route:f6deba172fb94a0f8fd8f7563961f5d1")
    ) == ["probe:RuntimeError"]
    assert release.refusal_reasons(
        "probe", RuntimeError("state_inventory_worker_report_limit")
    ) == ["probe:RuntimeError:state_inventory_worker_report_limit"]
    wrapped = Exception(
        "Call to omni_verify_session_owner_absence method failed: session_release:a_b;c:d=2"
    )
    assert release.refusal_reasons("", wrapped) == ["a_b", "c:d=2"]
    leaked = RuntimeError("session_release:owner_remaining:requests;request duplex-123 remains")
    assert release.refusal_reasons("", leaked) == ["owner_remaining:requests", "unparsed_refusal"]


def test_refusal_list_is_bounded_and_deduplicated(release):
    reasons = [f"owner_remaining:key{i}" for i in range(release.MAX_REFUSALS + 5)]
    message = release.refusal_message(reasons + reasons[:3])
    parts = message[len("session_release:") :].split(";")
    assert len(parts) == release.MAX_REFUSALS + 1 and parts[-1] == "more=5"


def _declared_reason_literals(path) -> set[str]:
    """Reason literals and declared owner names used by the release census modules."""
    tree = ast.parse(path.read_text())
    # Module-level pins (model revision, profile digest) are values, not reasons.
    pins = {
        id(n.value)
        for n in tree.body
        if isinstance(n, ast.Assign) and isinstance(n.value, ast.Constant)
    }
    reasons, names = set(), set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Call):
            func = node.func
            name = func.attr if isinstance(func, ast.Attribute) else getattr(func, "id", None)
            if name == "require" and len(node.args) > 1 and isinstance(node.args[1], ast.Constant):
                reasons.add(node.args[1].value)
            if name == "check" and node.args and isinstance(node.args[0], ast.Constant):
                reasons.add(node.args[0].value)
        if isinstance(node, ast.Constant) and type(node.value) is str and id(node) not in pins:
            if re.fullmatch(r"_?[a-z][a-z0-9_]*", node.value):
                names.add(node.value)
    return reasons | {f"owner_{kind}:{n}" for n in names for kind in ("schema", "remaining")}


def test_every_declared_reason_survives_rpc_parsing(source, release):
    literals = set()
    for path in ("vllm_omni/engine/session_release.py", "vllm_omni/worker/session_release.py"):
        literals |= _declared_reason_literals(source / path)
    assert "finished_output_ledger" in literals and "owner_remaining:_states" in literals
    rejected = sorted(r for r in literals if type(r) is str and not release._REFUSAL.fullmatch(r))
    assert rejected == []


def test_worker_census_reports_every_model_owner(worker_module, worker):
    worker.vllm_config.model_config.stage_id = 2
    worker.model_runner.model = worker.models[2]
    seed(worker.models[2])
    worker.retire_finished_session_owners(["finished"])
    vocoder = worker.models[2]
    vocoder._states["finished"] = object()
    vocoder._prefetch_pins["finished"] = object()
    vocoder.backend.hift_graph_wrapper = object()
    with pytest.raises(RuntimeError) as exc_info:
        worker.verify_session_owner_absence(["finished"], {"generation": "one"})
    reasons = reasons_of(exc_info)
    for reason in (
        "owner_remaining:_states",
        "owner_remaining:_prefetch_pins",
        "vocoder_graph_owner:hift_graph_wrapper",
    ):
        assert reason in reasons
    assert "finished" in vocoder._states  # observation never clears an owner


def _assert_held(owner):
    assert owner.session_manager._state_barrier_session == "session"
    assert "session" in owner.session_manager._closing
    for pool in owner.stage_pools:
        assert all(
            c.kwargs.get("method") != "resume_scheduler"
            for c in pool.collective_rpc.await_args_list
        )


def test_orchestrator_observes_every_stage_before_refusing(release, orchestrator, caplog):
    owner, rid, calls = orchestrator
    originals = [pool.clients[0].call_utility_async.side_effect for pool in owner.stage_pools]

    def failing(stage, failures):
        async def call(method, *args):
            if method in failures:
                raise Exception(
                    f"Call to {method} method failed: session_release:{failures[method]}"
                )
            return await originals[stage](method, *args)

        return call

    owner.stage_pools[0].clients[0].call_utility_async.side_effect = failing(
        0, {"omni_retire_finished_session_owners": "finished_output_ledger"}
    )
    owner.stage_pools[2].clients[0].call_utility_async.side_effect = failing(
        2, {"omni_verify_session_owner_absence": "owner_remaining:_states;client_output_queue"}
    )
    with caplog.at_level(logging.ERROR), pytest.raises(RuntimeError) as exc_info:
        asyncio.run(release.verify_orchestrator(owner, "session", [rid]))
    reasons = reasons_of(exc_info)
    assert reasons == [
        "stage0:retire:finished_output_ledger",
        "stage2:owner_remaining:_states",
        "stage2:client_output_queue",
    ]
    # Every stage was retired and observed twice despite earlier refusals.
    assert [s for s, m in calls if m == "omni_retire_finished_session_owners"] == [1, 2]
    assert [s for s, m in calls if m == "omni_verify_session_owner_absence"] == [0, 1, 0, 1]
    _assert_held(owner)
    logged = [
        r.getMessage() for r in caplog.records if "session_release_census_refused" in r.getMessage()
    ]
    assert logged == ["session_release_census_refused: " + ";".join(reasons)]


def test_second_pass_refusal_is_labelled_only_when_new(release, orchestrator):
    owner, rid, _calls = orchestrator
    original = owner.stage_pools[1].clients[0].call_utility_async.side_effect
    seen = {"verify": 0}

    async def late(method, *args):
        if method == "omni_verify_session_owner_absence":
            seen["verify"] += 1
            if seen["verify"] == 2:
                raise RuntimeError("session_release:scheduler_connector_inbox")
        return await original(method, *args)

    owner.stage_pools[1].clients[0].call_utility_async.side_effect = late
    with pytest.raises(RuntimeError) as exc_info:
        asyncio.run(release.verify_orchestrator(owner, "session", [rid]))
    assert reasons_of(exc_info) == ["pass2:stage1:scheduler_connector_inbox"]
    _assert_held(owner)


def test_ownership_change_still_stops_the_census_immediately(release, orchestrator, caplog):
    owner, rid, calls = orchestrator
    original = owner.stage_pools[0].clients[0].call_utility_async.side_effect

    async def change(method, *args):
        if method == "omni_retire_finished_session_owners":
            owner.session_manager._closing["session"] = object()
        return await original(method, *args)

    owner.stage_pools[0].clients[0].call_utility_async.side_effect = change
    with caplog.at_level(logging.ERROR), pytest.raises(RuntimeError, match=r"owner_changed"):
        asyncio.run(release.verify_orchestrator(owner, "session", [rid]))
    assert [s for s, m in calls if m == "omni_retire_finished_session_owners"] == [0]
    assert any("incomplete" in r.getMessage() for r in caplog.records)
    for pool in owner.stage_pools:
        assert all(
            c.kwargs.get("method") != "resume_scheduler"
            for c in pool.collective_rpc.await_args_list
        )
