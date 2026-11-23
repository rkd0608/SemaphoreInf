import json

import pytest
from ec2_run import plan_digest
from r7_authorization import claim


def test_r7_approval_is_plan_bound_single_use_and_reserves_before_launch(tmp_path):
    plan = {
        "maximum_attempts": 1,
        "no_retries": True,
        "budget": {"envelope_usd": 5, "prior_reserved_usd": 254.309999},
    }
    plan["plan_sha256"] = plan_digest(plan)
    ledger = tmp_path / "budget.json"
    state = {
        "approved_compute_allowance_usd": 279.309999,
        "entries": [{"id": "prior", "reserved_usd": 254.309999}],
        "r7_authorizations": {
            plan["plan_sha256"]: {
                "user_instruction": "Approve R7 costs and launch",
                "maximum_attempts": 1,
                "envelope_usd": 5,
                "scope": "one R7 L40S bake",
            }
        },
    }
    ledger.write_text(json.dumps(state))
    work = tmp_path / "work"
    work.mkdir()
    identity = claim(plan, work, ledger=ledger)
    observed = json.loads(ledger.read_text())
    assert observed["r7_authorizations"][plan["plan_sha256"]]["claimed_by"] == identity
    assert observed["entries"][-1]["gpu"] is True
    assert observed["entries"][-1]["reserved_usd"] == 5
    with pytest.raises(ValueError):
        claim(plan, work, ledger=ledger)
    changed = {**plan, "maximum_attempts": 2}
    changed["plan_sha256"] = plan_digest(changed)
    with pytest.raises(ValueError):
        claim(changed, work, ledger=ledger)
