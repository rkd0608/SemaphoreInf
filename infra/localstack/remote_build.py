"""Opt-in hosted ADR-124 qualification on the same paid-run harness; never a default row."""

import base64
import hashlib
import ipaddress
import json
import re
import shlex
import shutil
import time
from datetime import UTC, datetime
from pathlib import Path

import target as caps


def validate_controls(plan, *, gpu=False):
    """Refuse an unfrozen or unbounded build cohort before any hosted operation."""
    controls = plan.get("plan29_remote_build")
    required = {
        "base_image",
        "config_sha256",
        "ami_manifest_sha256",
        "namespace",
        "image",
        "region",
        "account",
        "private_probe_url",
        "timeout_s",
        "security_group",
        "subnet",
        "supervisor_security_group",
        "transfer_ipv4",
        "dependency_ipv4_cidrs",
    }
    if not isinstance(controls, dict) or set(controls) != required:
        raise ValueError(
            "remote builds require the exact frozen Plan29 service, AMI and probe controls"
        )
    if any(
        not isinstance(controls[key], str)
        for key in required - {"timeout_s", "dependency_ipv4_cidrs"}
    ):
        raise ValueError("remote build identities must be strings")
    for key in ("config_sha256", "ami_manifest_sha256"):
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", str(controls[key])):
            raise ValueError("remote build inputs require exact SHA-256 pins")
    if not re.fullmatch(r"docker.io/library/python@sha256:[0-9a-f]{64}", controls["base_image"]):
        raise ValueError("remote build fixture requires one pinned public Python Linux amd64 base")
    if not re.fullmatch(r"[a-zA-Z0-9_-]{1,48}", controls["namespace"]):
        raise ValueError("invalid remote build namespace")
    if not re.fullmatch(r"ami-[0-9a-f]{8,17}", controls["image"]):
        raise ValueError("a baked remote build AMI is required")
    if any(
        not re.fullmatch(r"sg-[0-9a-f]{8,17}", controls[k])
        for k in ("security_group", "supervisor_security_group")
    ) or not re.fullmatch(r"subnet-[0-9a-f]{8,17}", controls["subnet"]):
        raise ValueError("build network requires frozen security groups and private subnet")
    transfer = ipaddress.IPv4Address(controls["transfer_ipv4"])
    if not transfer.is_private or transfer.is_loopback or transfer.is_link_local:
        raise ValueError("build transfer must use a private routed IPv4 address")
    dependencies = controls["dependency_ipv4_cidrs"]
    if (
        not isinstance(dependencies, list)
        or not 1 <= len(dependencies) <= 50
        or len(set(dependencies)) != len(dependencies)
    ):
        raise ValueError("build dependencies require 1-50 unique frozen public IPv4 CIDRs")
    for cidr in dependencies:
        network = ipaddress.IPv4Network(cidr)
        if (
            network.prefixlen < 24
            or not network.network_address.is_global
            or not network.broadcast_address.is_global
        ):
            raise ValueError("build dependency CIDRs must be public /24 or narrower")
    aws = plan.get("inputs", {}).get("aws", {})
    if controls["account"] != aws.get("account_id") or controls["region"] != aws.get("region"):
        raise ValueError("build guest scope must match the frozen paid account and region")
    from urllib.parse import urlsplit

    probe = urlsplit(controls["private_probe_url"])
    try:
        address = ipaddress.IPv4Address(probe.hostname)
        if probe.port is not None and not 1 <= probe.port <= 65535:
            raise ValueError("invalid probe port")
    except ValueError as error:
        raise ValueError("private probe requires a numeric private IPv4 address") from error
    if (
        probe.scheme not in ("http", "https")
        or not address.is_private
        or address.is_loopback
        or address.is_link_local
        or probe.username
        or probe.password
        or probe.query
        or probe.fragment
    ):
        raise ValueError("private probe must target a frozen private control-plane URL")
    if address == transfer and (probe.port or (443 if probe.scheme == "https" else 80)) == 443:
        raise ValueError("the denied probe must differ from the allowed transfer endpoint")
    timeout = controls["timeout_s"]
    if type(timeout) is not int or not 300 <= timeout <= 1800:
        raise ValueError("remote build timeout must be 300-1800 seconds")
    required_time = timeout + 3600 if gpu else 4 * timeout + 600
    if plan.get("max_wall_clock_s", 0) < required_time:
        raise ValueError(
            "remote GPU delivery needs one build and 3600s boot/load/release allowance"
            if gpu
            else "remote build qualification needs four attempt allowances and cleanup time"
        )
    return controls


