"""Release canary: a synthetic customer that deploys reference apps through the public CLI (ADR-145).

    python3 infra/canary/canary.py run --env stage --dry-run           # plan and worst-case cost only
    python3 infra/canary/canary.py run --env stage                     # CPU app only
    python3 infra/canary/canary.py run --env prod --allow-gpu          # CPU and 8B GPU app
    python3 infra/canary/canary.py sweep --env prod                    # delete leftover canary apps
    python3 infra/canary/canary.py report --env prod --days 7 [--html out.html]
    python3 infra/canary/canary.py fault --env stage --case worker-kill --apps gpu-8b --allow-gpu
    python3 infra/canary/canary.py pin-weights --app gpu-8b --revision <40-hex commit>
    python3 infra/canary/canary.py rotate-keys --env stage            # a signed-in owner of the canary org

Exit codes: 0 passed, 1 failed, 2 refused before acting, 3 teardown not confirmed.
Every run that is not --dry-run acts on the environment and may rent machines; GPU apps need
--allow-gpu. Credentials: AWS from AWS_PROFILE or the CI role (SSM keys, S3 results, CloudWatch);
the canary's own service keys from SSM (or SEMA_CANARY_* variables with --keys env).
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from datetime import UTC, datetime, timedelta
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))

import canary_apps  # noqa: E402
import canary_config  # noqa: E402
import canary_report  # noqa: E402
import canary_store  # noqa: E402
from canary_cli import CanaryRefused, SemaCli, check_service_key, fetch_published  # noqa: E402
from canary_run import REFUSED, CanaryRun, Key, RunOptions, plan_steps, worst_case_usd  # noqa: E402

KEY_ENV = "SEMA_CANARY_DEPLOY_KEY"
KEY_TTL_DAYS = 30


def log(message: str) -> None:
    print(f"[canary {datetime.now().strftime('%H:%M:%S')}] {message}", file=sys.stderr, flush=True)


# -- keys ----------------------------------------------------------------------------------------


def parse_key(value: str | None) -> Key | None:
    """A stored key: JSON {"token", "expires_at"} (rotate-keys) or a bare token."""
    if not value:
        return None
    value = value.strip()
    if value.startswith("{"):
        raw = json.loads(value)
        expires = raw.get("expires_at")
        return Key(
            raw.get("token", ""),
            datetime.fromisoformat(expires.replace("Z", "+00:00")) if expires else None,
        )
    return Key(value)


def ssm_keys(prefix: str, aws=canary_store.aws_cli):
    cache: dict[str, Key | None] = {}

    def lookup(name: str) -> Key | None:
        if name not in cache:
            path = f"{prefix}/deploy-key" if name == "deploy" else f"{prefix}/session-key/{name}"
            try:
                raw = json.loads(aws("ssm", "get-parameter", "--name", path, "--with-decryption"))
                cache[name] = parse_key(raw["Parameter"]["Value"])
            except RuntimeError as error:
                if "ParameterNotFound" not in str(error):
                    raise
                cache[name] = None
        return cache[name]

    return lookup


def env_keys(environ=os.environ):
    def lookup(name: str) -> Key | None:
        variable = (
            KEY_ENV
            if name == "deploy"
            else "SEMA_CANARY_SESSION_KEY_" + re.sub(r"\W", "_", name).upper()
        )
        return parse_key(environ.get(variable))

    return lookup


# -- environment wiring ----------------------------------------------------------------------------


def environment_outputs(env_name: str) -> dict:
    """The environment's API origin and artifact bucket, from its Terraform outputs."""
    sys.path.insert(0, str(ROOT / "infra/deploy"))
    import semafore_deploy

    env = semafore_deploy.Environment(semafore_deploy.ENVS[env_name])
    env.load_outputs()
    return {"api_origin": env.api_origin, "bucket": env.outputs["artifact_bucket"]}


