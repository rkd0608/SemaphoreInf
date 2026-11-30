"""Frozen rate/meter compilation with full resource coverage and no synthetic zero gaps."""

import copy
import json
import subprocess
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import cost_inventory as inventory


def stamp(seconds):
    return (datetime(2026, 11, 30, tzinfo=UTC) + timedelta(seconds=seconds)).isoformat()


def span(start, end):
    return {"started_at": stamp(start), "ended_at": stamp(end)}


def fixture():
    components = [
        {
            "id": name,
            "category": name,
            "scope": "serving",
            "charge_key": name,
            "shares": {"arm": 1},
            "applicability": "not_applicable",
            "reason": "synthetic unit fixture only",
            "evidence_ref": "fixture-scope",
        }
        for name in sorted(inventory.CATEGORIES)
    ]
    for c in components:
        if c["id"] in {"worker_compute", "worker_storage", "load_generator"}:
            c.update(applicability="required", rate_id=c["id"])
            c.pop("reason")
            c.pop("evidence_ref")
        if c["id"] == "load_generator":
            c["scope"] = "test"
    rates = [
        {
            "id": name,
            "currency": "USD",
            "unit": unit,
            "amount_micros": amount,
            "per_units": units,
            "evidence_ref": "synthetic-rate-" + name,
            "valid_from": stamp(0),
            "valid_to": stamp(120),
        }
        for name, unit, amount, units in [
            ("worker_compute", "resource_second", 3600000, 3600),
            ("worker_storage", "gib_second", 600, 60),
            ("load_generator", "resource_second", 600, 60),
        ]
    ]
    frozen = {
        "schema_version": 1,
        "basis": "observed",
        "currency": "USD",
        "window": span(0, 120),
        "components": components,
        "rates": rates,
    }
    resources = [
        {
            "id": name,
            "component_id": name,
            "resource_id": ("generator" if name == "load_generator" else "worker"),
            "evidence_ref": "fixture-ledger-" + name,
            **span(0, 120),
        }
        for name in ("worker_compute", "worker_storage", "load_generator")
    ]
    meters = [
        {
            "id": r["id"],
            "inventory_id": r["id"],
            "component_id": r["component_id"],
            "resource_id": r["resource_id"],
            "evidence_ref": "fixture-meter-" + r["id"],
            **span(0, 120),
        }
        for r in resources
    ]
    meters[1]["quantity"] = 120
    observed = {
        "schema_version": 1,
        "basis": "observed",
        "window": span(0, 120),
        "resource_inventory": resources,
        "meters": meters,
    }
    return frozen, observed


def accounting(frozen):
    return {
        "window": frozen["window"],
        "currency": "USD",
        "workloads": ["arm"],
        "allocation_rule": "All synthetic fixture costs to arm",
        "expected_cost_components": [c["id"] for c in frozen["components"]],
        "costs": [],
        "resources": [
            {
                "resource_id": "worker",
                "workload": "arm",
                "gpu_count": 1,
                **span(0, 120),
                "states": [{"state": "ready_idle", **span(0, 120)}],
            }
        ],
        "sessions": [
            {
                "session_id": "session",
                "workload": "arm",
                "resource_id": "worker",
                "connected_intervals": [span(0, 60)],
                "successful_intervals": [span(0, 60)],
                "qualification_evidence_ref": "fixture-check",
            }
        ],
    }


def test_frozen_inventory_prices_all_declared_categories_and_reconciles():
    frozen, observed = fixture()
    saved = copy.deepcopy((frozen, observed))
    compiled = inventory.compile_inventory(frozen, observed)
    assert (frozen, observed) == saved
    assert compiled["complete_pricing"] is True and compiled["gaps"] == []
    assert len(compiled["costs"]) == len(inventory.CATEGORIES)
    assert compiled["total_priced_estimate_micros"] == 265200
    result = inventory.attach_accounting(frozen, observed, accounting(frozen))
    assert result["economics"]["complete_cost_inventory"] is True
    assert result["economics"]["successful_minutes"] == 1
    assert result["economics"]["campaign_cost_per_successful_minute_micros"] == 265200
    assert result["economics"]["unallocated_cost_micros"] == 0
    assert all(c["source"] == "estimate" for c in compiled["costs"])
    again = inventory.attach_accounting(frozen, observed, result["accounting_records"])
    assert again == result


@pytest.mark.parametrize(
    "change,problem",
    [
        (lambda f, o: f["rates"].pop(0), "missing_rate"),
        (lambda f, o: o["meters"].pop(0), "missing_meter"),
        (lambda f, o: o["meters"][0].update(ended_at=stamp(60)), "incomplete_meter_coverage"),
    ],
)
def test_missing_rates_or_meter_coverage_never_become_zero(change, problem):
    frozen, observed = fixture()
    change(frozen, observed)
    result = inventory.attach_accounting(frozen, observed, accounting(frozen))
    assert result["compiled_inventory"]["complete_pricing"] is False
    assert result["economics"]["complete_cost_inventory"] is False
    assert any(
        problem in p for gap in result["compiled_inventory"]["gaps"] for p in gap["problems"]
    )
    assert "worker_compute" not in {c["id"] for c in result["compiled_inventory"]["costs"]}