def validate_image_controls(plan, *, gpu=False):
    """Bind the baked ingredients to the service, and refuse stale local recipes."""
    from remote_build_prepare import ROOT, encoded, sha, validate_manifest

    controls = validate_controls(plan, gpu=gpu)
    manifest = validate_manifest(plan.get("plan29_build_ami_manifest"))
    if "sha256:" + sha(encoded(manifest)) != controls["ami_manifest_sha256"]:
        raise ValueError("build AMI manifest differs from the frozen service pin")
    if any(manifest[k] != controls[k] for k in ("account", "region", "transfer_ipv4")):
        raise ValueError("build AMI ingredients differ from the frozen pool")
    for name, expected in manifest["recipe"].items():
        if sha((ROOT / "infra/build-ami" / name).read_bytes()) != expected:
            raise ValueError("build AMI recipe changed; prepare and bake a new image")
    return manifest


def validate_gpu_controls(plan, assets=None):
    """Use the existing real-model fixture/device gate, with no CPU fallback."""
    from gpu_workers import r7_requirement
    from llm_fixture import COMMAND, ENV

    controls = plan.get("plan29_remote_build_gpu")
    if not isinstance(controls, dict) or set(controls) != {
        "base_image",
        "fixture_spec_sha256",
        "model_manifest_sha256",
    }:
        raise ValueError("remote GPU delivery requires frozen base, fixture and model pins")
    if not re.fullmatch(
        r"docker.io/vllm/vllm-openai@sha256:[0-9a-f]{64}", str(controls["base_image"])
    ):
        raise ValueError("remote GPU delivery requires the pinned public vLLM fixture base")
    if any(
        not re.fullmatch(r"[0-9a-f]{64}", str(controls[k]))
        for k in ("fixture_spec_sha256", "model_manifest_sha256")
    ):
        raise ValueError("remote GPU fixture inputs require exact SHA-256 pins")
    if reason := r7_requirement(plan.get("inputs", {})):
        raise ValueError(reason)
    if assets is not None:
        fixture = plan.get("fixtures", {}).get("http_llm", {})
        spec_path = assets / fixture.get("spec", "http_llm-spec.json")
        model_path = assets / "model-manifest.json"
        for path, key in (
            (spec_path, "fixture_spec_sha256"),
            (model_path, "model_manifest_sha256"),
        ):
            if (
                hashlib.sha256(path.read_bytes()).hexdigest() != controls[key]
                or plan.get("artifacts", {}).get(str(path.relative_to(assets))) != controls[key]
            ):
                raise ValueError("remote GPU fixture differs from frozen artifact pins")
        models = json.loads(model_path.read_bytes())["models"]
        spec = json.loads(spec_path.read_bytes())
        gpu = plan["inputs"]["nebius"]["gpu"]
        if (
            models["http_llm"]["image"] != controls["base_image"]
            or spec.get("gpu") != gpu
            or spec.get("protocol") != "http_stream"
            or spec.get("command") != COMMAND
            or spec.get("env") != ENV
            or not spec.get("artifacts", {}).get("files")
        ):
            raise ValueError("remote GPU fixture base/device/weights/transport differs")
        source = assets / fixture.get("artifact_source", "bundles/http_llm")
        for row in spec["artifacts"]["files"]:
            path = source / row["path"]
            if (
                path.is_symlink()
                or not path.resolve().is_relative_to(source.resolve())
                or path.stat().st_size != row["size"]
            ):
                raise ValueError("remote GPU weights differ from the frozen manifest")
            with path.open("rb") as stream:
                if "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() != row["sha256"]:
                    raise ValueError("remote GPU weights differ from the frozen manifest")
    return controls


def dockerfile(controls, mode, *, python="python"):
    """Run real denial probes inside the untrusted build, then a bounded selected fault."""
    from urllib.parse import urlsplit

    private = urlsplit(controls["private_probe_url"])
    destinations = [
        ("169.254.169.254", 80),
        (private.hostname, private.port or (443 if private.scheme == "https" else 80)),
    ]
    probe = (
        "import socket\n"
        "socket.setdefaulttimeout(2)\n"
        f"for address in {destinations!r}:\n"
        " try:\n"
        "  connection=socket.create_connection(address,timeout=2)\n"
        " except (OSError,TimeoutError):\n"
        "  continue\n"
        " connection.close()\n"
        " raise RuntimeError('private build egress was allowed')\n"
        "print('sema-private-egress-denied',flush=True)\n"
    )
    action = {
        "success": "sleep 30",
        "failure": "exit 19",
        "cancel": "sleep 120",
        "worker-loss": "sleep 120",
    }[mode]
    return (
        f"FROM {controls['base_image']}\n"
        f"RUN {python} -c {shlex.quote('exec(' + repr(probe) + ')')}\n"
        f"RUN printf 'sema-build-{mode}\\n'; {action}\n"
    )


