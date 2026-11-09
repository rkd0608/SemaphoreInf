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
import secrets
import subprocess
import tempfile
import threading
import time
import urllib.request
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
        if "report" in data:
            summary, usage = data["report"]["summary"], data["report"]["usage"]
            ok = summary["OK"] == summary["Total"] and usage["clean"]
            if "max_gap_ms" in data:
                ok = ok and summary["max_receive_gap_p95_ms"] <= data["max_gap_ms"]
            if "expect_peak" in data:
                ok = ok and data.get("peak_allocations", 99) <= data["expect_peak"]
            checks[name] = ok
        else:
            checks[name] = bool(data.get("ok"))
    checks["cleanup"] = all(p.get("ok", True) for p in results if p["name"] == "delete")
    return {"checks": checks, "pass": bool(checks) and all(checks.values())}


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
su postgres -c "$PG/initdb -D /tmp/pg -A trust -U sema >/dev/null"
su postgres -c "$PG/pg_ctl -D /tmp/pg -l /tmp/pg.log \
  -o '-c listen_addresses=127.0.0.1' start >/dev/null"
until su postgres -c "$PG/pg_isready -h 127.0.0.1" >/dev/null; do sleep 0.5; done
createdb -h 127.0.0.1 -U sema sema
/sema-app migrate --migrations "$MIGRATIONS"
/sema-app api --listen 0.0.0.0:8090 >/tmp/api.log 2>&1 &
/sema-app durable-gateway --id gw --listen 0.0.0.0:8080 --ttl 10s \
  --queue-timeout "${QUEUE_TIMEOUT}s" >/tmp/gw.log 2>&1 &
