"""Execute frozen paired capacity arms through an existing signed-in suite target."""

import copy
import gzip
import hashlib
import json
import threading
import time
from datetime import UTC, datetime
from pathlib import Path
from urllib.parse import quote, urlencode, urlsplit

from capacity_experiments import compare, digest, encoded, make_plan, write_plan
from capacity_observations import _validate_shape, validate_clock_policy


def stamp():
    """Use an aware wall clock alongside monotonic HTTP brackets."""
    return datetime.now(UTC).isoformat(timespec="microseconds")


def ready_floor(evidence, arm):
    """Require the selected revision's exact idle floor after rollout convergence."""
    replicas = [r for r in evidence["replicas"] if r["state"] not in ("removed", "lost")]
    return len(replicas) == arm["spec"]["scaling"]["min_warm"] and all(
        r["state"] == "ready"
        and r["held"] == 0
        and r["lease_live"]
        and r["gateway_path_healthy"]
        and r["revision_id"] == evidence["revision_id"]
        for r in replicas
    )


def bind_controls(config, *, app, org, gateway, image):
    """Expand only the declared suite identities; offered-work controls stay fixed."""
    controls = copy.deepcopy(config["controls"])
    spec, workload = controls["base_spec"], controls["base_workload"]
    if (
        spec.get("name"),
        spec.get("image"),
        workload.get("app"),
        workload.get("org"),
        workload.get("gateway_url"),
    ) != ("$APP", "$IMAGE", "$APP", "$ORG", "$GATEWAY"):
        raise ValueError("Capacity template must declare its five exact suite bindings")
    spec.update(name=app, image=image)
    workload.update(app=app, org=org, gateway_url=gateway)
    return controls


def validate_template(config, assets, worker_count, max_runtime_s):
    """Reject unsupported fixture/control drift before hosted provisioning."""
    if not isinstance(config, dict) or config.get("fixture") not in ("websocket", "gpu_echo"):
        raise ValueError("Capacity execution needs a frozen WebSocket fixture")
    controls = bind_controls(
        config,
        app="capacity",
        org="org",
        gateway="ws://127.0.0.1/ws",
        image="example.invalid/fixture@sha256:" + "a" * 64,
    )
    expected = json.loads((Path(assets) / (config["fixture"] + "-spec.json")).read_text())
    expected.update(
        name="capacity",
        image=controls["base_spec"]["image"],
        scaling={"min_warm": 1, "max_replicas": 2},
        recycle=controls["base_spec"].get("recycle"),
    )
    if (
        controls.get("execution_order") != "floor_grouped"
        or worker_count != 2
        or controls["base_replicas"] != 1
        or controls["base_spec"] != expected
        or expected["recycle"] not in ("reuse", "restart_after_session")
        or controls["base_workload"]["transport"] != "websocket"
    ):
        raise ValueError("Capacity controls must match the pinned fixture and two-worker topology")
    plan = make_plan(controls)
    validate_clock_policy(plan["clock_policy"])
    if plan["clock_policy"]["max_distance_ms"] <= 4000:
        raise ValueError("Native capacity sampling requires a clock distance above four seconds")
    if any(len(a["workload"]["arrivals"]) > 1000 for a in plan["arms"]):
        raise ValueError("Capacity snapshots support at most 1000 sessions per arm")
    if plan["total_offered_and_tail_minutes"] * 60 + 600 > max_runtime_s:
        raise ValueError("Capacity offered windows leave no bounded setup/release budget")
    return plan