def ran_marker(raw, marker):
    """Require a BuildKit RUN output line, not its echoed Dockerfile instruction."""
    return (
        re.search(rb"(?m)^#\d+ [0-9.]+ " + re.escape(marker.encode()) + rb"\s*$", raw) is not None
    )


def run_remote_build(run, *, gpu=False):
    """Exercise real build, disconnect, failure, cancellation and worker-loss paths."""
    from workloads import first_prepared_reply, prepared_content_check

    controls = validate_controls(run.stack.runner.plan, gpu=gpu)
    image_manifest = validate_image_controls(run.stack.runner.plan, gpu=gpu)
    gpu_controls = validate_gpu_controls(run.stack.runner.plan, run.stack.assets) if gpu else None
    if not hasattr(run.stack, "build_inventory"):
        raise caps.Unsupported("target lacks scoped build guest inventory/fault support")
    service = json.loads(run.stack.cli("deploy-operation", "service", "--org", run.org))["data"]
    expected = {
        k: controls[k]
        for k in ("config_sha256", "ami_manifest_sha256", "namespace", "image", "region", "account")
    }
    if any(service.get(k) != value for k, value in expected.items()):
        raise ValueError("live automatic build service differs from the frozen paid inputs")
    evidence = run.outcome["steps"]["remote_build"] = {"service": service, "cases": []}
    evidence["image"] = run.stack.verify_build_image(controls, image_manifest)
    evidence["network"] = run.stack.verify_build_network(controls)
    timeout = controls["timeout_s"]
    if gpu:
        from workloads import fixture_spec_path

        run.kind, run.fixture = "http_stream", "http_llm"
        fixture = json.loads(fixture_spec_path(run.stack, "http_llm").read_bytes())
    else:
        fixture = json.loads((run.stack.assets / "websocket-spec.json").read_text())
    manifest = fixture.get("artifacts")
    if not manifest or not manifest.get("files"):
        raise ValueError("remote build qualification requires the pinned uploaded-weight fixture")
    if int(service.get("weight_preparation_max_bytes", "0")) < sum(
        f["size"] for f in manifest["files"]
    ):
        raise ValueError("live managed weight preparation cannot admit the frozen fixture")
    if not gpu and fixture.get("gpu", {}).get("count", 0) != 0:
        raise ValueError("remote build qualification requires the CPU fixture")
    fixture.update(recycle="reuse", scaling={"min_warm": 1, "max_replicas": 1})
    run.begin()

    def cli(project, *args, duration=timeout):
        # The absolute frozen CLI runs with an empty search path: no customer Docker/BuildKit.
        empty = project / "empty-path"
        empty.mkdir(exist_ok=True)
        return caps.run_command(
            [run.stack.cli_path, *args],
            cwd=project,
            env=run.stack.cli_env(PATH=str(empty), SEMA_REGISTRY="", SEMA_API_DIAGNOSTICS="1"),
            timeout=min(duration + 15, run.stack.seconds_left()),
            stop_grace=5,
            label="remote build qualification",
        )

    def operation(project, app):
        receipts = list((project / ".sema/remote-deployments").glob("*.json"))
        if len(receipts) != 1:
            raise ValueError("remote build client lacks one durable receipt")
        saved = json.loads(receipts[0].read_text())
        if saved.get("organization") != run.org or saved.get("app") != app:
            raise ValueError("remote build receipt target differs")
        op = saved["operation_id"]
        return json.loads(
            cli(
                project,
                "deploy-operation",
                "status",
                "--org",
                run.org,
                "--app",
                app,
                "--operation",
                op,
            )
        ), op

    def logs(project, app, op):
        cursor, chunks, count = -1, [], 0
        while True:
            page = json.loads(
                cli(
                    project,
                    "deploy-operation",
                    "logs",
                    "--org",
                    run.org,
                    "--app",
                    app,
                    "--operation",
                    op,
                    "--after",
                    str(cursor),
                )
            )
            for chunk in page:
                if chunk["sequence"] != cursor + 1:
                    raise ValueError("hosted build log replay has a gap or duplicate")
                content = base64.b64decode(chunk["content"], validate=True)
                count += len(content)
                if count > 10 << 20:
                    raise ValueError("hosted build logs exceeded their bound")
                chunks.append(content)
                cursor += 1
            if len(page) < 16:
                return b"".join(chunks)

    for mode in ("success",) if gpu else ("success", "failure", "cancel", "worker-loss"):
        project = run.dir / mode
        project.mkdir()
        app = run.app if mode == "success" else f"{run.app[:18]}-{mode.replace('-', '')}"
        spec = {**fixture, "name": app}
        if mode == "success":
            if not gpu and spec.get("command", [])[:3] != ["python", "-u", "-c"]:
                raise ValueError("remote build weight probe requires the frozen Python fixture")
            if not gpu:
                spec["command"] = [
                    *spec["command"][:3],
                    prepared_content_check(manifest) + spec["command"][3],
                ]
            source_weights = run.stack.assets / (
                run.stack.runner.plan["fixtures"]["http_llm"]["artifact_source"]
                if gpu
                else "bundle"
            )
            shutil.copytree(source_weights, project / "weights")
        else:
            spec.pop("artifacts", None)
        (project / "app.json").write_text(json.dumps(spec))
        build_controls = {**controls, **({"base_image": gpu_controls["base_image"]} if gpu else {})}
        source = dockerfile(build_controls, mode, python="python3" if gpu else "python")
        (project / "Dockerfile").write_text(source)
        started = datetime.now(UTC)
        case = {"mode": mode, "dockerfile_sha256": hashlib.sha256(source.encode()).hexdigest()}
        case["probe_baseline"] = run.stack.verify_build_probe(controls)
        evidence["cases"].append(case)
        # All rows disconnect first. A short CLI wait does not cancel the server operation.
        try:
            cli(
                project,
                "deploy",
                "--remote-build",
                "--org",
                run.org,
                "--timeout",
                "10s",
                duration=30,
            )
        except caps.CommandFailed:
            pass
        status, op = operation(project, app)
        case.update(operation_id=op, initial=status)
        deadline = time.monotonic() + timeout
        if mode in ("cancel", "worker-loss"):
            marker = f"sema-build-{mode}".encode()
            while time.monotonic() < deadline:
                if status.get("build_attempt_id") and ran_marker(
                    logs(project, app, op), marker.decode()
                ):
                    break
                time.sleep(1)
                status, _ = operation(project, app)
            else:
                raise ValueError("fault target has no positively observed executing build")
            if mode == "cancel":
                cli(
                    project,
                    "deploy-operation",
                    "cancel",
                    "--org",
                    run.org,
                    "--app",
                    app,
                    "--operation",
                    op,
                )
            else:
                case["fault_inventory"] = run.stack.build_inventory(
                    controls, status["build_attempt_id"], terminate=True
                )
        if mode == "success":
            case["wait_output"] = cli(
                project,
                "deploy-operation",
                "wait",
                "--org",
                run.org,
                "--app",
                app,
                "--operation",
                op,
                "--timeout",
                f"{timeout}s",
            )[-10000:]
            # Repeating deploy must recover the same source/job/result, without another VM.
            cli(project, "deploy", "--remote-build", "--org", run.org, "--timeout", f"{timeout}s")
        while time.monotonic() < deadline:
            status, recovered = operation(project, app)
            if recovered != op:
                raise ValueError("reconnected client changed operation identity")
            if status["state"] != "running" and status.get("build_cleanup_confirmed") is True:
                break
            time.sleep(1)
        else:
            raise ValueError("remote build terminal state or positive cleanup is missing")
        wanted = "succeeded" if mode == "success" else "cancelled" if mode == "cancel" else "failed"
        if status["state"] != wanted:
            raise ValueError(f"remote build {mode} ended as {status['state']}")
        case["terminal"] = status
        if status.get("build_config_sha256") != controls["config_sha256"]:
            raise ValueError("build operation used another service configuration")
        if mode == "success" and (
            not status.get("artifact_id") or status.get("artifacts_prepared") is not True
        ):
            raise ValueError("remote build lacks its exact verified weight preparation")
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", status.get("source_sha256", "")) or status.get(
            "build_job_id", ""
        ) + "-f1" != status.get("build_attempt_id"):
            raise ValueError("remote build lacks its exact source/job/attempt join")
        raw_logs = logs(project, app, op)
        if not ran_marker(raw_logs, f"sema-build-{mode}"):
            raise ValueError("build result lacks its observed RUN output")
        log_path = project / "build-output.log"
        log_path.write_bytes(raw_logs)
        case["logs"] = {
            "path": str(log_path.relative_to(run.dir)),
            "sha256": hashlib.sha256(raw_logs).hexdigest(),
        }
        case["inventory"] = run.stack.build_inventory(controls, status["build_attempt_id"])
        if mode == "success":
            if not ran_marker(raw_logs, "sema-private-egress-denied"):
                raise ValueError("build log lacks the real metadata/private egress denial probes")
            current = run.status()
            if (
                current.get("active_revision_id") != status["revision_id"]
                or (current.get("resolved_image") or {}).get("reference")
                != status["published_image"]
            ):
                raise ValueError("remote build result differs from the serving revision")
            run.outcome["steps"]["deploy"] = {
                "revision_id": status["revision_id"],
                "remote_build_operation": op,
            }
            for scope in ("sessions:mint", "usage:read"):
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
            case["reply"] = (
                gpu_reply(run, started)
                if gpu
                else first_prepared_reply(run, "remote-built-useful", started)
            )
            # A service key in another organization must not read output or
            # cancel the original operation, even when the human owns both orgs.
            foreign = run.suite.extra_organization("build-foreign")
            refusals = case["foreign_organization_refusals"] = {}
            try:
                key = run.stack.api(
                    "org-key",
                    "create",
                    "--org",
                    foreign,
                    "--name",
                    "build-boundary",
                    "--scopes",
                    "apps:read,logs:read,deploy:write",
                )["token"]
                for action in ("status", "logs", "cancel"):
                    try:
                        run.stack.cli(
                            "deploy-operation",
                            action,
                            "--org",
                            run.org,
                            "--app",
                            app,
                            "--operation",
                            op,
                            env=run.stack.cli_env(SEMA_API_KEY=key),
                        )
                    except caps.CommandFailed as error:
                        status_code = (error.api_diagnostic or {}).get("status")
                        if status_code not in (403, 404):
                            raise ValueError(
                                "foreign refusal lacks an authorization response"
                            ) from error
                        refusals[action] = status_code
                    else:
                        raise ValueError("a foreign organization accessed the build operation")
            finally:
                run.stack.api("org", "archive", "--org", foreign)
    run.end()
    evidence["execution_complete"] = True
    evidence["qualification"] = "pending raw evidence review"


