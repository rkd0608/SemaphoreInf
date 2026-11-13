"""S4.5 real-fleet campaign launcher (plan 13; proposal in s4-5-campaign-proposal.md).

Offline by default: ``plan`` pins every input into an immutable plan. ``run`` additionally
needs a fresh single-use ledger authorization for that exact plan and process-only Modal
credentials. Topology: one CPU control-plane sandbox (Postgres, API, gateway, controller) with
API and gateway tunnels; the controller allocates GPU sandboxes through modal_provider; the load
phases run locally with the real ``sema-app load``. Every exit path sweeps tagged sandboxes.
"""

import argparse
import hashlib
import json
import os
import re
import secrets
import subprocess
import tempfile
import threading
import time
import urllib.request
from contextlib import contextmanager
from pathlib import Path

from infra.validation import app_run, moshi_fixture  # noqa: F401 -- fixture format provenance
from infra.validation.modal_provider import CLUSTER_TAG, context_archive

ROOT = Path(__file__).resolve().parents[2]
SOURCES = [
    "infra/validation/fleet_run.py",
    "infra/validation/modal_provider.py",
    "pkg/directory/appdir/scaler.go",
    "pkg/directory/appdir/allocator.go",
    "pkg/provider/execprov/provider.go",
    "pkg/loadtest/run.go",
    "infra/migrations/0009_allocation_endpoint.sql",
]
MIGRATIONS = [f"000{i}" for i in range(4, 10)]
RATES = {"gpu_hour": 7.0, "cpu_hour": 3.0}
CACHE_MOUNT = "/root/.cache"
CACHE_ENV = {
    "UV_CACHE_DIR": "/root/.cache/uv",
    "UV_PYTHON_INSTALL_DIR": "/root/.cache/uv-python",
    "UV_PROJECT_ENVIRONMENT": "/root/.cache/venv",
    "UV_LINK_MODE": "copy",
    "HF_HOME": "/root/.cache/huggingface",
}
# Runs the container's own dependency sync and weight fetch on CPU (no model load, no GPU).
MOSHI_PREWARM = (
    "uv run -p 3.10 python -c 'import moshi.server; from huggingface_hub import snapshot_download;"
    ' snapshot_download("kyutai/moshika-pytorch-bf16")\''
)
CACHE_CHECK = "test -x /root/.cache/venv/bin/python && test -d /root/.cache/huggingface/hub"
CACHE_PLAN = {
    "mount": CACHE_MOUNT,
    "env": CACHE_ENV,
    "prewarm": MOSHI_PREWARM,
    "check": CACHE_CHECK,
}
OUTPUT_LIMIT = 16_384


def output_tail(value, credentials):
    """Keep a bounded diagnostic tail and remove credentials before truncating."""
    if isinstance(value, bytes):
        value = value.decode(errors="replace")
    for secret in credentials:
        if secret:
            value = value.replace(secret, "[REDACTED]")
    value = re.sub(r"(?i)(bearer\s+)\S+", r"\1[REDACTED]", value)
    return "[truncated]\n" + value[-OUTPUT_LIMIT:] if len(value) > OUTPUT_LIMIT else value


@contextmanager
def step(report, name):
    """Keep the first failed operation even if cleanup also fails."""
    record = report.setdefault("steps", {}).setdefault(name, {})
    try:
        yield record
    except BaseException as error:
        record["error_type"] = type(error).__name__
        report.setdefault("failure", {"step": name, "error_type": type(error).__name__})
        raise


def capture_streams(process, record, credentials):
    """Read each completed Modal stream independently so a read error keeps other evidence."""
    for name in ("stdout", "stderr"):
        try:
            record[name] = output_tail(getattr(process, name).read(), credentials)
        except Exception as error:
            record.setdefault("output_errors", {})[name] = type(error).__name__


def capture_service_logs(control, name, record, credentials):
    """Read bounded logs while the control plane and its files are still reachable."""
    try:
        logs = control.exec(
            "bash",
            "-c",
            f"tail -c {OUTPUT_LIMIT} /tmp/{name}.stdout; "
            f"tail -c {OUTPUT_LIMIT} /tmp/{name}.stderr >&2",
            timeout=15,
        )
        record["log_read_exit"] = logs.wait()
        capture_streams(logs, record, credentials)
    except Exception as error:
        record.setdefault("output_errors", {})["logs"] = type(error).__name__