def bench_capacity(run):
    """Execute the explicitly frozen capacity template on a native suite target."""
    from workloads import upload_options

    config = run.stack.runner.plan.get("plan28_capacity")
    validate_template(config, run.stack.assets, run.stack.max_workers, run.stack.seconds_left())
    run.fixture = config["fixture"]
    proof, image = run.suite.publish(run.fixture)
    origin = urlsplit(run.stack.origin)
    gateway = ("wss" if origin.scheme == "https" else "ws") + "://" + origin.netloc
    gateway += f"/v1/apps/{run.app}/sessions"
    controls = bind_controls(config, app=run.app, org=run.org, gateway=gateway, image=image)
    plan = make_plan(controls)
    plan["suite_template_sha256"] = digest(config)
    artifact = None
    if controls["base_spec"].get("artifacts"):
        path = run.dir / "capacity-upload-spec.json"
        path.write_bytes(encoded(controls["base_spec"]))
        uploaded = json.loads(
            run.stack.cli(
                "artifact",
                "upload",
                "--org",
                run.org,
                "--spec",
                str(path),
                "--source",
                str(
                    run.stack.assets
                    / run.stack.runner.plan["fixtures"][run.fixture]["artifact_source"]
                ),
                **upload_options(observation_only=False, seconds_left=run.stack.seconds_left()),
            )
        )
        artifact = uploaded["artifact_id"]
    run.begin()
    run.outcome["capacity_comparison"] = {
        "directory": "capacity-arms",
        "template_sha256": digest(config),
        "plan_sha256": digest(plan),
        "status": "running",
    }
    try:
        report = execute(
            plan,
            SuiteCapacityDriver(run, image_proof=proof, artifact_id=artifact),
            run.dir / "capacity-arms",
        )
        run.outcome["capacity_comparison"].update(status="observed", pairs=report["pairs"])
    except BaseException:
        run.outcome["capacity_comparison"]["status"] = "failed"
        raise
    finally:
        run.end()
        run.checkpoint()


