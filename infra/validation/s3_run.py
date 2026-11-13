"""Offline-default, single-claim Modal launcher for the S3 Moshi proof."""

import argparse
import hashlib
import io
import json
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path
from uuid import uuid4

from infra.validation import app_run

ROOT = Path(__file__).resolve().parents[2]
COMMIT = "e6a55d2722a65870ef52a6c9f6ecfc0e90f38362"
CONTEXT_SHA = "6fc179efae1044036e3bd67705cd43b172e4d7d588751c6f02ea93acc603af44"
SPEC = "apps/examples/moshi.json"
JOBS = (
    "infra/validation/s3_job.py",
    "infra/validation/moshi_probe.py",
    "infra/validation/app_entry_probe.py",
)
MIGRATIONS = ("infra/migrations/0004_app_directory.sql", "infra/migrations/0005_app_registry.sql")
CPU_EVIDENCE = "docs/verification/s3-launcher-cpu-20261108.json"
PILOT_EVIDENCE = "docs/verification/s5-moshi-cpu-20261111.json"
PILOT_FIXTURE = "infra/validation/fixtures/s5_moshi_speech.pcm.gz"
PILOT_JOB = "infra/validation/s5_moshi.py"
PILOT_MIGRATIONS = (
    *MIGRATIONS,
    "infra/migrations/0006_app_allocations.sql",
    "infra/migrations/0007_agent_tokens.sql",
    "infra/migrations/0008_app_waiters.sql",
    "infra/migrations/0009_allocation_endpoint.sql",
)
CODEC_EVIDENCE = "docs/verification/s3-codec-cpu-20261108.json"
TIMEOUT = 3600


def sha(path):
    """Hash a local input without collecting environment or credential files."""
    return hashlib.sha256(path.read_bytes()).hexdigest()


def archive_context(repo):
    """Recreate the pinned git archive; dirty checkout contents are never uploaded."""
    raw = subprocess.check_output(
        ["git", "-C", str(repo), "archive", "--format=tar", COMMIT, "moshi"]
    )
    if hashlib.sha256(raw).hexdigest() != CONTEXT_SHA:
        raise ValueError("moshi_context_hash_mismatch")
    return raw


def sources(pilot=False):
    """Bind executable source, module locks, specs, harness and local proof."""
    paths = [
        SPEC,
        *JOBS,
        *MIGRATIONS,
        "infra/validation/s3_run.py",
        "infra/validation/app_run.py",
        "infra/validation/tests/test_s3_run.py",
        "go.mod",
        "go.sum",
        CPU_EVIDENCE,
        PILOT_EVIDENCE,
        CODEC_EVIDENCE,
        "infra/validation/tests/test_moshi_probe.py",
    ]
    if pilot:
        paths += [
            *PILOT_MIGRATIONS,
            PILOT_JOB,
            PILOT_FIXTURE,
            "infra/validation/fixtures/s5_moshi_speech.txt",
            "infra/validation/tests/test_s5_moshi.py",
        ]
    for folder in ("pkg", "cmd/sema-app"):
        paths += [str(p.relative_to(ROOT)) for p in (ROOT / folder).rglob("*.go")]
    return {name: sha(ROOT / name) for name in sorted(paths)}