@pytest.mark.parametrize(
    "change",
    [
        lambda f, o: o["meters"].append(copy.deepcopy(o["meters"][0])),
        lambda f, o: f["components"].pop(),
        lambda f, o: f["rates"][0].update(amount_micros=-1),
        lambda f, o: f["rates"][0].update(amount_micros=True),
        lambda f, o: f["rates"][0].update(per_units=0),
        lambda f, o: f["rates"][0].update(currency="EUR"),
        lambda f, o: f["rates"][0].update(valid_to=stamp(119)),
        lambda f, o: o["meters"][0].update(started_at=stamp(-1)),
        lambda f, o: o["meters"][0].update(resource_id="foreign"),
        lambda f, o: o["meters"][0].update(inventory_id="missing"),
        lambda f, o: o["resource_inventory"].append(copy.deepcopy(o["resource_inventory"][0])),
        lambda f, o: o.update(basis="projection"),
        lambda f, o: o["meters"][0].update(quantity=1),
    ],
)
def test_malformed_or_unbound_cost_inputs_refuse(change):
    frozen, observed = fixture()
    change(frozen, observed)
    with pytest.raises(ValueError):
        inventory.compile_inventory(frozen, observed)


def test_warm_and_serving_cannot_charge_the_same_compute_interval_twice():
    frozen, observed = fixture()
    extra = copy.deepcopy(
        frozen["components"][
            next(i for i, c in enumerate(frozen["components"]) if c["id"] == "worker_compute")
        ]
    )
    extra["id"] = "extra-warm-charge"
    frozen["components"].append(extra)
    observed["resource_inventory"].append(
        {**observed["resource_inventory"][0], "id": "warm", "component_id": extra["id"]}
    )
    with pytest.raises(ValueError, match="double-count"):
        inventory.compile_inventory(frozen, observed)


def test_a_second_unmetered_worker_cannot_hide_behind_the_first_workers_cost():
    frozen, observed = fixture()
    observed["resource_inventory"].append(
        {**observed["resource_inventory"][0], "id": "worker-two", "resource_id": "worker-two"}
    )
    result = inventory.compile_inventory(frozen, observed)
    assert result["complete_pricing"] is False
    assert any("incomplete_meter_coverage:worker-two" in g["problems"] for g in result["gaps"])
    assert "worker_compute" not in {c["id"] for c in result["costs"]}


def test_meter_splitting_does_not_multiply_rounding_and_fractional_gib_is_exact():
    frozen, observed = fixture()
    frozen["rates"][0].update(amount_micros=1, per_units=150)
    first = observed["meters"].pop(0)
    observed["meters"].extend(
        [{**first, "id": "a", **span(0, 60)}, {**first, "id": "b", **span(60, 120)}]
    )
    before = inventory.compile_inventory(frozen, observed)
    assert next(c for c in before["costs"] if c["id"] == "worker_compute")["amount_micros"] == 1
    observed["meters"] = [
        m for m in observed["meters"] if m["component_id"] != "worker_compute"
    ] + [first]
    assert inventory.compile_inventory(frozen, observed)["costs"] == before["costs"]
    frozen["rates"][1].update(unit="byte_second", amount_micros=2**30, per_units=2**30)
    observed["meters"][0]["quantity"] = 1  # one byte for 120 seconds, never rounded to a GiB
    result = inventory.compile_inventory(frozen, observed)
    assert next(c for c in result["costs"] if c["id"] == "worker_storage")["amount_micros"] == 120


def test_explicit_zero_retained_cost_and_projection_separation():
    frozen, observed = fixture()
    frozen["rates"][0]["amount_micros"] = 0
    result = inventory.compile_inventory(frozen, observed)
    assert (
        result["complete_pricing"]
        and next(c for c in result["costs"] if c["id"] == "worker_compute")["amount_micros"] == 0
    )
    frozen["basis"] = observed["basis"] = "projection"
    assert inventory.compile_inventory(frozen, observed)["basis"] == "projection"
    with pytest.raises(ValueError, match="projected"):
        inventory.attach_accounting(frozen, observed, accounting(frozen))


def test_invoice_or_existing_ledger_prices_are_not_added_again():
    frozen, observed = fixture()
    records = accounting(frozen)
    records["costs"] = [{"id": "already-priced", "source": "invoice"}]
    with pytest.raises(ValueError, match="existing ledger or invoice"):
        inventory.attach_accounting(frozen, observed, records)


def test_inventory_cli_is_offline_and_preserves_missing_prices(tmp_path):
    frozen, observed = fixture()
    frozen["rates"].pop(0)
    source, meters, out = (
        tmp_path / "inventory.json",
        tmp_path / "meters.json",
        tmp_path / "compiled.json",
    )
    source.write_text(json.dumps(frozen))
    meters.write_text(json.dumps(observed))
    run = subprocess.run(
        [
            sys.executable,
            str(Path(inventory.__file__)),
            "--inventory",
            str(source),
            "--meters",
            str(meters),
            "--out",
            str(out),
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert run.returncode == 0, run.stderr
    assert json.loads(out.read_text())["complete_pricing"] is False
