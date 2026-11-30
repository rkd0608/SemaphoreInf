"""Compile frozen rate cards and explicit meters into Plan 28 estimated cost components.

No provider calls, credential reads, launches or price discovery. An absent meter/rate
is a gap, never a zero. Invoice reconciliation remains a separate observed source.
"""

from __future__ import annotations

import argparse
import copy
import json
import re
from fractions import Fraction
from pathlib import Path

from benchmark import _instant
from capacity_experiments import digest
from capacity_observations import write_record
from economics import summarize

# Plan 28's all-in inventory. Nonapplicability requires an explicit evidenced decision.
CATEGORIES = frozenset(
    {
        "worker_compute",
        "worker_storage",
        "artifact_preparation",
        "artifact_transfer",
        "artifact_storage",
        "gateway",
        "api_controller",
        "database",
        "load_generator",
        "observability",
        "worker_bake",
        "retained_resources",
    }
)
UNITS = {"resource_second", "gib_second", "byte_second", "byte", "request", "fixed"}


def _integer(value, name, minimum=0):
    if type(value) is not int or value < minimum:
        raise ValueError(name + " must be a bounded nonnegative integer")
    if value > 2**63 - 1:
        raise ValueError(name + " exceeds the accounting integer bound")
    return value


def _span(value):
    start, end = _instant(value["started_at"]), _instant(value["ended_at"])
    if start >= end:
        raise ValueError("cost meter interval must have positive duration")
    return start, end


def _quantity(meter, unit, span):
    elapsed = span[1] - span[0]
    seconds = Fraction(
        (elapsed.days * 86400 + elapsed.seconds) * 1000000 + elapsed.microseconds, 1000000
    )
    if unit == "resource_second":
        if "quantity" in meter:
            raise ValueError("resource time comes from its observed interval")
        return seconds
    quantity = _integer(meter["quantity"], "meter quantity")
    return seconds * quantity if unit in {"gib_second", "byte_second"} else Fraction(quantity)


def _round(value):
    # Round half up ONCE per component, never once per tiny sampling interval.
    return (value.numerator * 2 + value.denominator) // (2 * value.denominator)