def run_local(command, record, credentials, *, env, timeout, check=True):
    """Capture both streams and any partial output on timeout."""
    try:
        proc = subprocess.run(command, env=env, capture_output=True, timeout=timeout, check=False)
    except subprocess.TimeoutExpired as error:
        record.update(
            stdout=output_tail(error.stdout or b"", credentials),
            stderr=output_tail(error.stderr or b"", credentials),
        )
        raise
    record.update(
        exit=proc.returncode,
        stdout=output_tail(proc.stdout, credentials),
        stderr=output_tail(proc.stderr, credentials),
    )
    if check and proc.returncode:
        raise RuntimeError(f"command exited with {proc.returncode}")


def write_report(path, report):
    """Publish complete JSON even if replacing an earlier in-progress report."""
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            json.dump(report, stream, indent=2)
            stream.write("\n")
            stream.flush()
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)


def sha(path):
    """SHA-256 of one pinned file."""
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def phases(rehearsal):
    """Frozen phases (proposal, adjusted: queued third session is served, not refused)."""
    scale = 0.1 if rehearsal else 1.0
    return [
        {"name": "warm_floor", "wait_ready": 1, "timeout_s": 600 if rehearsal else 1800},
        {"name": "scale_up", "sessions": 2, "seconds": 120 * scale, "expect_peak": 2},
        {"name": "max_replicas", "sessions": 3, "seconds": 60 * scale, "expect_peak": 2},
        {"name": "scale_down", "wait_allocations": 1, "timeout_s": 600},
        {"name": "sustained", "sessions": 1, "seconds": 600 * scale, "max_gap_ms": 2000},
        {"name": "delete", "release_all": True, "timeout_s": 900},
    ]


def plan(args):
    """Pin binaries, spec, fixture, build context and budget. No cloud contact."""
    spec_path, binary = Path(args.spec), Path(args.binary)
    spec = json.loads(spec_path.read_text())
    if binary.read_bytes()[:4] != b"\x7fELF":
        raise ValueError("linux agent/control-plane binary required")
    image = {"ref": spec["image"]}
    if spec["image"].startswith("modal-dockerfile/"):
        entry = {
            "repo": args.context_repo,
            "commit": args.context_commit,
            "subdir": args.context_subdir,
        }
        context_archive(spec["image"], {spec["image"]: entry})  # raises on digest mismatch
        image.update(entry, workdir=args.workdir)
    rehearsal = spec["gpu"]["count"] == 0
    # Attempt 2 adds a CPU prewarm (up to 1 h) before any GPU is allocated.
    hours_cpu = 0.5 if rehearsal else 2.5
    hours_gpu = 0.0 if rehearsal else spec["gpu"]["count"] * 2 * 1.0
    cost = round(hours_cpu * RATES["cpu_hour"] + hours_gpu * RATES["gpu_hour"], 6)
    ledger = json.loads(Path(args.ledger).read_text())
    prior = round(sum(e["reserved_usd"] for e in ledger["entries"]), 6)
    result = {
        "scope": "S4.5 fleet proof" + (" CPU rehearsal" if rehearsal else ""),
        "spec": str(spec_path.resolve().relative_to(ROOT)),
        "spec_file_sha256": sha(spec_path),
        "image": image,
        "binary_sha256": sha(binary),
        "host_cli_sha256": sha(args.host_cli),
        "fixture": None if rehearsal else {"path": args.fixture, "sha256": sha(args.fixture)},
        "sources": {name: sha(ROOT / name) for name in SOURCES},
        "provider": {"name": "modal", "region": args.region, "gpu": spec["gpu"]},
        "scaling": {"min_warm": 1, "max_replicas": 2, "cluster_cap": 2, "idle_after_s": 120},
        # Moshi's image installs dependencies and loads weights at start; its cold start was never
        # measured, so a queued session must be allowed to outlast one (S4.5 phase 2).
        "gateway_queue_timeout_s": 600 if rehearsal else 1200,
        "cache": None
        if rehearsal
        else {
            "mount": CACHE_MOUNT,
            "env": CACHE_ENV,
            "prewarm": MOSHI_PREWARM,
            "check": CACHE_CHECK,
        },
        "phases": phases(rehearsal),
        "budget": {
            "rates_usd_per_hour": RATES,
            "prior_reserved_usd": prior,
            "additional_proposed_compute_envelope_usd": cost,
            "proposed_cumulative_reserved_usd": round(prior + cost, 6),
            "basis": "conservative reservation, not billing; image builds unverified",
        },
        "launch_ready": False,
    }
    result["plan_sha256"] = app_run.plan_digest(result)
    return result