def build_clis(
    config,
    env,
    origin: str,
    deploy_key: Key,
    workdir: Path,
    candidate: Path | None,
    published_version: str,
    use_published: bool,
) -> dict[str, SemaCli]:
    clis = {}
    common = {"origin": origin, "org": env.canary_org, "deploy_key": deploy_key.token}
    if candidate is not None:
        clis["candidate"] = SemaCli(
            binary=candidate, role="candidate", home=workdir / "home-candidate", **common
        )
    if use_published:
        path, version = fetch_published(
            config.published_cli_origin, workdir / "published", published_version
        )
        log(f"published CLI {version}")
        clis["published"] = SemaCli(
            binary=path, role="published", home=workdir / "home-published", **common
        )
    if not clis:
        raise CanaryRefused("no CLI to run: give --candidate-cli or allow the published CLI")
    return clis


def run_canary(
    env_name: str,
    *,
    only_apps: tuple[str, ...] = (),
    allow_gpu: bool = False,
    candidate_cli: Path | None = None,
    published_version: str = "",
    use_published: bool = True,
    trigger: str = "manual",
    release_version: str = "",
    api_origin: str = "",
    bucket: str = "",
    keys: str = "ssm",
    local_results: Path | None = None,
    workdir: Path | None = None,
    fault: str = "",
    config_path: Path = canary_config.CONFIG_PATH,
    bootstrap: bool = False,
) -> tuple[int, dict]:
    """Run the canary; also the entry point semafore_deploy.py's release gate calls."""
    config = canary_config.load(config_path)
    env = config.environment(env_name)
    if not env.enabled:
        raise CanaryRefused(
            f"the canary is not enabled for {env_name} (canary.json environments.{env_name}.enabled)"
        )
    if not (api_origin or env.api_origin) or not (bucket or env.results_bucket or local_results):
        outputs = environment_outputs(env_name)
        api_origin = api_origin or env.api_origin or outputs["api_origin"]
        bucket = bucket or env.results_bucket or outputs["bucket"]
    origin = api_origin or env.api_origin
    key_source = env_keys() if keys == "env" else ssm_keys(env.key_parameter_prefix)
    deploy_key = key_source("deploy")
    if deploy_key is None:
        raise CanaryRefused(
            f"no deploy key at {env.key_parameter_prefix}/deploy-key (run rotate-keys)"
        )
    workdir = workdir or Path(tempfile.mkdtemp(prefix="sema-canary-"))
    store = (
        canary_store.LocalStore(local_results)
        if local_results
        else canary_store.S3Store(bucket or env.results_bucket)
    )
    metrics = (
        canary_store.Metrics(env_name)
        if local_results
        else canary_store.CloudWatchMetrics(env_name)
    )
    clis = build_clis(
        config, env, origin, deploy_key, workdir, candidate_cli, published_version, use_published
    )
    options = RunOptions(
        env=env,
        config=config,
        clis=clis,
        keys=key_source,
        store=store,
        metrics=metrics,
        workdir=workdir,
        only_apps=only_apps,
        allow_gpu=allow_gpu,
        trigger=trigger,
        release_version=release_version,
        bootstrap=bootstrap,
    )
    if fault:
        import canary_faults

        run = canary_faults.FaultRun(options, fault, fault_tools(env_name))
    else:
        run = CanaryRun(options)
    code = run.execute()
    log(
        f"{run.record['outcome']}: {run.record.get('failures') or 'all steps passed'} (record {workdir}/{run.run_id}.json)"
    )
    return code, run.record


def fault_tools(env_name: str):
    import canary_faults

    sys.path.insert(0, str(ROOT / "infra/deploy"))
    sys.path.insert(0, str(ROOT / "infra/validation"))
    import semafore_deploy
    import staging_nebius

    env = semafore_deploy.Environment(semafore_deploy.ENVS[env_name])
    env.load_outputs()

    def restart_api() -> None:
        env.ssm(env.nodes()["api"], "systemctl restart sema-stage.service", timeout=120)

    return canary_faults.FaultTools(
        nebius=staging_nebius.nebius_cli,
        aws=canary_store.aws_cli,
        nebius_project=semafore_deploy.NEBIUS["project"],
        restart_api=restart_api,
    )


# -- commands --------------------------------------------------------------------------------------


