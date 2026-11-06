"""Exercise the actual private native message types with their real msgspec codec."""

import ast
import sys
import types
from typing import Literal

import pytest

msgspec = pytest.importorskip("msgspec", reason="use the pinned engine CPU test environment")


def load_types(source, monkeypatch):
    name = "native_state_messages_under_test"
    module = types.ModuleType(name)
    module.__dict__.update({"msgspec": msgspec, "Literal": Literal})
    monkeypatch.setitem(sys.modules, name, module)
    base = ast.parse((source / "vllm_omni/engine/messages.py").read_text())
    selected = [
        n for n in base.body if isinstance(n, ast.ClassDef) and n.name == "EngineQueueMessage"
    ]
    tree = ast.parse((source / "vllm_omni/engine/duplex/messages.py").read_text())
    selected.extend(
        n
        for n in tree.body
        if isinstance(n, ast.ClassDef)
        and n.name
        in {
            "InspectDuplexSessionMessage",
            "QueryDuplexSessionStateMessage",
            "QuiesceDuplexSessionMessage",
            "ResumeDuplexGenerationMessage",
        }
    )
    body = ast.Module(
        body=[
            ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
            *selected,
        ],
        type_ignores=[],
    )
    exec(
        compile(ast.fix_missing_locations(body), str(source / "native_messages.py"), "exec"),
        module.__dict__,
    )
    return module


def test_native_control_messages_are_typed_and_reject_extra_fields(source, monkeypatch):
    module = load_types(source, monkeypatch)
    for cls, extra in [
        (module.InspectDuplexSessionMessage, {}),
        (module.QueryDuplexSessionStateMessage, {}),
        (
            module.QuiesceDuplexSessionMessage,
            {"expected_state_generation": 0, "operation_id": "a" * 32},
        ),
        (module.ResumeDuplexGenerationMessage, {"state_generation": 1, "operation_id": "a" * 32}),
    ]:
        message = cls(
            control_id="control", session_id="native", expected_lease_generation=7, **extra
        )
        data = msgspec.json.encode(message)
        decoded = msgspec.json.decode(data, type=cls)
        assert decoded.session_id == "native" and decoded.expected_lease_generation == 7
        raw = msgspec.json.decode(data)
        raw["unexpected_checkpoint_permission"] = True
        with pytest.raises(msgspec.ValidationError):
            msgspec.json.decode(msgspec.json.encode(raw), type=cls)
        raw.pop("unexpected_checkpoint_permission")
        raw["expected_lease_generation"] = True
        with pytest.raises(msgspec.ValidationError):
            msgspec.json.decode(msgspec.json.encode(raw), type=cls)