run_remote_build.needs = frozenset({caps.KILL_WORKER})


def gpu_reply(run, started):
    """Join a fresh real-device sample, 128 generated events and exact usage settlement."""
    from gpu_workers import LLM_MAX_TOKENS, base_evidence, judge, llm_probe, reader_for, snapshot

    reader = reader_for(run)
    sample = snapshot(run, reader, after=time.time())
    evidence = base_evidence(run, sample)
    # The existing GPU-01 predicate checks the profile, physical device and catalog placement.
    if (
        evidence.get("environment") != "real GPU"
        or not judge({**evidence, "reconciled": True})["GPU-01"]["pass"]
    ):
        raise ValueError("remote built model lacks a matching real GPU observation")
    path = Path(
        run.load(
            "remote-built-model",
            sessions=1,
            concurrency=1,
            session_seconds=60,
            dial_timeout_s=120,
            probe=llm_probe(),
        )
    )
    report = json.loads(path.read_bytes())
    sessions, usage = report.get("sessions") or [], report.get("usage") or {}
    if (
        len(sessions) != 1
        or sessions[0].get("outcome") != "ok"
        or sessions[0].get("attempt") != 1
        or not sessions[0].get("session_id")
        or (sessions[0].get("timing") or {}).get("stream_events") != LLM_MAX_TOKENS
        or usage.get("clean") is not True
        or usage.get("matched") != 1
    ):
        raise ValueError("remote built model lacks generated output with exact metered usage")
    useful = datetime.fromisoformat(sessions[0]["first_media_at"])
    if useful <= started:
        raise ValueError("remote built model output predates deployment")
    after = snapshot(run, reader, after=time.time())
    if (after["worker"], after["generation"]) != (sample["worker"], sample["generation"]):
        raise ValueError("remote built model moved workers during its useful-output probe")
    return {
        "gpu": evidence,
        "gpu_after": after,
        "session": sessions[0],
        "usage": usage,
        "report_sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
        "invocation_to_useful_s": (useful - started).total_seconds(),
    }


def run_remote_build_gpu(run):
    """A separate opt-in real-model delivery row; CPU faults cannot qualify this path."""
    run_remote_build(run, gpu=True)


run_remote_build_gpu.needs = frozenset({caps.KILL_WORKER})
