"""Smoke-test a Semafore engine (ADR-147): /health, then one completion from the tiny model.

Two ways to run it, neither of which this script starts on its own:

  check   probe a running engine (a deployed app through `sema-app connect`, or a container on a
          GPU host) and print a JSON report; exit 1 if either probe fails.
  command print the exact `docker run` that starts an engine's image on a GPU host with the
          catalog's smoke model mounted at /model, for an operator to run on an approved host.

The catalog's smoke model is pinned by commit; fetch it with the llm starter's fetch-weights.sh.
"""

from __future__ import annotations

import argparse
import json
import os
import shlex
import sys
import time
import urllib.error
import urllib.request
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Any

CATALOG = Path(__file__).resolve().parents[2] / "pkg" / "engines" / "catalog.json"
SERVED_NAME = "semafore-smoke"
PROMPT = "The capital of France is"


@dataclass(frozen=True)
class Probe:
    name: str
    ok: bool
    status: int
    seconds: float
    detail: str


def load_catalog(path: Path = CATALOG) -> dict[str, Any]:
    return json.loads(path.read_text())


def engine(catalog: dict[str, Any], ref: str) -> dict[str, Any]:
    for entry in catalog.get("engines", []):
        if entry.get("ref") == ref:
            return entry
    raise SystemExit(f"unknown engine {ref!r}")


def _request(url: str, body: dict | None, token: str, timeout: float) -> tuple[int, bytes]:
    data = json.dumps(body).encode() if body is not None else None
    request = urllib.request.Request(url, data=data, method="POST" if data else "GET")
    if data:
        request.add_header("Content-Type", "application/json")
    if token:
        request.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return response.status, response.read(1 << 20)
    except urllib.error.HTTPError as error:
        return error.code, error.read(4096)


def probe_health(base: str, token: str, timeout: float = 30) -> Probe:
    began = time.monotonic()
    try:
        status, _ = _request(base.rstrip("/") + "/health", None, token, timeout)
    except OSError as error:
        return Probe("health", False, 0, time.monotonic() - began, str(error))
    return Probe("health", status == 200, status, time.monotonic() - began, "")


def probe_completion(base: str, token: str, model: str, timeout: float = 120) -> Probe:
    body = {"model": model, "prompt": PROMPT, "max_tokens": 8, "temperature": 0}
    began = time.monotonic()
    try:
        status, raw = _request(base.rstrip("/") + "/v1/completions", body, token, timeout)
    except OSError as error:
        return Probe("completion", False, 0, time.monotonic() - began, str(error))
    elapsed = time.monotonic() - began
    if status != 200:
        return Probe("completion", False, status, elapsed, raw[:300].decode("utf-8", "replace"))
    try:
        text = json.loads(raw)["choices"][0]["text"]
    except (ValueError, KeyError, IndexError, TypeError):
        return Probe("completion", False, status, elapsed, "no choices[0].text in the reply")
    ok = isinstance(text, str) and text.strip() != ""
    return Probe("completion", ok, status, elapsed, text[:80] if ok else "empty completion")


def check(base: str, token: str, model: str) -> dict[str, Any]:
    probes = [probe_health(base, token)]
    if probes[0].ok:
        probes.append(probe_completion(base, token, model))
    return {"ok": all(p.ok for p in probes) and len(probes) == 2, "probes": [asdict(p) for p in probes]}


def docker_command(entry: dict[str, Any], weights: str, port: int = 8000) -> list[str]:
    """`docker run` for the engine's published image; refuses an unpublished entry."""
    image = entry.get("image", "")
    if not image or "@sha256:" not in image:
        raise SystemExit(f"{entry['ref']} has no published image yet ({entry.get('status')})")
    if not os.path.isabs(weights):
        raise SystemExit("--weights must be an absolute path")
    return [
        "docker", "run", "--rm", "--gpus", "all", "-p", f"127.0.0.1:{port}:8000",
        "-v", f"{weights}:/model:ro", "-e", "HF_HUB_OFFLINE=1", "-e", "VLLM_NO_USAGE_STATS=1",
        "--entrypoint", "python3", image,
        "-m", "vllm.entrypoints.openai.api_server", "--model", "/model",
        "--served-model-name", SERVED_NAME, "--host", "0.0.0.0", "--port", "8000",
        "--enforce-eager", "--max-model-len", "2048", "--gpu-memory-utilization", "0.5",
    ]


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="action", required=True)
    run = sub.add_parser("check")
    run.add_argument("--url", required=True)
    run.add_argument("--model", default=SERVED_NAME)
    run.add_argument("--token-env", default="", help="environment variable holding a bearer token")
    command = sub.add_parser("command")
    command.add_argument("--engine", required=True)
    command.add_argument("--weights", required=True)
    args = parser.parse_args(argv)
    if args.action == "command":
        print(shlex.join(docker_command(engine(load_catalog(), args.engine), args.weights)))
        return 0
    token = os.environ.get(args.token_env, "") if args.token_env else ""
    report = check(args.url, token, args.model)
    json.dump(report, sys.stdout, indent=2)
    print()
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