SWEEP_LOCK_S = 2 * 3600


def cmd_run(args, fault: str = "") -> int:
    config = canary_config.load(Path(args.config))
    env = config.environment(args.env)
    apps = tuple(a for a in args.apps.split(",") if a) if args.apps else ()
    if args.dry_run:
        roles = {"published"} | ({"candidate"} if args.candidate_cli else set())
        steps = plan_steps(config.apps_for(env, apps), roles)
        print(
            json.dumps(
                {
                    "environment": env.name,
                    "enabled": env.enabled,
                    "canary_org": env.canary_org or None,
                    "steps": [
                        {
                            "app": s.app.key,
                            "name": s.app.name,
                            "cli": s.role,
                            "gpu": s.app.uses_gpu,
                            "ready_timeout_s": s.app.ready_timeout_s,
                            "weights_pinned": s.app.weights_pinned,
                        }
                        for s in steps
                    ],
                    "worst_case_usd": worst_case_usd(config, steps),
                    "max_run_usd": env.max_run_usd,
                    "needs_allow_gpu": any(s.app.uses_gpu for s in steps),
                },
                indent=2,
            )
        )
        return 0
    try:
        code, _ = run_canary(
            args.env,
            only_apps=apps,
            allow_gpu=args.allow_gpu,
            candidate_cli=Path(args.candidate_cli).resolve() if args.candidate_cli else None,
            published_version=args.published_version,
            use_published=not args.no_published,
            trigger=args.trigger if not fault else "fault",
            release_version=args.release_version,
            api_origin=args.api_origin,
            bucket=args.results_bucket,
            keys=args.keys,
            local_results=Path(args.local_results) if args.local_results else None,
            workdir=Path(args.workdir) if args.workdir else None,
            fault=fault,
            config_path=Path(args.config),
            bootstrap=getattr(args, "bootstrap", False),
        )
    except CanaryRefused as refusal:
        log(f"refused: {refusal}")
        return REFUSED
    return code


def cmd_fault(args) -> int:
    return cmd_run(args, fault=args.case)


def cmd_sweep(args) -> int:
    """Release leftover canary apps when no run holds the lock (no deploys, CPU only)."""
    config = canary_config.load(Path(args.config))
    env = config.environment(args.env)
    if not env.enabled:
        log(f"the canary is not enabled for {args.env}; nothing to sweep")
        return 0
    outputs = {} if (env.api_origin and env.results_bucket) else environment_outputs(args.env)
    store = canary_store.S3Store(env.results_bucket or outputs["bucket"])
    key = ssm_keys(env.key_parameter_prefix)("deploy")
    if key is None:
        log("no deploy key; cannot sweep")
        return REFUSED
    workdir = Path(tempfile.mkdtemp(prefix="sema-canary-sweep-"))
    metrics = canary_store.CloudWatchMetrics(args.env)
    try:
        clis = build_clis(
            config, env, env.api_origin or outputs["api_origin"], key, workdir, None, "", True
        )
        run = CanaryRun(
            RunOptions(
                env=env,
                config=config,
                clis=clis,
                keys=lambda _name: None,
                store=store,
                metrics=metrics,
                workdir=workdir,
                trigger="sweep",
            )
        )
        try:
            # Holding the run lock means no canary run is deploying while this releases apps.
            canary_store.acquire_lock(store, run.run_id, datetime.now(UTC), SWEEP_LOCK_S)
        except canary_store.LockHeld as held:
            log(f"{held}; not sweeping")
            return 0
        try:
            run.sweep()
            run.audit()
        finally:
            canary_store.release_lock(store, run.run_id)
    finally:
        shutil.rmtree(workdir, ignore_errors=True)
    swept, leaks = run.record.get("swept", []), sorted(set(run.leaks))
    for name in swept:
        log(f"released leftover {name}")
    metrics.add("SweptApps", len(swept), "Count")
    metrics.add("TeardownFailed", 1 if leaks else 0, "Count")
    metrics.flush()
    if leaks:
        log(f"could not confirm {leaks} hold nothing")
        return 3
    return 0