class SuiteCapacityDriver:
    """Use native deploy, suspend, stage, resume, promote and exact-byte load calls."""

    def __init__(self, run, *, image_proof, artifact_id=None):
        """Bind an existing signed-in suite and its accepted uploaded artifact."""
        self.run = run
        self.image_proof, self.artifact_id = image_proof, artifact_id
        self.deployed = False
        self.spec_digest = self.revision = None

    def validate(self, arm, spec_path, workload_path, output):
        """Strict CLI validation occurs for every arm before the first deployment."""
        run = self.run
        origin = urlsplit(run.stack.origin)
        gateway = ("wss" if origin.scheme == "https" else "ws") + "://" + origin.netloc
        gateway += f"/v1/apps/{run.app}/sessions"
        if (
            arm["spec"]["name"] != run.app
            or arm["workload"].get("org") != run.org
            or arm["spec"]["scaling"]["max_replicas"] > run.stack.max_workers
            or arm["workload"].get("transport") != "websocket"
            or arm["workload"].get("gateway_url") != gateway
            or bool(arm["spec"].get("artifacts")) != bool(self.artifact_id)
        ):
            raise ValueError("Capacity controls differ from the suite app, org or worker cap")
        run.stack.cli(
            "load",
            "--plan",
            "--workload",
            str(workload_path),
            "--spec",
            str(spec_path),
            "--out",
            str(output),
        )
        return json.loads(output.read_text())

    def apply(self, arm, spec_path):
        """Stage while suspended, then resume and promote within the same incarnation."""
        from workloads import promote

        run = self.run
        common = [
            "--org",
            run.org,
            "--spec",
            str(spec_path),
            "--image-proof",
            str(self.image_proof),
        ]
        if self.artifact_id:
            common += ["--artifact", self.artifact_id]
        if not self.deployed:
            deployed = run.stack.api("app", "deploy", *common)
            run.outcome.setdefault("steps", {})["deploy"] = {
                "revision": deployed["active_revision_id"],
                "artifact_id": self.artifact_id,
            }
            self.deployed = True
            revision = deployed["active_revision_id"]
            if self.artifact_id:
                run.stack.prepare(run.org, run.app, revision)
        elif arm["spec_file_sha256"] == self.spec_digest:
            # Cohorts sharing exact spec bytes reuse the prepared revision. Releasing
            # between arms preserves isolation without needing a third rollout worker.
            run.stack.api("app", "resume", "--org", run.org, "--name", run.app)
            revision = self.revision
        else:
            staged = run.stack.api(
                "deployment",
                "stage",
                *common,
                "--idempotency-key",
                f"{run.stack.run_id}-{arm['id']}",
            )
            revision = staged["revision_id"]
            run.stack.api("app", "resume", "--org", run.org, "--name", run.app)
            if self.artifact_id:
                run.stack.prepare(run.org, run.app, revision)
            promote(run, staged["id"])
        run.wait_slots(
            arm["spec"]["scaling"]["min_warm"] * arm["spec"]["sessions_per_replica"],
            timeout=600,
        )

        def converged():
            evidence = self.sample(stamp())["evidence"]
            return evidence["revision_id"] == revision and ready_floor(evidence, arm)

        deadline = time.monotonic() + min(
            600 + run.stack.boot_allowance_s, run.stack.seconds_left()
        )
        while not converged():
            if time.monotonic() >= deadline:
                raise TimeoutError("Capacity revision and isolated idle floor did not converge")
            time.sleep(0.5)
        self.spec_digest, self.revision = arm["spec_file_sha256"], revision
        for scope in ("sessions:mint", "usage:read"):
            if scope not in run.keys:
                run.keys[scope] = run.stack.api(
                    "org-key",
                    "create",
                    "--org",
                    run.org,
                    "--app",
                    run.app,
                    "--name",
                    f"{run.app}-{scope.split(':')[0]}",
                    "--scopes",
                    scope,
                )["token"]

    def empty(self):
        """Refuse a new arm until all earlier allocations of this app are released."""
        rows = [row for row in self.run.stack.allocations() if row.get("app") == self.run.app]
        if any(row.get("state") not in ("terminated", "failed", "absent") for row in rows):
            raise RuntimeError("Capacity prior fleet is not confirmed empty")
        if self.deployed and not self.run.release_status(self.run.status())["verified"]:
            raise RuntimeError("Capacity prior app release is not currently verified")
        return rows

    def sample(self, start):
        """Read the operator snapshot with local wall and monotonic brackets."""
        run = self.run
        sent, begun = stamp(), time.monotonic_ns()
        path = f"/v1/operator/orgs/{quote(run.org, safe='')}/apps/{quote(run.app, safe='')}"
        path += "/capacity-evidence"
        data = run.stack.operator("GET", path + "?" + urlencode({"from": start, "to": stamp()}))
        received = stamp()
        elapsed = (time.monotonic_ns() - begun) / 1_000_000
        _validate_shape(data)
        if data["organization"] != run.org or data["app"] != run.app or data["truncated"]:
            raise ValueError("Capacity snapshot scope differs or its inventory is truncated")
        return {
            "client_sent_at": sent,
            "client_received_at": received,
            "elapsed_monotonic_ms": elapsed,
            "evidence": data,
        }

    def identity(self, evidence):
        """Use the accepted artifact binding and actual allocation placements."""
        live = [r for r in evidence["replicas"] if r["state"] not in ("removed", "lost")]
        wanted = {r["agent_id"] for r in live}
        allocations = [r for r in self.run.stack.allocations() if r["allocation_id"] in wanted]
        if {r["allocation_id"] for r in allocations} != wanted or any(
            not (r.get("catalog_placement") or r.get("placement")) for r in allocations
        ):
            raise ValueError("Capacity allocation placement inventory is incomplete")
        return {
            "artifact_digest": self.artifact_id or "none",
            "placement": sorted(
                {r.get("catalog_placement") or r["placement"] for r in allocations}
            ),
        }

    def load(self, arm, path, output):
        """Send the exact validated workload bytes to the target's load client."""
        from workloads import (
            LOAD_STOP_GRACE_S,
            RELEASE_TIMEOUT_S,
            load_budget_seconds,
            planned_load_seconds,
        )

        run = self.run
        w = arm["workload"]
        planned = planned_load_seconds(
            sessions=w["sessions"],
            concurrency=w["concurrency"],
            session_seconds=0,
            arrivals=w["arrivals"],
        )
        budget = load_budget_seconds(planned=planned, dial_timeout_s=w["dial_timeout_s"])
        remaining = run.stack.seconds_left() - (
            LOAD_STOP_GRACE_S + RELEASE_TIMEOUT_S + arm["observation_tail_ms"] / 1000
        )
        if remaining < planned + w["dial_timeout_s"]:
            raise TimeoutError(
                "Capacity arm cannot fit its offered work and release in this window"
            )
        budget = min(budget, remaining)
        run.outcome.setdefault("load_budgets", {})[arm["id"]] = {"budget_s": budget}
        env = {
            "SEMA_API_KEY": run.keys["usage:read"],
            "SEMA_LOAD_SESSION_KEY": run.keys["sessions:mint"],
        }
        try:
            if getattr(run.stack, "load_client", lambda: None)() is not None:
                run.stack.remote_load(
                    path,
                    output,
                    env=env,
                    settle="45s",
                    timeout=budget,
                    stop_grace=LOAD_STOP_GRACE_S,
                )
            else:
                run.stack.cli(
                    "load",
                    "--workload",
                    str(path),
                    "--out",
                    str(output),
                    "--settle",
                    "45s",
                    env=run.stack.cli_env(**env),
                    timeout=budget,
                    stop_grace=LOAD_STOP_GRACE_S,
                )
        finally:
            if output.is_file():
                if output.parent != run.dir:
                    (run.dir / (arm["id"] + ".json")).write_bytes(output.read_bytes())
                    (run.dir / (arm["id"] + "-workload.json")).write_bytes(path.read_bytes())
                run.outcome.setdefault("load_reports", []).append(str(output))
                run.outcome.setdefault("load_labels", []).append(arm["id"])
        return json.loads(output.read_text())

    def release(self):
        """The native release checks include physical cleanup, not just fencing."""
        self.run.release()
        release = copy.deepcopy(self.run.outcome.get("release") or {})
        if not release.get("verified_at") or not release.get("last_status", {}).get("verified"):
            raise RuntimeError("Capacity arm release is unverified")
        return release