def plan(binary, pilot=False):
    """Prepare a credential-free proposal; never import or call the provider here."""
    header = binary.read_bytes()[:20]
    if header[:5] != b"\x7fELF\x02" or header[18:20] != b"\x3e\x00":
        raise ValueError("linux_amd64_binary_required")
    from infra.validation import s5_moshi

    evidence = json.loads((ROOT / PILOT_EVIDENCE).read_text())
    if (
        evidence.get("status") != "pass"
        or not evidence.get("inner_cleanup_confirmed")
        or evidence.get("job_sha256") != sha(ROOT / "infra/validation/s3_job.py")
    ):
        raise ValueError("passing_cpu_rehearsal_required")
    if pilot and (
        evidence.get("workload_sha256") != sha(ROOT / PILOT_JOB)
        or evidence.get("fixture_sha256") != sha(ROOT / PILOT_FIXTURE)
        or evidence.get("test_sha256") != sha(ROOT / "infra/validation/tests/test_s5_moshi.py")
    ):
        raise ValueError("matching_s5_cpu_proof_required")
    codec = json.loads((ROOT / CODEC_EVIDENCE).read_text())
    if (
        codec.get("status") != "pass"
        or codec.get("probe_sha256") != sha(ROOT / "infra/validation/moshi_probe.py")
        or codec.get("probe_test_sha256")
        != sha(ROOT / "infra/validation/tests/test_moshi_probe.py")
    ):
        raise ValueError("matching_real_codec_cpu_proof_required")
    spec = ROOT / SPEC
    validation = {
        "spec_sha256": "4ed343a0421dd9f260a96eec1144b1f6e6b7be99defea2c8751b6d5748c3bec9",
        "image": json.loads(spec.read_text())["image"],
    }
    if sha(spec) != "a6c9ff9fdaa07f68f5d4aab1d682b3e9abcebcda03c3c5a6f242d7cb977b66ea":
        raise ValueError("pinned_moshi_spec_changed")
    ledger = json.loads((ROOT / "docs/verification/gpu-budget.json").read_text())
    prior = round(sum(e["reserved_usd"] for e in ledger["entries"]), 6)
    timeout = s5_moshi.SANDBOX_SECONDS if pilot else TIMEOUT
    cost = round(10.0 * timeout / 3600, 6)
    proposal = {
        "kind": "s5-moshi" if pilot else "s3-moshi",
        "sources": sources(pilot),
        "binary_sha256": sha(binary),
        "spec_sha256": validation["spec_sha256"],
        "image": validation["image"],
        "commit": COMMIT,
        "context_sha256": CONTEXT_SHA,
        "gpu": "H100!:1",
        "runtime": "gvisor",
        "workdir": "/app",
        "timeout_s": timeout,
        "no_retries": True,
        "budget": {"prior_reserved_usd": prior, "additional_proposed_compute_envelope_usd": cost},
        "qualification_complete": False,
    }
    if pilot:
        proposal["workload"] = {
            "speech_sha256": sha(ROOT / PILOT_FIXTURE),
            "input_seconds": s5_moshi.SECONDS,
            "sequential_attempts": s5_moshi.SEQUENTIAL_ATTEMPTS,
            "minimum_successful": s5_moshi.MIN_SUCCESSFUL,
            "saturation_attempts": 1,
            "queue_seconds": s5_moshi.QUEUE_SECONDS,
            "refusal_seconds": s5_moshi.REFUSAL_SECONDS,
            "startup_seconds": s5_moshi.STARTUP_SECONDS,
            "recycle_seconds": s5_moshi.RECYCLE_SECONDS,
        }
        proposal["plan_sha256"] = app_run.plan_digest(proposal)
    return proposal


def validate(proposal, binary, reservation=None):
    """Bind inputs and prior budget, excluding only this exact claimed reservation."""
    pilot = proposal.get("kind") == "s5-moshi"
    current = plan(binary, pilot=True) if pilot else plan(binary)
    if reservation is not None:
        ledger = json.loads((ROOT / "docs/verification/gpu-budget.json").read_text())
        matches = [row for row in ledger["entries"] if row["id"] == reservation]
        if (
            len(matches) != 1
            or matches[0].get("plan_sha256") != app_run.plan_digest(proposal)
            or matches[0]["reserved_usd"]
            != proposal["budget"]["additional_proposed_compute_envelope_usd"]
        ):
            raise ValueError("matching_claimed_s3_reservation_required")
        current["budget"]["prior_reserved_usd"] = round(
            current["budget"]["prior_reserved_usd"] - matches[0]["reserved_usd"], 6
        )
        if pilot:
            current["plan_sha256"] = app_run.plan_digest(current)
    if proposal != current:
        raise ValueError("stale_or_changed_s3_plan")