def cmd_report(args) -> int:
    config = canary_config.load(Path(args.config))
    env = config.environment(args.env)
    if args.local_results:
        store = canary_store.LocalStore(Path(args.local_results))
    else:
        store = canary_store.S3Store(env.results_bucket or environment_outputs(args.env)["bucket"])
    today = datetime.now(UTC).date()
    days = [(today - timedelta(days=n)).isoformat() for n in range(args.days - 1, -1, -1)]
    records = canary_store.recent_records(store, days)
    if args.html:
        Path(args.html).write_text(canary_report.html_page(records))
        log(f"wrote {args.html}")
    print(canary_report.markdown(records))
    return 0


def cmd_pin_weights(args) -> int:
    path = Path(args.config)
    raw = json.loads(path.read_text())
    app = raw["apps"][args.app]
    hub = app.setdefault("weights", {}).setdefault("huggingface", {})
    repository = args.repository or hub.get("repository", "")
    files = canary_apps.pin_weights(repository, args.revision)
    hub.update(repository=repository, revision=args.revision)
    app["weights"]["files"] = files
    canary_config.parse(raw)
    path.write_text(json.dumps(raw, indent=2) + "\n")
    total = sum(f["size"] for f in files)
    log(
        f"pinned {len(files)} files ({total / 1e9:.1f} GB) of {repository}@{args.revision[:12]} into {path.name}"
    )
    return 0