def evaluate(results):
    """Pass criteria from the proposal, applied to recorded phase results."""
    checks = {}
    for phase in results:
        name, data = phase["name"], phase
        if data.get("report") is not None:
            summary, usage = data["report"]["summary"], data["report"]["usage"]
            ok = summary["OK"] == summary["Total"] and usage["clean"] and not data.get("cli_exit")
            if "max_gap_ms" in data:
                ok = ok and summary["max_receive_gap_p95_ms"] <= data["max_gap_ms"]
            if "expect_peak" in data:
                ok = ok and data.get("peak_allocations", 99) <= data["expect_peak"]
            checks[name] = ok
        else:
            checks[name] = bool(data.get("ok"))
    checks["cleanup"] = all(p.get("ok", True) for p in results if p["name"] == "delete")
    return {"checks": checks, "pass": bool(results) and all(checks.values())}


def http(method, url, token, body=None):
    """Minimal JSON call to the control-plane API through its tunnel."""
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Authorization", "Bearer " + token)
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.loads(resp.read())["data"]


BOOT = r"""set -eu
PG=$(ls -d /usr/lib/postgresql/*/bin | head -1)
mkdir -p /tmp/pg && chown postgres /tmp/pg
su postgres -c "$PG/initdb -D /tmp/pg -A trust -U sema"
su postgres -c "$PG/pg_ctl -D /tmp/pg -l /tmp/pg.log \
  -o '-c listen_addresses=127.0.0.1' start"
until su postgres -c "$PG/pg_isready -h 127.0.0.1" >/dev/null; do sleep 0.5; done
createdb -h 127.0.0.1 -U sema sema
/sema-app migrate --migrations "$MIGRATIONS"
/sema-app api --listen 0.0.0.0:8090 >/tmp/api.stdout 2>/tmp/api.stderr &
/sema-app durable-gateway --id gw --listen 0.0.0.0:8080 --ttl 10s \
  --queue-timeout "${QUEUE_TIMEOUT}s" >/tmp/gateway.stdout 2>/tmp/gateway.stderr &
sleep infinity
"""


def sweep(modal, app, cluster, tag=CLUSTER_TAG):
    """Terminate every sandbox tagged with this cluster and wait for each to stop.

    Attempt 1 re-checked 5 s after a non-waiting terminate, too early. Returns how many remain.
    """
    for sandbox in modal.Sandbox.list(app_id=app.app_id, tags={tag: cluster}):
        if sandbox.poll() is None:
            sandbox.terminate(wait=True)
    time.sleep(5)
    sandboxes = modal.Sandbox.list(app_id=app.app_id, tags={tag: cluster})
    return sum(1 for s in sandboxes if s.poll() is None)


def load_phase(phase, ctx, record):
    """Run one load phase with the real CLI and record its report and peak allocations."""
    probe = ctx["probe"]
    if "max_gap_ms" in phase:
        probe = dict(probe, max_gap_ms=phase["max_gap_ms"])
    workload = {
        "app": ctx["app"],
        "gateway_url": ctx["gateway_ws"],
        "cluster": ctx["cluster"],
        "sessions": phase["sessions"],
        "concurrency": phase["sessions"],
        "arrival_interval_ms": 0,
        "session_seconds": phase["seconds"],
        "dial_timeout_s": ctx["queue_s"] + 300,
        "min_warm": 1,
        "probe": probe,
        "prices": {"gpu_hour_usd": RATES["gpu_hour"], "control_plane_hour_usd": RATES["cpu_hour"]},
    }
    wpath, rpath = (
        ctx["dir"] / f"{phase['name']}.workload.json",
        ctx["dir"] / f"{phase['name']}.report.json",
    )
    wpath.write_text(json.dumps(workload))
    ctx["peak"] = 0
    env = dict(
        os.environ,
        SEMA_API_URL=ctx["api"],
        SEMA_API_KEY=ctx["key"],
        SEMA_APP_ADMIN_TOKEN=ctx["admin"],
    )
    run_local(
        [ctx["host_cli"], "load", "--workload", str(wpath), "--out", str(rpath), "--settle", "60s"],
        record,
        ctx["credentials"],
        env=env,
        timeout=phase["seconds"] + 1800,
        check=False,
    )
    report = json.loads(rpath.read_text()) if rpath.exists() else None
    return dict(
        phase,
        report=report,
        peak_allocations=ctx["peak"],
        cli_exit=record["exit"],
        cli_tail=record["stdout"][-800:],
    )