def image(sdk, context, binary, pilot=False):
    """Use the unmodified customer Dockerfile, then add separate harness layers."""
    built = (
        sdk.Image.from_dockerfile(context / "Dockerfile", context_dir=context)
        .entrypoint([])  # provider starts sleep; contained agent owns the exact model command
        .apt_install("postgresql", "postgresql-client")
        .add_local_file(str(binary), "/work/semaphore/bin/sema-app", copy=True)
    )
    inputs = (SPEC, *JOBS, *(PILOT_MIGRATIONS if pilot else MIGRATIONS))
    if pilot:
        inputs += (PILOT_JOB, PILOT_FIXTURE)
    for path in inputs:
        built = built.add_local_file(str(ROOT / path), "/work/semaphore/" + path, copy=True)
    return built.run_commands("chmod 755 /work/semaphore/bin/sema-app")


def launch(proposal, binary, repo, registry, owner, reservation, output, *, sdk=None):
    """Create at most once; retain ambiguous creates until manually reconciled."""
    run_id = uuid4().hex
    pilot = proposal.get("kind") == "s5-moshi"
    phase = "s5" if pilot else "s3"
    timeout = proposal.get("timeout_s", TIMEOUT)
    report = {
        "status": "fail",
        "run_id": run_id,
        "reservation_id": reservation,
        "plan_sha256": app_run.plan_digest(proposal),
        "owned_containers": [],
        "cleanup_uncertain": True,
        "cloud_contacted": False,
    }
    owned = []
    ambiguous = False
    registered = False
    creation_attempted = False
    try:
        validate(proposal, binary, reservation)
        raw = archive_context(repo)
        app_run.registry_update(registry, run_id, phase, owner, timeout + 1800)
        registered = True
        with tempfile.TemporaryDirectory(prefix="sema-moshi-context-") as temporary:
            with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
                archive.extractall(temporary, filter="data")
            if sdk is None:
                import modal as sdk
            client = sdk.Client.from_credentials(
                os.environ["MODAL_TOKEN_ID"], os.environ["MODAL_TOKEN_SECRET"]
            )
            report["cloud_contacted"] = True
            app = sdk.App.lookup(
                "semaphoreinf-gpu-validation", create_if_missing=True, client=client
            )
            built = image(sdk, Path(temporary) / "moshi", binary, pilot)
            tags = {"sema_run_id": run_id, "sema_phase": phase}
            validate(proposal, binary, reservation)
            try:
                creation_attempted = True
                sandbox = sdk.Sandbox.create(
                    "sleep",
                    "infinity",
                    app=app,
                    client=client,
                    image=built,
                    tags=tags,
                    runtime="gvisor",
                    workdir="/app",
                    gpu="H100!:1",
                    cpu=(8, 8),
                    memory=(65536, 65536),
                    timeout=timeout,
                )
                owned.append(sandbox)
            except Exception:
                ambiguous = True
                owned = list(sdk.Sandbox.list(app_id=app.app_id, tags=tags, client=client))
                raise
            app_run.registry_update(
                registry, run_id, phase, owner, timeout, ids=[s.object_id for s in owned]
            )
            # uv resolves the customer's environment at /app. Use it for the codec too.
            command = [
                "uv",
                "run",
                "-p",
                "3.10",
                "--with",
                "websockets==15.0.1",
                "python",
                "-m",
                "infra.validation.s3_job",
                "--binary",
                "/work/semaphore/bin/sema-app",
                "--spec",
                "/work/semaphore/" + SPEC,
                "--migrations",
                *["/work/semaphore/" + p for p in (PILOT_MIGRATIONS if pilot else MIGRATIONS)],
                "--container-id",
                sandbox.object_id,
                "--run-id",
                run_id,
                "--workdir",
                "/app",
                "--pg-bin",
                "/usr/lib/postgresql/17/bin",
                "--output",
                "/tmp/s3-result.json",
            ]
            if pilot:
                command += [
                    "--pilot-fixture",
                    "/work/semaphore/" + PILOT_FIXTURE,
                    "--pilot-fixture-sha256",
                    proposal["workload"]["speech_sha256"],
                ]
            # Debian's Postgres version is unpinned; discover its packaged binary path.
            shell = 'export PYTHONPATH=/work/semaphore; exec "$@"'
            discovery = (
                "find /usr/lib/postgresql -mindepth 2 -maxdepth 2 "
                "-type d -name bin | sort -V | tail -1"
            )
            command[command.index("--pg-bin") + 1] = "/tmp/sema-pg-bin"
            setup = sandbox.exec(
                "sh", "-c", 'ln -s "$(' + discovery + ')" /tmp/sema-pg-bin', timeout=20
            )
            if setup.wait() != 0:
                raise RuntimeError("postgres_binary_discovery_failed")
            process = sandbox.exec(
                "sh", "-c", shell, "moshi-job", *command, timeout=timeout - 120, workdir="/app"
            )
            code = process.wait()
            read = sandbox.exec("cat", "/tmp/s3-result.json", timeout=20)
            result = json.loads(read.stdout.read())
            report["job"] = result
            if (
                read.wait() != 0
                or code != 0
                or result.get("run_id") != run_id
                or result.get("container_id") != sandbox.object_id
                or result.get("spec_sha256") != proposal["spec_sha256"]
                or (pilot and result.get("fixture_sha256") != proposal["workload"]["speech_sha256"])
            ):
                raise RuntimeError("s3_job_failed_or_receipt_mismatch")
            if result.get("status") == "pass" and result.get("inner_cleanup_confirmed"):
                report["status"] = "pass"
    except Exception as exc:
        report["error_type"] = type(exc).__name__
    finally:
        confirmed = bool(owned) or not creation_attempted
        if owned and registered:
            try:
                app_run.registry_update(
                    registry,
                    run_id,
                    phase,
                    owner,
                    timeout,
                    ids=[sandbox.object_id for sandbox in owned],
                )
            except Exception as exc:
                report["registry_error_type"] = type(exc).__name__
                confirmed = False
        for sandbox in owned:
            row = {"container_id": sandbox.object_id, "terminated": False}
            try:
                row["pre_cleanup_exit_code"] = sandbox.poll()
                if row["pre_cleanup_exit_code"] is not None:
                    report["status"] = "fail"
                sandbox.terminate(wait=True)
                row["terminated"] = sandbox.poll() is not None
            except Exception as exc:
                row["error_type"] = type(exc).__name__
            confirmed = confirmed and row["terminated"]
            report["owned_containers"].append(row)
        report["creation_ambiguous"] = ambiguous
        report["cleanup_uncertain"] = not confirmed or ambiguous
        if confirmed and not ambiguous and registered:
            try:
                app_run.registry_update(registry, run_id, phase, owner, timeout, resolved=True)
            except Exception as exc:
                report["registry_error_type"] = type(exc).__name__
                report["cleanup_uncertain"] = True
        if report["cleanup_uncertain"]:
            report["status"] = "fail"
        output.write_text(json.dumps(report, indent=2) + "\n")
    return report