def execute(plan, driver, directory, *, sample_interval_s=2):
    """Execute sequentially; preserve raw evidence and stop after any failed arm."""
    validate_clock_policy(plan.get("clock_policy"))
    if not 0 < sample_interval_s * 1000 < plan["clock_policy"]["max_distance_ms"] / 2:
        raise ValueError("Capacity sampling interval exceeds the frozen clock policy")
    compare(plan, [])  # Check every raw control hash and paired floor-only difference.
    directory = Path(directory)
    write_plan(plan, directory)
    validations = {}
    for arm in plan["arms"]:
        validated = driver.validate(
            arm,
            directory / (arm["id"] + ".app.json"),
            directory / (arm["id"] + ".workload.json"),
            directory / (arm["id"] + ".validation.json"),
        )
        if any(
            validated.get(key) != arm[key]
            for key in (
                "workload_sha256",
                "arrival_sha256",
                "spec_file_sha256",
            )
        ) or not validated.get("native_spec_sha256"):
            raise ValueError("CLI validation differs from frozen capacity control bytes")
        validations[arm["id"]] = validated
    observations, app_id = [], None
    for arm in plan["arms"]:
        samples, errors, stop = [], [], threading.Event()
        started = stamp()
        applied = False
        archive_path = directory / (arm["id"] + ".snapshots.jsonl.gz")
        archive = gzip.open(archive_path, "xb")
        raw_bytes = [0]

        def sample(
            keep_full=False,
            samples=samples,
            started=started,
            errors=errors,
            archive=archive,
            raw_bytes=raw_bytes,
        ):
            try:
                record = driver.sample(started)
                raw = encoded(record)
                raw_bytes[0] += len(raw)
                if raw_bytes[0] > 128 * 1024 * 1024:
                    raise RuntimeError("Capacity snapshot archive exceeds its per-arm bound")
                archive.write(json.dumps(record, separators=(",", ":")).encode() + b"\n")
                if not keep_full:
                    record = copy.deepcopy(record)
                    record["clock_only"] = True
                    record["evidence"]["sessions"] = []
                    record["evidence"]["events"] = []
                samples.append(record)
            except Exception as error:
                errors.append(type(error).__name__)

        def observe(stop=stop, sample=sample, errors=errors):
            while not stop.wait(sample_interval_s):
                sample()
                if errors:
                    stop.set()

        observer = None
        entry = {"arm_id": arm["id"], "status": "running"}
        observations.append(entry)
        try:
            entry["prior_fleet"] = driver.empty()
            applied = True  # A lost deploy response also requires a release attempt.
            driver.apply(arm, directory / (arm["id"] + ".app.json"))
            sample(keep_full=True)
            if errors:
                raise RuntimeError("Initial capacity snapshot failed")
            evidence = samples[-1]["evidence"]
            if evidence["spec_sha256"] != validations[arm["id"]]["native_spec_sha256"]:
                raise ValueError("Applied revision differs from the frozen native spec")
            if app_id is not None and evidence["app_id"] != app_id:
                raise ValueError("Capacity arms changed app incarnation")
            app_id = evidence["app_id"]
            observed_identity = driver.identity(evidence)
            replicas = [r for r in evidence["replicas"] if r["state"] not in ("removed", "lost")]
            if not ready_floor(evidence, arm):
                raise ValueError("Capacity arm lacks the exact isolated ready-idle floor")
            observer = threading.Thread(target=observe, name="capacity-observer")
            observer.start()
            load = driver.load(
                arm,
                directory / (arm["id"] + ".workload.json"),
                directory / (arm["id"] + ".json"),
            )
            stop.wait(arm["observation_tail_ms"] / 1000)
            stop.set()
            observer.join()
            sample(keep_full=True)
            if errors:
                raise RuntimeError("Capacity sampling failed during load")
            if driver.identity(samples[-1]["evidence"]) != observed_identity:
                raise ValueError("Capacity artifact or placement changed during load")
            entry.update(
                applied_spec=arm["spec"],
                controls_validation=validations[arm["id"]],
                load_report=load,
                clock_policy=plan["clock_policy"],
                identity={
                    "app_id": app_id,
                    "revision_id": evidence["revision_id"],
                    "spec_digest": evidence["spec_sha256"],
                    **observed_identity,
                    "worker_epochs": [r["agent_epoch"] for r in replicas],
                    "replica_generations": [r["generation"] for r in replicas],
                },
                observation_window={"started_at": started, "ended_at": stamp()},
                status="observed",
            )
        except BaseException as error:
            entry.update(status="failed", error=type(error).__name__)
            raise
        finally:
            stop.set()
            if observer is not None:
                observer.join()
            entry["capacity_samples"], entry["sampling_errors"] = samples, errors
            try:
                if applied:
                    entry["release"] = driver.release()
            except BaseException as error:
                entry.update(status="failed", release_error=type(error).__name__)
                raise
            finally:
                try:
                    archive.close()
                    with archive_path.open("rb") as archived:
                        archive_sha256 = hashlib.file_digest(archived, "sha256").hexdigest()
                    entry["raw_snapshot_archive"] = {
                        "file": archive_path.name,
                        "sha256": archive_sha256,
                        "uncompressed_bytes": raw_bytes[0],
                    }
                except OSError as error:
                    entry.update(status="failed", archive_error=type(error).__name__)
                (directory / "observations.json").write_bytes(encoded(observations))
                if entry.get("archive_error"):
                    raise RuntimeError("Capacity raw snapshot archive could not be saved")
        report = compare(plan, observations)
        (directory / "comparison.json").write_bytes(encoded(report))
        current = next(row for row in report["arms"] if row["id"] == arm["id"])
        if not current["waiting_comparable"]:
            entry.update(status="failed", qualification_problems=current["waiting_problems"])
            (directory / "observations.json").write_bytes(encoded(observations))
            raise RuntimeError("Capacity arm waiting evidence is incomplete")
    report = compare(plan, observations)
    (directory / "comparison.json").write_bytes(encoded(report))
    return report