def watch_allocations(ctx, stop):
    """Sample live allocations every 5 s into ctx['peak'] (max_replicas evidence)."""
    while not stop.is_set():
        try:
            rows = http(
                "GET",
                f"{ctx['api']}/v1/operator/allocations?cluster={ctx['cluster']}",
                ctx["admin"],
            )
            live = sum(
                1 for r in rows if r["state"] in ("intent", "running", "unknown", "terminating")
            )
            ctx["live"], ctx["peak"] = live, max(ctx.get("peak", 0), live)
        except Exception:
            pass
        stop.wait(5)


def campaign(modal, the_plan, args, run_id, registry=None, *, report=None):
    """Run the six phases; always sweep and terminate. Returns the report dict.

    Allocation intent is registered in the continuation state before any sandbox exists and
    cleared only after the sweep confirms nothing tagged is still running (CLAUDE.md).
    """
    cluster, admin = "s45-" + run_id[:8], secrets.token_hex(24)
    if report is None:
        report = {}
    report.update(
        run_id=run_id,
        plan_sha256=the_plan["plan_sha256"],
        cluster=cluster,
        phases=[],
        cleanup_confirmed=False,
    )
    control = app = None
    volume_name = None
    cache_boxes = []
    controller = None
    registered = False
    stop = threading.Event()
    credentials = [
        admin,
        os.environ.get("MODAL_TOKEN_ID"),
        os.environ.get("MODAL_TOKEN_SECRET"),
        os.environ.get("HF_TOKEN"),
    ]
    try:
        with step(report, "register_resources"):
            if registry is not None:
                app_run.registry_update(
                    registry,
                    run_id,
                    "s45-fleet",
                    args.owner,
                    4 * 3600,
                    ids=[f"tag {CLUSTER_TAG}={cluster}"],
                )
                registered = True
        with step(report, "lookup_app"):
            app = modal.App.lookup("semaphore-s45", create_if_missing=True)
        with step(report, "prepare_control_image"):
            migrations = ",".join(
                f"/opt/sema/migrations/{m}.sql"
                for m in sorted(p.stem for p in (ROOT / "infra/migrations").glob("000*.sql"))
                if m[:4] in MIGRATIONS
            )
            cp_image = (
                modal.Image.debian_slim()
                .apt_install("postgresql")
                .pip_install("modal==1.6.3")
                .add_local_file(args.binary, "/sema-app", copy=True)
                .add_local_file(
                    str(ROOT / "infra/validation/modal_provider.py"),
                    "/opt/sema/modal_provider.py",
                    copy=True,
                )
                .add_local_dir(str(ROOT / "infra/migrations"), "/opt/sema/migrations", copy=True)
                .run_commands("chmod 755 /sema-app")
            )
        with step(report, "start_control_plane"):
            creds = {k: os.environ[k] for k in ("MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET")}
            control = modal.Sandbox.create(
                "bash",
                "-c",
                BOOT,
                app=app,
                image=cp_image,
                cpu=2,
                memory=4096,
                timeout=4 * 3600,
                encrypted_ports=[8090, 8080],
                tags={CLUSTER_TAG + ".control": cluster},
                secrets=[
                    modal.Secret.from_dict(
                        dict(
                            creds,
                            SEMA_APP_ADMIN_TOKEN=admin,
                            MIGRATIONS=migrations,
                            QUEUE_TIMEOUT=str(the_plan["gateway_queue_timeout_s"]),
                            SEMA_APP_DSN="postgres://sema@127.0.0.1:5432/sema?sslmode=disable",
                        )
                    )
                ],
            )
            report["control_plane"] = {"sandbox": control.object_id}
            tunnels = control.tunnels()
            api, gateway = tunnels[8090].url, tunnels[8080].url
        with step(report, "control_plane_ready"):
            deadline = time.time() + 600
            while True:
                try:
                    with urllib.request.urlopen(api + "/v1/apps", timeout=10):
                        break
                except urllib.error.HTTPError as error:
                    if error.code == 401:
                        break  # The protected API is serving.
                    if time.time() > deadline:
                        raise
                    time.sleep(3)
                except Exception:
                    if time.time() > deadline:
                        raise
                    time.sleep(3)
            key = http("POST", api + "/v1/tenants", admin, {"tenant": "s45"})["key"]
            credentials.append(key)
        with step(report, "build_app_image"):
            spec = json.loads((ROOT / the_plan["spec"]).read_text())
            ref = spec["image"]
            if ref.startswith("modal-dockerfile/"):
                ctxdir, _ = context_archive(ref, {ref: the_plan["image"]})
                base = modal.Image.from_dockerfile(ctxdir / "Dockerfile", context_dir=ctxdir)
            else:
                base = modal.Image.from_registry(ref)
            image = (
                base.add_local_file(args.binary, "/sema-app", copy=True)
                .run_commands("chmod 755 /sema-app")
                .build(app)
            )
        cache = the_plan.get("cache")
        if cache:
            # Fill a per-run cache volume on CPU before any GPU exists, then prove it persisted.
            volume_name = "s45-cache-" + run_id[:8]
            with step(report, "create_cache_volume"):
                volume = modal.Volume.from_name(volume_name, create_if_missing=True)
            workdir = the_plan["image"].get("workdir")
            for step_name, command in (
                ("prewarm", cache["prewarm"]),
                ("cache_check", cache["check"]),
            ):
                with step(report, step_name) as record:
                    report[step_name] = record
                    started = time.time()
                    box = modal.Sandbox.create(
                        "bash",
                        "-c",
                        command,
                        app=app,
                        image=image,
                        cpu=4,
                        memory=16384,
                        timeout=3600,
                        workdir=workdir,
                        volumes={cache["mount"]: volume},
                        env=cache["env"],
                        tags={CLUSTER_TAG + "." + step_name: cluster},
                    )
                    cache_boxes.append((box, record))
                    record["sandbox"] = box.object_id
                    box.wait(raise_on_termination=False)
                    record.update(exit=box.returncode, seconds=round(time.time() - started, 1))
                    capture_streams(box, record, credentials)
                    if box.returncode != 0:
                        raise RuntimeError(
                            f"{step_name} failed with exit {box.returncode}; no GPU was allocated"
                        )
        provider_config = {
            "app_name": "semaphore-s45",
            "control_url": api,
            "agent_binary": "/sema-app",
            "region": the_plan["provider"]["region"],
            "agent_ttl": "10s",
            "images": {
                ref: {"image_id": image.object_id, "workdir": the_plan["image"].get("workdir")}
            },
        }
        if cache:
            provider_config["cache"] = {
                "volume": volume_name,
                "mount": cache["mount"],
                "env": cache["env"],
            }
        with step(report, "write_provider_config") as record:
            writer = control.exec("bash", "-c", "cat > /opt/sema/provider.json", timeout=60)
            writer.stdin.write(json.dumps(provider_config).encode())
            writer.stdin.write_eof()
            writer.stdin.drain()
            record["exit"] = writer.wait()
            capture_streams(writer, record, credentials)
            if record["exit"] != 0:
                raise RuntimeError("writing provider config failed")
        with step(report, "start_controller"):
            controller = control.exec(
                "bash",
                "-c",
                "SEMA_MODAL_PROVIDER_CONFIG=/opt/sema/provider.json exec /sema-app controller "
                "--provider exec --provider-command 'python3 /opt/sema/modal_provider.py' --id ctl "
                f"--cluster {cluster} --ttl 10s --idle-after 120s --max-allocations 2 "
                ">/tmp/controller.stdout 2>/tmp/controller.stderr",
            )
        with step(report, "deploy") as record:
            spec_file = Path(args.workdir_local) / "spec.json"
            spec_file.write_text(json.dumps(dict(spec, scaling={"min_warm": 1, "max_replicas": 2})))
            env = dict(os.environ, SEMA_API_URL=api, SEMA_API_KEY=key)
            run_local(
                [args.host_cli, "app", "deploy", "--spec", str(spec_file)],
                record,
                credentials,
                env=env,
                timeout=60,
            )
        deployed_at = time.time()
        if the_plan["fixture"]:
            fx = json.loads(Path(the_plan["fixture"]["path"]).read_text())
            probe = {
                "setup": fx["setup"],
                "media": fx["media"],
                "cadence_ms": 80,
                "first_media": {"binary_prefix_hex": "01"},
                "max_gap_ms": 0,
            }
        else:
            probe = {
                "setup": [],
                "media": [{"text": "frame"}],
                "cadence_ms": 200,
                "first_media": {"text_contains": "frame"},
                "max_gap_ms": 0,
            }
        ctx = {
            "app": spec["name"],
            "cluster": cluster,
            "api": api,
            "admin": admin,
            "key": key,
            "probe": probe,
            "gateway_ws": "wss://"
            + gateway.split("://", 1)[1]
            + f"/v1/apps/{spec['name']}/sessions",
            "dir": Path(args.workdir_local),
            "host_cli": args.host_cli,
            "queue_s": the_plan["gateway_queue_timeout_s"],
            "credentials": credentials,
        }
        threading.Thread(target=watch_allocations, args=(ctx, stop), daemon=True).start()
        for phase in the_plan["phases"]:
            if "sessions" in phase:
                with step(report, phase["name"]) as record:
                    report["phases"].append(load_phase(phase, ctx, record))
                continue
            start, ok = time.time(), False
            if phase.get("release_all"):
                with step(report, "delete") as record:
                    run_local(
                        [args.host_cli, "app", "delete", "--name", spec["name"]],
                        record,
                        credentials,
                        env=env,
                        timeout=60,
                    )
            with step(report, phase["name"]):
                while time.time() - start < phase["timeout_s"]:
                    status = http("GET", f"{api}/v1/apps/{spec['name']}", key)["status"]["replicas"]
                    if phase.get("wait_ready") and status.get("ready", 0) >= phase["wait_ready"]:
                        ok = True
                    elif (
                        phase.get("wait_allocations")
                        and ctx.get("live") == phase["wait_allocations"]
                    ):
                        ok = True
                    elif phase.get("release_all") and ctx.get("live") == 0:
                        ok = True
                    if ok:
                        break
                    time.sleep(5)
                report["phases"].append(
                    dict(
                        phase,
                        ok=ok,
                        seconds=round(time.time() - start, 1),
                        cold_start_s=round(time.time() - deployed_at, 1)
                        if phase.get("wait_ready")
                        else None,
                    )
                )
            if not ok and phase["name"] == "warm_floor":
                break  # no point loading a fleet that never became ready
    finally:
        stop.set()
        cleanup_errors = report.setdefault("cleanup_errors", {})

        def cleanup(name, action, *arguments):
            try:
                return action(*arguments)
            except Exception as error:
                cleanup_errors[name] = type(error).__name__
                return None

        def terminate(box):
            if box.poll() is None:
                box.terminate(wait=True)
            return box.poll() is not None

        if control is not None:
            for name in ("api", "gateway"):
                record = report["steps"].setdefault(name, {})
                capture_service_logs(control, name, record, credentials)
            if controller is not None:
                capture_service_logs(
                    control, "controller", report["steps"]["start_controller"], credentials
                )
        if app is not None:
            # Prewarm and control sandboxes have distinct tag keys from fleet replicas.
            for suffix in (".control", ".prewarm", ".cache_check", ""):
                key = "sweep" + suffix
                remaining = cleanup(key, sweep, modal, app, cluster, CLUSTER_TAG + suffix)
                if suffix == "":
                    report["remaining_tagged_after_sweep"] = remaining
                if remaining != 0:
                    cleanup_errors.setdefault(key, "termination_unconfirmed")
        for box, record in cache_boxes:
            if "exit" not in record:
                if cleanup("cache_sandbox", terminate, box):
                    record["exit"] = box.returncode
                    capture_streams(box, record, credentials)
                else:
                    cleanup_errors.setdefault("cache_sandbox", "termination_unconfirmed")
        if control is not None:
            report["control_plane_terminated"] = cleanup("control_plane", terminate, control)
            if report["control_plane_terminated"]:
                capture_streams(control, report["steps"]["start_control_plane"], credentials)
            else:
                cleanup_errors.setdefault("control_plane", "termination_unconfirmed")
        if volume_name:

            def delete_volume():
                modal.Volume.objects.delete(volume_name)
                return True

            report["cache_volume_deleted"] = cleanup("cache_volume", delete_volume) is True
        if registered and not cleanup_errors:
            cleanup(
                "registry",
                lambda: app_run.registry_update(
                    registry, run_id, "s45-fleet", args.owner, 0, resolved=True
                ),
            )
        report["cleanup_confirmed"] = not cleanup_errors
    report["evaluation"] = evaluate(report["phases"])
    return report