sleep infinity
"""


def sweep(modal, app, cluster):
    """Terminate every sandbox tagged with this cluster and wait for each to stop.

    Attempt 1 re-checked 5 s after a non-waiting terminate, too early. Returns how many remain.
    """
    for sandbox in modal.Sandbox.list(app_id=app.app_id, tags={CLUSTER_TAG: cluster}):
        if sandbox.poll() is None:
            sandbox.terminate(wait=True)
    time.sleep(5)
    sandboxes = modal.Sandbox.list(app_id=app.app_id, tags={CLUSTER_TAG: cluster})
    return sum(1 for s in sandboxes if s.poll() is None)


def load_phase(phase, ctx):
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
    proc = subprocess.run(
        [ctx["host_cli"], "load", "--workload", str(wpath), "--out", str(rpath), "--settle", "60s"],
        env=env,
        capture_output=True,
        text=True,
        timeout=phase["seconds"] + 1800,
        check=False,
    )
    report = json.loads(rpath.read_text()) if rpath.exists() else None
    return dict(phase, report=report, peak_allocations=ctx["peak"], cli_tail=proc.stdout[-800:])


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


def campaign(modal, the_plan, args, run_id, registry=None):
    """Run the six phases; always sweep and terminate. Returns the report dict.

    Allocation intent is registered in the continuation state before any sandbox exists and
    cleared only after the sweep confirms nothing tagged is still running (CLAUDE.md).
    """
    cluster, admin = "s45-" + run_id[:8], secrets.token_hex(24)
    if registry is not None:
        app_run.registry_update(
            registry,
            run_id,
            "s45-fleet",
            args.owner,
            4 * 3600,
            ids=[f"tag {CLUSTER_TAG}={cluster}"],
        )
    app = modal.App.lookup("semaphore-s45", create_if_missing=True)
    report = {
        "run_id": run_id,
        "plan_sha256": the_plan["plan_sha256"],
        "cluster": cluster,
        "phases": [],
    }
    control = None
    volume_name = None
    stop = threading.Event()
    try:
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
        tunnels = control.tunnels()
        api, gateway = tunnels[8090].url, tunnels[8080].url
        report["control_plane"] = {"sandbox": control.object_id}
        deadline = time.time() + 600
        while True:
            try:
                urllib.request.urlopen(api + "/v1/apps", timeout=10)
            except urllib.error.HTTPError:
                break  # 401 means the API is serving
            except Exception:
                if time.time() > deadline:
                    raise
                time.sleep(3)
        key = http("POST", api + "/v1/tenants", admin, {"tenant": "s45"})["key"]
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
            volume = modal.Volume.from_name(volume_name, create_if_missing=True)
            workdir = the_plan["image"].get("workdir")
            for step, command in (("prewarm", cache["prewarm"]), ("cache_check", cache["check"])):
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
                    tags={CLUSTER_TAG + "." + step: cluster},
                )
                box.wait()
                code = box.returncode
                report[step] = {
                    "sandbox": box.object_id,
                    "exit": code,
                    "seconds": round(time.time() - started, 1),
                }
                if code != 0:
                    raise RuntimeError(f"{step} failed with exit {code}; no GPU was allocated")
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
        writer = control.exec("bash", "-c", "cat > /opt/sema/provider.json")
        writer.stdin.write(json.dumps(provider_config).encode())
        writer.stdin.write_eof()
        writer.stdin.drain()  # Modal stdin is buffered until drained
        writer.wait()
        control.exec(
            "bash",
            "-c",
            "SEMA_MODAL_PROVIDER_CONFIG=/opt/sema/provider.json exec /sema-app controller "
            "--provider exec --provider-command 'python3 /opt/sema/modal_provider.py' --id ctl "
            f"--cluster {cluster} --ttl 10s --idle-after 120s --max-allocations 2",
            ">/tmp/ctl.log 2>&1",
        )
        spec_file = Path(args.workdir_local) / "spec.json"
        spec_file.write_text(json.dumps(dict(spec, scaling={"min_warm": 1, "max_replicas": 2})))
        env = dict(os.environ, SEMA_API_URL=api, SEMA_API_KEY=key)
        subprocess.run(
            [args.host_cli, "app", "deploy", "--spec", str(spec_file)],
            env=env,
            check=True,
            capture_output=True,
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
        }
        threading.Thread(target=watch_allocations, args=(ctx, stop), daemon=True).start()
        for phase in the_plan["phases"]:
            if "sessions" in phase:
                report["phases"].append(load_phase(phase, ctx))
                continue
            start, ok = time.time(), False
            if phase.get("release_all"):
                subprocess.run(
                    [args.host_cli, "app", "delete", "--name", spec["name"]],
                    env=env,
                    check=False,
                    capture_output=True,
                    timeout=60,
                )
            while time.time() - start < phase["timeout_s"]:
                status = http("GET", f"{api}/v1/apps/{spec['name']}", key)["status"]["replicas"]
                if phase.get("wait_ready") and status.get("ready", 0) >= phase["wait_ready"]:
                    ok = True
                elif phase.get("wait_allocations") and ctx.get("live") == phase["wait_allocations"]:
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
        report["remaining_tagged_after_sweep"] = sweep(modal, app, cluster)
        if control is not None:
            control.terminate(wait=True)
            report["control_plane_terminated"] = control.poll() is not None
        report["cleanup_confirmed"] = report["remaining_tagged_after_sweep"] == 0 and report.get(
            "control_plane_terminated", control is None
        )
        if volume_name:
            try:
                modal.Volume.objects.delete(volume_name)
                report["cache_volume_deleted"] = True
            except Exception as error:
                report["cache_volume_deleted"] = f"not confirmed: {type(error).__name__}"
        if registry is not None and report["cleanup_confirmed"]:
            app_run.registry_update(registry, run_id, "s45-fleet", args.owner, 0, resolved=True)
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
    the_plan = json.loads(Path(args.plan).read_text())
    if (
        not args.owner
        or app_run.plan_digest(the_plan) != the_plan["plan_sha256"]
        or not all(os.environ.get(k) for k in ("MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET"))
    ):
        raise ValueError("plan digest mismatch or process credentials missing; nothing claimed")
    for name, digest in the_plan["sources"].items():
        if sha(ROOT / name) != digest:
            raise ValueError("source changed since plan: " + name)
    if (
        sha(args.binary) != the_plan["binary_sha256"]
        or sha(args.host_cli) != the_plan["host_cli_sha256"]
    ):
        raise ValueError("binaries changed since plan")
    reservation = app_run.claim(Path(args.ledger), args.authorization, the_plan, args.budget_usd)
    import modal

    report = campaign(modal, the_plan, args, reservation, registry=Path(args.registry))
    Path(args.output).write_text(json.dumps(report, indent=2) + "\n")
    print(
        json.dumps(
            {"pass": report["evaluation"]["pass"], "cleanup_confirmed": report["cleanup_confirmed"]}
        )
    )


if __name__ == "__main__":
    main()