def cmd_rotate_keys(args) -> int:
    """Issue fresh canary keys with the operator's own signed-in CLI and store them in SSM."""
    config = canary_config.load(Path(args.config))
    env = config.environment(args.env)
    if not canary_config.ORG_ID.match(env.canary_org):
        raise SystemExit("set environments.<env>.canary_org first")
    ttl = KEY_TTL_DAYS * 86400
    stamp = datetime.now(UTC).strftime("%Y%m%d")

    origin = args.api_origin or env.api_origin
    if not origin:
        raise SystemExit("set environments.<env>.api_origin (or pass --api-origin) first")

    def operator(*argv: str) -> subprocess.CompletedProcess:
        # The operator's own CLI and sign-in, pinned to this environment's API.
        return subprocess.run(
            [args.sema_app, *argv],
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
            env={**os.environ, "SEMA_API_URL": origin},
        )

    # Refuse unless the configured ID names an organization whose name says it is the canary's:
    # this command signs in as a human owner, who may also own customer organizations.
    listed = operator("org", "list", "--output", "json")
    if listed.returncode != 0:
        raise SystemExit(f"org list failed: {listed.stderr.strip()[-400:]}")
    orgs = json.loads(listed.stdout or "{}").get("data") or []
    orgs = orgs.get("organizations", []) if isinstance(orgs, dict) else orgs
    match = [
        o for o in orgs if isinstance(o, dict) and o.get("id", o.get("org_id")) == env.canary_org
    ]
    if not match or "canary" not in str(match[0].get("name", "")).lower():
        raise SystemExit(
            f"{env.canary_org} is not an organization named *canary* that you belong to; refusing"
        )

    def issue(*extra: str) -> Key | None:
        done = operator(
            "org-key",
            "create",
            "--org",
            env.canary_org,
            "--ttl-seconds",
            str(ttl),
            "--output",
            "json",
            *extra,
        )
        if done.returncode != 0:
            if "HTTP 404" in done.stderr and "--app" in extra:
                return None  # a sessions:mint key needs the app to exist
            raise SystemExit(f"org-key create failed: {done.stderr.strip()[-400:]}")
        data = json.loads(done.stdout).get("data", {})
        key = Key(
            data.get("token", ""), datetime.fromisoformat(data["expires_at"].replace("Z", "+00:00"))
        )
        check_service_key(key.token, "the issued key")
        return key

    def store(name: str, key: Key) -> None:
        value = json.dumps({"token": key.token, "expires_at": key.expires_at.isoformat()})
        canary_store.aws_cli(
            "ssm",
            "put-parameter",
            "--name",
            name,
            "--type",
            "SecureString",
            "--overwrite",
            "--value",
            "file:///dev/stdin",
            stdin=value.encode(),
        )
        log(f"stored {name} (expires {key.expires_at:%Y-%m-%d})")

    # Issue everything first, so a failure part-way overwrites nothing.
    issued = {
        f"{env.key_parameter_prefix}/deploy-key": issue(
            "--name", f"canary-deploy-{stamp}", "--scopes", "apps:read,deploy:write,logs:read"
        )
    }
    missing = []
    for app in config.apps_for(env):
        key = issue(
            "--name", f"canary-session-{stamp}", "--app", app.name, "--scopes", "sessions:mint"
        )
        if key is None:
            missing.append(app.key)
        else:
            issued[f"{env.key_parameter_prefix}/session-key/{app.name}"] = key
    for name, key in issued.items():
        store(name, key)
    if missing:
        log(
            f"no session key for {missing}: those apps do not exist yet. Run `canary.py run --env "
            f"{args.env} --bootstrap --apps {','.join(missing)}` (it deploys and suspends them), "
            "then rotate-keys again"
        )
    log(
        "old canary keys stay valid until they expire; revoke them with `sema-app org-key revoke` if needed"
    )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--config", default=str(canary_config.CONFIG_PATH))
    sub = parser.add_subparsers(dest="command", required=True)

    def run_flags(p):
        p.add_argument("--env", required=True, choices=("stage", "prod"))
        p.add_argument(
            "--apps", default="", help="comma-separated app keys (default: the environment's list)"
        )
        p.add_argument(
            "--allow-gpu", action="store_true", help="allow apps that rent GPUs (they cost money)"
        )
        p.add_argument("--candidate-cli", help="the sema-app binary being released")
        p.add_argument(
            "--published-version", default="", help="published CLI version (default: latest)"
        )
        p.add_argument(
            "--no-published", action="store_true", help="do not download the published CLI"
        )
        p.add_argument("--release-version", default="")
        p.add_argument("--api-origin", default="")
        p.add_argument("--results-bucket", default="")
        p.add_argument("--local-results", help="keep results in this directory, send no metrics")
        p.add_argument("--keys", choices=("ssm", "env"), default="ssm")
        p.add_argument("--workdir")
        p.add_argument(
            "--dry-run",
            action="store_true",
            help="print the plan and worst-case cost; touch nothing",
        )

    p = sub.add_parser("run")
    run_flags(p)
    p.add_argument("--trigger", default="manual", choices=("manual", "release", "nightly"))
    p.add_argument(
        "--bootstrap",
        action="store_true",
        help="create the apps without testing them, so rotate-keys can issue their session keys",
    )
    p.set_defaults(func=cmd_run)
    p = sub.add_parser("fault")
    run_flags(p)
    p.add_argument("--case", required=True, choices=canary_config.FAULTS)
    p.set_defaults(func=cmd_fault)
    p = sub.add_parser("sweep")
    p.add_argument("--env", required=True, choices=("stage", "prod"))
    p.set_defaults(func=cmd_sweep)
    p = sub.add_parser("report")
    p.add_argument("--env", required=True, choices=("stage", "prod"))
    p.add_argument("--days", type=int, default=7)
    p.add_argument("--html")
    p.add_argument("--local-results")
    p.set_defaults(func=cmd_report)
    p = sub.add_parser("pin-weights")
    p.add_argument("--app", required=True)
    p.add_argument("--repository", default="")
    p.add_argument("--revision", required=True)
    p.set_defaults(func=cmd_pin_weights)
    p = sub.add_parser("rotate-keys")
    p.add_argument("--env", required=True, choices=("stage", "prod"))
    p.add_argument(
        "--sema-app", default="sema-app", help="your signed-in CLI (an owner of the canary org)"
    )
    p.add_argument("--api-origin", default="", help="defaults to the environment's api_origin")
    p.set_defaults(func=cmd_rotate_keys)
    return parser


def main() -> None:
    args = build_parser().parse_args()
    sys.exit(args.func(args))


if __name__ == "__main__":
    main()
