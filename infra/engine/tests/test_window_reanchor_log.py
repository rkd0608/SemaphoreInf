"""Stage-0 duplex window compaction leaves one value-free log line (Gate A observability)."""

import ast

WINDOW = "vllm_omni/model_executor/models/minicpmo_4_5/duplex/window_kv.py"
MARKER = "MiniCPM-o duplex window reanchored"


def _method(tree, name):
    return next(n for n in ast.walk(tree) if isinstance(n, ast.FunctionDef) and n.name == name)


def test_each_applied_reanchor_logs_only_integer_counters(source):
    # infra/validation/checkpoint_continuous.REANCHOR_MARKER counts these lines; the
    # installed-image canary asserts the same marker is present in this module.
    tree = ast.parse((source / WINDOW).read_text())
    assert any(
        isinstance(n, ast.Assign)
        and [t.id for t in n.targets if isinstance(t, ast.Name)] == ["logger"]
        for n in tree.body
    )
    method = _method(tree, "apply_session_window")
    calls = [
        c
        for c in ast.walk(method)
        if isinstance(c, ast.Call)
        and isinstance(c.func, ast.Attribute)
        and c.func.attr == "info"
        and c.args
        and isinstance(c.args[0], ast.Constant)
        and str(c.args[0].value).startswith(MARKER)
    ]
    assert len(calls) == 1
    call = calls[0]
    assert call.args[0].value == MARKER + ": count=%d delta=%d"
    assert [ast.unparse(a) for a in call.args[1:]] == ["reanchor_count", "plan.delta"]
    # Logged only after the compaction was applied and the count advanced.
    assigns = [
        n.lineno
        for n in ast.walk(method)
        if isinstance(n, ast.Assign)
        and any(ast.unparse(t) == "session._minicpmo45_reanchor_count" for t in n.targets)
    ]
    assert assigns and call.lineno > max(assigns)