def main():
    """Require explicit ledger approval and process-only credentials for any cloud contact."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--binary",
        type=Path,
        required=True,
        help="Linux amd64 binary included in the proposal and launch",
    )
    parser.add_argument("--source-repo", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--plan", type=Path)
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--pilot", action="store_true", help="Prepare the internal S5 rehearsal")
    parser.add_argument("--authorization", default="")
    parser.add_argument("--budget-usd", type=float, default=0)
    args = parser.parse_args()
    archive_context(args.source_repo)
    if not args.run:
        proposal = plan(args.binary.resolve(), pilot=args.pilot)
        with args.output.open("x") as output:
            output.write(json.dumps(proposal, indent=2) + "\n")
        return
    if args.pilot:
        parser.error("--pilot selects a new offline plan. For --run, pass that plan with --plan.")
    if (
        not args.plan
        or not os.environ.get("CODEX_THREAD_ID")
        or not all(os.environ.get(k) for k in ("MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET"))
    ):
        raise ValueError("fresh_approval_plan_owner_and_process_test_credentials_required")
    proposal = json.loads(args.plan.read_text())
    validate(proposal, args.binary.resolve())
    with args.output.open("x") as output:
        output.write('{"status":"not_launched"}\n')
    ledger = ROOT / "docs/verification/gpu-budget.json"
    reservation = app_run.claim(ledger, args.authorization, proposal, args.budget_usd)
    report = launch(
        proposal,
        args.binary.resolve(),
        args.source_repo,
        ROOT / "docs/context/CONTINUATION_STATE.json",
        os.environ["CODEX_THREAD_ID"],
        reservation,
        args.output,
    )
    app_run.settle(ledger, reservation, report)
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