def compile_inventory(inventory, observed):
    """Price declared billable dimensions without hiding gaps or double-counted resources."""
    if inventory.get("schema_version") != 1 or observed.get("schema_version") != 1:
        raise ValueError("unsupported cost inventory or meter schema")
    if inventory.get("basis") not in {"observed", "projection"}:
        raise ValueError("cost inventory must distinguish observed meters from projection")
    if observed.get("basis") != inventory["basis"] or observed["window"] != inventory["window"]:
        raise ValueError("cost meter basis/window differs from frozen inventory")
    window = _span(inventory["window"])
    if not re.fullmatch(r"[A-Z]{3}", inventory["currency"]):
        raise ValueError("freeze one currency; normalize conversions before accounting")
    rates = {}
    for rate in inventory["rates"]:
        if not rate["id"] or rate["id"] in rates or rate["unit"] not in UNITS:
            raise ValueError("duplicate rate identity or unsupported billing unit")
        _integer(rate["amount_micros"], "rate amount")
        _integer(rate["per_units"], "rate units", 1)
        if rate["currency"] != inventory["currency"] or not rate["evidence_ref"]:
            raise ValueError("rate currency and original quote evidence are required")
        if not _instant(rate["valid_from"]) <= window[0] < window[1] <= _instant(rate["valid_to"]):
            raise ValueError("rate validity does not cover the frozen window")
        rates[rate["id"]] = rate
    components = {}
    for component in inventory["components"]:
        if (
            not component["id"]
            or component["id"] in components
            or component["category"] not in CATEGORIES
        ):
            raise ValueError("duplicate component or unknown cost category")
        if component["scope"] not in {"serving", "test"} or not component["charge_key"]:
            raise ValueError("freeze component scope and provider billing dimension")
        shares = {name: Fraction(str(v)) for name, v in component["shares"].items()}
        if (
            any(not name or value < 0 or value > 1 for name, value in shares.items())
            or sum(shares.values()) > 1
        ):
            raise ValueError("cost shares must be nonnegative and total at most one")
        if component["applicability"] not in {"required", "not_applicable"}:
            raise ValueError("cost applicability must be explicit")
        if component["applicability"] == "not_applicable" and (
            not component.get("reason")
            or not component.get("evidence_ref")
            or component.get("rate_id")
        ):
            raise ValueError("nonapplicability needs evidence/reason and cannot have a rate")
        if component["applicability"] == "required" and not component.get("rate_id"):
            raise ValueError("required components need a frozen rate identity, even if unresolved")
        components[component["id"]] = component
    if {c["category"] for c in components.values()} != CATEGORIES:
        raise ValueError("the complete Plan 28 cost-category inventory must be explicit")
    resources, inventory_charges = {}, {}
    for resource in observed["resource_inventory"]:
        identity = resource["id"]
        if not identity or identity in resources or resource["component_id"] not in components:
            raise ValueError("duplicate resource inventory or unknown component")
        component = components[resource["component_id"]]
        if (
            component["applicability"] != "required"
            or not resource["resource_id"]
            or not resource["evidence_ref"]
        ):
            raise ValueError("resource inventory contradicts applicability or lacks evidence")
        span = _span(resource)
        if span[0] < window[0] or span[1] > window[1]:
            raise ValueError("resource inventory falls outside the frozen window")
        key = (resource["resource_id"], component["charge_key"])
        if any(span[0] < p[1] and p[0] < span[1] for p in inventory_charges.get(key, [])):
            raise ValueError("resource inventory double-counts one billing dimension")
        inventory_charges.setdefault(key, []).append(span)
        resources[identity] = (resource, span)
    meters = {key: [] for key in components}
    seen, charges = set(), {}
    for meter in observed["meters"]:
        if not meter["id"] or meter["id"] in seen or meter["component_id"] not in components:
            raise ValueError("duplicate meter or unknown component")
        seen.add(meter["id"])
        component = components[meter["component_id"]]
        if component["applicability"] != "required":
            raise ValueError("observed charges contradict declared nonapplicability")
        if not meter["resource_id"] or not meter["evidence_ref"]:
            raise ValueError("meter resource identity and original evidence are required")
        span = _span(meter)
        if span[0] < window[0] or span[1] > window[1]:
            raise ValueError("cost meter falls outside observation/projection window")
        resource = resources.get(meter["inventory_id"])
        if (
            resource is None
            or any(meter[k] != resource[0][k] for k in ("component_id", "resource_id"))
            or span[0] < resource[1][0]
            or span[1] > resource[1][1]
        ):
            raise ValueError("meter does not belong to its independent resource inventory interval")
        key = (meter["resource_id"], component["charge_key"])
        for previous in charges.get(key, []):
            if span[0] < previous[1] and previous[0] < span[1]:
                raise ValueError("overlapping meters double-count one resource billing dimension")
        charges.setdefault(key, []).append(span)
        meters[component["id"]].append((meter, span))
    costs, gaps, pricing = [], [], []
    for identity, component in components.items():
        evidence = {"component_id": identity, "category": component["category"]}
        if component["applicability"] == "not_applicable":
            amount, ref = 0, component["evidence_ref"]
            evidence.update(
                applicability="not_applicable", reason=component["reason"], evidence_ref=ref
            )
        else:
            rate = rates.get(component["rate_id"])
            missing = []
            if rate is None:
                missing.append("missing_rate")
            if not meters[identity]:
                missing.append("missing_meter")
            expected = [
                (r, span) for r, span in resources.values() if r["component_id"] == identity
            ]
            if not expected:
                missing.append("missing_resource_inventory")
            for resource, span in expected:
                covered = sum(
                    (
                        end - start
                        for m, (start, end) in meters[identity]
                        if m["inventory_id"] == resource["id"]
                    ),
                    span[0] - span[0],
                )
                if covered != span[1] - span[0]:
                    missing.append("incomplete_meter_coverage:" + resource["id"])
            if missing:
                gaps.append({"component_id": identity, "problems": missing})
                continue
            total = sum(
                (_quantity(m, rate["unit"], span) for m, span in meters[identity]), Fraction(0)
            )
            exact = total * rate["amount_micros"] / rate["per_units"]
            amount, ref = _round(exact), rate["evidence_ref"]
            _integer(amount, "compiled cost amount")
            evidence.update(
                rate=copy.deepcopy(rate),
                resource_inventory=[copy.deepcopy(resource) for resource, _ in expected],
                meters=[copy.deepcopy(meter) for meter, _ in meters[identity]],
                meter_ids=[m["id"] for m, _ in meters[identity]],
                meter_evidence=[m["evidence_ref"] for m, _ in meters[identity]],
                exact_cost_fraction={
                    "numerator": exact.numerator,
                    "denominator": exact.denominator,
                },
                quantity_fraction={"numerator": total.numerator, "denominator": total.denominator},
            )
        costs.append(
            {
                "id": identity,
                "amount_micros": amount,
                "currency": inventory["currency"],
                "source": "estimate",
                "scope": component["scope"],
                "evidence_ref": ref,
                "shares": component["shares"],
                **inventory["window"],
            }
        )
        pricing.append(evidence)
    return {
        "schema_version": 1,
        "inventory_sha256": digest(inventory),
        "meters_sha256": digest(observed),
        "basis": inventory["basis"],
        "window": inventory["window"],
        "currency": inventory["currency"],
        "expected_cost_components": list(components),
        "costs": costs,
        "gaps": gaps,
        "pricing": pricing,
        "complete_pricing": not gaps,
        "total_priced_estimate_micros": sum(c["amount_micros"] for c in costs),
        "qualification": (
            "estimate from supplied meters and frozen quotes; "
            "category declarations are not invoice certification"
        ),
    }


def attach_accounting(inventory, observed, records):
    """Bind observed estimates to existing lifecycle/quality records exactly once."""
    compiled = compile_inventory(inventory, observed)
    if compiled["basis"] != "observed":
        raise ValueError("projected costs cannot qualify observed useful-minute economics")
    if (
        records["window"] != inventory["window"]
        or records["currency"] != inventory["currency"]
        or set(records["expected_cost_components"]) != set(compiled["expected_cost_components"])
    ):
        raise ValueError("accounting window/currency/inventory differs from frozen cost controls")
    if records["costs"] and records["costs"] != compiled["costs"]:
        raise ValueError("refuse to append compiled prices to existing ledger or invoice costs")
    output = copy.deepcopy(records)
    output["costs"] = compiled["costs"]
    report = summarize(output)
    return {
        "schema_version": 1,
        "compiled_inventory": compiled,
        "accounting_records": output,
        "economics": report,
    }


def main():
    """Compile explicit local files, optionally joining existing accounting records; no network."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inventory", type=Path, required=True)
    parser.add_argument("--meters", type=Path, required=True)
    parser.add_argument("--records", type=Path)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    inventory, meters = json.loads(args.inventory.read_text()), json.loads(args.meters.read_text())
    result = (
        attach_accounting(inventory, meters, json.loads(args.records.read_text()))
        if args.records
        else compile_inventory(inventory, meters)
    )
    write_record(args.out, result)


if __name__ == "__main__":
    main()
