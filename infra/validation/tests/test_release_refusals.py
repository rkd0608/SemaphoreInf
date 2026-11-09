"""The GPU report carries every native-release refusal from one run, value-free."""

from infra.validation import checkpoint_job

ENGINE_LINE = (
    "\x1b[0;36m(APIServer pid=13)\x1b[0;0m \x1b[31mERROR\x1b[0m \x1b[90m11-07 20:14:13\x1b[0m "
    "\x1b[90m[session_release.py:480]\x1b[0m session_release_census_refused: {}"
)


def test_last_census_line_becomes_a_structured_reason_list():
    log = "\n".join(
        [
            "INFO startup",
            ENGINE_LINE.format("stage0:retire:old_reason"),
            ENGINE_LINE.format(
                "stage0:retire:finished_output_ledger;stage2:owner_remaining:_states;"
                "pass2:stage1:scheduler_connector_inbox;stage1:worker:RuntimeError;more=3"
            ),
            "INFO shutdown",
        ]
    )
    assert checkpoint_job.release_refusals(log) == [
        "stage0:retire:finished_output_ledger",
        "stage2:owner_remaining:_states",
        "pass2:stage1:scheduler_connector_inbox",
        "stage1:worker:RuntimeError",
        "more=3",
    ]


def test_absent_or_value_bearing_lines_never_leak_text():
    assert checkpoint_job.release_refusals("INFO nothing to see") == []
    line = ENGINE_LINE.format(
        "stage0:owner_remaining:requests;request duplex-f6deba172fb94a0f remains"
    )
    assert checkpoint_job.release_refusals(line) == [
        "stage0:owner_remaining:requests",
        "unparsed_refusal",
    ]
    many = ENGINE_LINE.format(";".join(f"stage0:owner_remaining:key{i}" for i in range(60)))
    assert len(checkpoint_job.release_refusals(many)) == 40
