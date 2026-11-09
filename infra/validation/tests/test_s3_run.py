"""Allocation refusal, ambiguous creation, and owned cleanup for the S3 launcher."""

import json
from pathlib import Path
from types import SimpleNamespace

import pytest

from infra.validation import s3_run


class Process:
    def __init__(self, output="", code=0):
        self.stdout = SimpleNamespace(read=lambda: output)
        self.code = code

    def wait(self):
        return self.code


class Sandbox:
    object_id = "sb-s3-test"

    def __init__(self, job_status="pass", cleanup_fails=False):
        self.job_status = job_status
        self.cleanup_fails = cleanup_fails
        self.stopped = False

    def exec(self, *args, **kwargs):
        if args[0] == "cat":
            return Process(
                json.dumps(
                    {
                        "status": self.job_status,
                        "run_id": "fixed",
                        "container_id": self.object_id,
                        "spec_sha256": "digest",
                        "inner_cleanup_confirmed": True,
                    }
                )
            )
        return Process()

    def poll(self):
        return 0 if self.stopped else None

    def terminate(self, **kwargs):
        if self.cleanup_fails:
            raise RuntimeError("cleanup_failed")
        self.stopped = True


def setup(monkeypatch, tmp_path, *, ambiguous=False, job_status="pass", cleanup_fails=False):
    monkeypatch.setattr(s3_run, "validate", lambda *a: None)
    monkeypatch.setattr(s3_run, "archive_context", lambda *a: b"archive")
    monkeypatch.setattr(s3_run, "image", lambda *a: "image")
    monkeypatch.setattr(s3_run, "uuid4", lambda: SimpleNamespace(hex="fixed"))

    # Special methods must live on the type, not an instance.
    class Archive:
        def __enter__(self):
            return self

        def __exit__(self, *args):
            pass

        def extractall(self, *args, **kwargs):
            pass

    monkeypatch.setattr(s3_run.tarfile, "open", lambda **kw: Archive())
    monkeypatch.setenv("MODAL_TOKEN_ID", "process-test")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "process-test")
    calls = []
    sandbox = Sandbox(job_status, cleanup_fails)

    def create(*args, **kwargs):
        calls.append(kwargs)
        if ambiguous:
            raise TimeoutError()
        return sandbox

    sdk = SimpleNamespace(
        Client=SimpleNamespace(from_credentials=lambda *a: "client"),
        App=SimpleNamespace(lookup=lambda *a, **kw: SimpleNamespace(app_id="ap-test")),
        Sandbox=SimpleNamespace(create=create, list=lambda **kw: [sandbox]),
    )
    registry = tmp_path / "registry.json"
    registry.write_text(json.dumps({"active_resources": [], "safe_to_handoff": True}))
    proposal = {"spec_sha256": "digest"}

    def run():
        return s3_run.launch(
            proposal,
            Path("binary"),
            Path("repo"),
            registry,
            "owner",
            "reservation",
            tmp_path / "result.json",
            sdk=sdk,
        )

    return run, sandbox, registry, calls


@pytest.mark.parametrize(
    "job_status,cleanup_fails,expected",
    [("pass", False, "pass"), ("fail", False, "fail"), ("pass", True, "fail")],
)
def test_job_and_cleanup(monkeypatch, tmp_path, job_status, cleanup_fails, expected):
    run, sandbox, registry, calls = setup(
        monkeypatch, tmp_path, job_status=job_status, cleanup_fails=cleanup_fails
    )
    result = run()
    assert result["status"] == expected
    assert len(calls) == 1
    assert calls[0]["gpu"] == "H100!:1"
    assert calls[0]["workdir"] == "/app"
    assert json.loads(registry.read_text())["safe_to_handoff"] is not cleanup_fails
    assert sandbox.stopped is not cleanup_fails


def test_ambiguous_create_never_retries_or_clears_intent(monkeypatch, tmp_path):
    run, sandbox, registry, calls = setup(monkeypatch, tmp_path, ambiguous=True)
    result = run()
    assert result["status"] == "fail" and result["cleanup_uncertain"]
    assert len(calls) == 1 and sandbox.stopped
    assert not json.loads(registry.read_text())["safe_to_handoff"]


def test_stale_input_refused_before_provider(monkeypatch, tmp_path):
    run, _, _, calls = setup(monkeypatch, tmp_path)

    def refuse(*args):
        raise ValueError("stale")

    monkeypatch.setattr(s3_run, "validate", refuse)
    result = run()
    assert not result["cloud_contacted"] and not calls


def test_context_mismatch_refused(monkeypatch):
    monkeypatch.setattr(s3_run.subprocess, "check_output", lambda *a: b"wrong")
    with pytest.raises(ValueError, match="context_hash_mismatch"):
        s3_run.archive_context(Path("repo"))


def test_post_claim_validation_excludes_only_its_bound_reservation(monkeypatch, tmp_path):
    from copy import deepcopy

    proposal = {
        "budget": {
            "prior_reserved_usd": 192.809999,
            "additional_proposed_compute_envelope_usd": 10.0,
        }
    }
    current = deepcopy(proposal)
    current["budget"]["prior_reserved_usd"] = 202.809999
    monkeypatch.setattr(s3_run, "plan", lambda _: deepcopy(current))
    monkeypatch.setattr(s3_run, "ROOT", tmp_path)
    ledger = tmp_path / "docs/verification/gpu-budget.json"
    ledger.parent.mkdir(parents=True)
    row = {"id": "claim", "reserved_usd": 10.0, "plan_sha256": s3_run.app_run.plan_digest(proposal)}
    ledger.write_text(json.dumps({"entries": [row]}))
    s3_run.validate(proposal, Path("binary"), "claim")
    with pytest.raises(ValueError, match="matching_claimed"):
        s3_run.validate(proposal, Path("binary"), "other-claim")
    row["plan_sha256"] = "another-plan"
    ledger.write_text(json.dumps({"entries": [row]}))
    with pytest.raises(ValueError, match="matching_claimed"):
        s3_run.validate(proposal, Path("binary"), "claim")
    row["plan_sha256"] = s3_run.app_run.plan_digest(proposal)
    ledger.write_text(json.dumps({"entries": [row]}))
    current["budget"]["prior_reserved_usd"] += 10
    with pytest.raises(ValueError, match="stale_or_changed"):
        s3_run.validate(proposal, Path("binary"), "claim")