def main():
    """``plan`` (offline) or ``run`` (claims a fresh single-use authorization)."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["plan", "run"])
    for flag in (
        "spec",
        "binary",
        "host-cli",
        "output",
        "fixture",
        "context-repo",
        "context-commit",
    ):
        parser.add_argument("--" + flag, default="")
    parser.add_argument("--context-subdir", default="moshi")
    parser.add_argument("--workdir", default="/app", help="model working directory in its image")
    parser.add_argument("--region", default="us-east")
    parser.add_argument("--ledger", default=str(ROOT / "docs/verification/gpu-budget.json"))
    parser.add_argument("--plan", default="")
    parser.add_argument("--authorization", default="")
    parser.add_argument("--budget-usd", type=float, default=0)
    parser.add_argument("--workdir-local", default=tempfile.mkdtemp(prefix="s45-"))
    parser.add_argument("--owner", default="")
    parser.add_argument("--registry", default=str(ROOT / "docs/context/CONTINUATION_STATE.json"))
    args = parser.parse_args()
    if args.mode == "plan":
        result = plan(args)
        Path(args.output).write_text(json.dumps(result, indent=2) + "\n")
        print(
            json.dumps(
                {
                    "plan_sha256": result["plan_sha256"],
                    "cloud_contacted": False,
                    "envelope_usd": result["budget"]["additional_proposed_compute_envelope_usd"],
                }
            )
        )
        return
    if not args.output:
        parser.error("run requires --output")
    report = run(args)
    print(
        json.dumps(
            {"pass": report["evaluation"]["pass"], "cleanup_confirmed": report["cleanup_confirmed"]}
        )
    )
    if report["status"] != "pass":
        raise SystemExit(1)


def run(args):
    """Persist diagnostics for preflight, launch, campaign and cleanup failures."""
    path = Path(args.output)
    inputs = (args.plan, args.ledger, args.registry, args.binary, args.host_cli)
    if path.resolve() in {Path(name).resolve() for name in inputs if name}:
        raise ValueError("report destination must differ from campaign inputs")
    report = {"status": "running", "steps": {}, "phases": []}
    write_report(path, report)  # Check the destination before consuming authorization.
    try:
        with step(report, "preflight"):
            the_plan = json.loads(Path(args.plan).read_text())
            if (
                not args.owner
                or app_run.plan_digest(the_plan) != the_plan["plan_sha256"]
                or not all(os.environ.get(k) for k in ("MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET"))
            ):
                raise ValueError(
                    "plan digest mismatch or process credentials missing; nothing claimed"
                )
            for name, digest in the_plan["sources"].items():
                if sha(ROOT / name) != digest:
                    raise ValueError("source changed since plan: " + name)
            if (
                sha(args.binary) != the_plan["binary_sha256"]
                or sha(args.host_cli) != the_plan["host_cli_sha256"]
            ):
                raise ValueError("binaries changed since plan")
        with step(report, "claim_authorization"):
            reservation = app_run.claim(
                Path(args.ledger), args.authorization, the_plan, args.budget_usd
            )
            report["run_id"] = reservation
        with step(report, "import_provider"):
            import modal
        campaign(modal, the_plan, args, reservation, registry=Path(args.registry), report=report)
        report["status"] = (
            "pass" if report["evaluation"]["pass"] and report["cleanup_confirmed"] else "fail"
        )
        if report["status"] == "fail":
            failed = next(
                (name for name, ok in report["evaluation"]["checks"].items() if not ok),
                "campaign" if report["cleanup_confirmed"] else "cleanup",
            )
            report["failure"] = {"step": failed, "reason": "criteria_not_met"}
    except BaseException as error:
        report["status"] = "fail"
        report.setdefault("failure", {"step": "campaign", "error_type": type(error).__name__})
        raise
    finally:
        report.setdefault("cleanup_confirmed", True)
        if report["status"] == "fail":
            report.setdefault("evaluation", {"checks": {}, "pass": False})
            report["evaluation"]["pass"] = False
        write_report(path, report)
    return report


if __name__ == "__main__":
    main()
