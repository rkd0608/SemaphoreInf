"""Plan 38 M7: the multi-GPU campaign as data, and the record of qualified sizes.

Nothing here launches or costs anything. M6 (paid, with its own exact approval) runs these rows
on one 8-GPU host; a size becomes qualified only when every gated row of that size passes, and
the docs name exactly the qualified sizes (QUALIFIED). Plan 37's cold-start tiers run per size:
T1 (warm host, cold process) is gated on 30 starts per size; T0 (no host, the provider creates
a VM) is reported separately and never folded into a gate.
"""

import copy
import shlex

import llm_fixture
import raw_vllm

# llm_fixture.py and raw_vllm.py are pinned by frozen plans: their bytes and the 1-GPU commands
# they build never change here. A GPU set's commands are derived from them with checked edits.
GPU_SET_SIZES = (1, 2, 4, 8)
# Mirrors cmd/sema-app/container_limits.go maxDefaultSlotShMB (gpuSetShmMB scales it per GPU).
SHM_MB_PER_GPU = 16384
STARTS_PER_SIZE = 30

# Qualified (size, GPU type, provider) rows with their evidence. Add a row only from a passing
# M6 receipt (qualified_sizes over its results); the docs sentence is generated from this.
QUALIFIED = (
    {
        "gpus": 1,
        "gpu_type": "H100",
        "provider": "nebius",
        "evidence": "docs/verification/m0-campaign-20261214.md",
        # The rows that qualified the shape. M0's open failures (P5, P7, P8, gateway kill) are
        # platform defects tracked in that file, not limits of a 1-GPU replica.
        "rows": ("m0-gpu-cold-start", "m0-curve-echo", "m0-curve-llm", "m0-soak"),
    },
)
PROVIDER_NAMES = {"nebius": "Nebius", "ec2": "AWS", "crusoe": "Crusoe"}


def _size(gpus) -> int:
    if type(gpus) is not int or gpus not in GPU_SET_SIZES:
        raise ValueError(f"GPU set size must be one of {GPU_SET_SIZES}")
    return gpus


def _replace_once(text: str, old: str, new: str) -> str:
    if text.count(old) != 1:
        raise ValueError(f"pinned command changed shape near {old[:40]!r}")
    return text.replace(old, new)


def serve_command(gpus: int = 1) -> list[str]:
    """The LLM serve command for a set of gpus; 1 is exactly llm_fixture.COMMAND."""
    if _size(gpus) == 1:
        return list(llm_fixture.COMMAND)
    return [*llm_fixture.COMMAND, "--tensor-parallel-size", str(gpus)]


def set_platform_limits(ncpu: int, mem_bytes: int, gpus: int) -> str:
    """raw_vllm.platform_limits with shared memory scaled per GPU, as the platform's set is."""
    one = raw_vllm.platform_limits(ncpu, mem_bytes)
    if _size(gpus) == 1:
        return one
    memory = (mem_bytes >> 20) - 512
    return _replace_once(
        one,
        f"--shm-size {min(memory // 4, SHM_MB_PER_GPU)}m",
        f"--shm-size {min(memory // 4, SHM_MB_PER_GPU * gpus)}m",
    )


def raw_set_start_command(host: str, image: str, gpus: int) -> str:
    """The raw baseline for a set: raw_vllm.start_command with the set's devices, shared memory
    and tensor parallelism. 1 is exactly raw_vllm.start_command."""
    one = raw_vllm.start_command(host, image)
    if _size(gpus) == 1:
        return one
    limits = _replace_once(
        raw_vllm.LIMITS_PY,
        f"shm = min(memory // 4, {SHM_MB_PER_GPU})",
        f"shm = min(memory // 4, {SHM_MB_PER_GPU * gpus})",
    )
    devices = '"device=' + ",".join(str(i) for i in range(gpus)) + '"'
    out = _replace_once(one, shlex.quote(raw_vllm.LIMITS_PY), shlex.quote(limits))
    out = _replace_once(out, " --gpus all ", f" --gpus {shlex.quote(devices)} ")
    return _replace_once(
        out,
        " --ssl-keyfile /tls/key.pem ",
        f" --tensor-parallel-size {gpus} --ssl-keyfile /tls/key.pem ",
    )


def set_fixture_specs(base: dict, gpus: int) -> dict:
    """The GPU echo and HTTP LLM fixtures for one set size, from r7_pack.fixture_specs output.

    The set is the whole replica: every GPU of it is reserved together and the LLM shards across
    all of them. At 1 GPU this is the pinned R7 fixture under a per-size name.
    """
    _size(gpus)
    out = {}
    for key, name in (("gpu_echo", "r7-gpu-echo"), ("http_llm", "r7-http-llm")):
        spec = copy.deepcopy(base[key])
        if spec.get("name") != name:
            raise ValueError(f"{key} is not the pinned R7 fixture")
        spec["name"] = f"{name}-{gpus}gpu"
        spec["gpu"] = {**spec["gpu"], "count": gpus}
        if key == "http_llm":
            spec["command"] = serve_command(gpus)
        out[key] = spec
    return out


def _row(id_, kind, gpus, *, tp=1, arm="platform", starts=None, gate=True, **extra):
    row = {"id": id_, "kind": kind, "gpus": gpus, "tensor_parallel": tp, "arm": arm, "gate": gate}
    if starts is not None:
        row["starts"] = starts
    return {**row, **extra}


def campaign_rows() -> list[dict]:
    """The M6 matrix, one 8-GPU host: per-size echo, release and cold start; vLLM TP=2/4/8
    against the raw baseline; Qwen3-Omni O2 on 2 GPUs; mixed packing; fault injection."""
    rows = []
    for n in GPU_SET_SIZES:
        rows += [
            _row(f"echo-{n}gpu", "echo", n, starts=STARTS_PER_SIZE),
            _row(f"release-{n}gpu", "release", n, checks=["metering", "verified_cleanup", "set_freed"]),
            _row(f"cold-start-t1-{n}gpu", "cold-start-t1", n, tp=n, starts=STARTS_PER_SIZE, fixture="http_llm"),
            _row(f"cold-start-t0-{n}gpu", "cold-start-t0", n, tp=n, starts=3, gate=False, fixture="http_llm"),
        ]
    for n in (2, 4, 8):
        rows += [
            _row(f"vllm-tp{n}", "vllm", n, tp=n, fixture="http_llm"),
            _row(f"raw-vllm-tp{n}", "vllm", n, tp=n, arm="raw", fixture="http_llm"),
        ]
    rows += [
        _row("qwen3-omni-o2-2gpu", "engine", 2, tp=2, requires="semafore-engines build"),
        _row("mixed-packing", "packing", 8, sets=[4, 2, 1, 1]),
        _row("fault-kill-rank-tp4", "fault", 4, tp=4, fault="kill one rank"),
        _row("fault-device-2gpu", "fault", 2, fault="fail one device"),
    ]
    return rows


def qualified_sizes(rows: list[dict], results: dict) -> list[int]:
    """Sizes whose every gated row passed, each start-counted row with all its starts."""
    sizes = []
    for n in GPU_SET_SIZES:
        gated = [r for r in rows if r["gpus"] == n and r["gate"]]
        if gated and all(_passed(r, results.get(r["id"])) for r in gated):
            sizes.append(n)
    return sizes


def _passed(row: dict, result) -> bool:
    if not isinstance(result, dict) or result.get("pass") is not True:
        return False
    if "starts" not in row:
        return True
    starts = result.get("starts")
    return type(starts) is int and starts >= row["starts"]


def qualified_sentence() -> str:
    """The docs sentence naming exactly the qualified sizes, GPU types and providers."""
    parts = []
    for n in sorted({q["gpus"] for q in QUALIFIED}):
        shapes = sorted({f"{q['gpu_type']} on {PROVIDER_NAMES[q['provider']]}" for q in QUALIFIED if q["gpus"] == n})
        parts.append(f"{n} GPU{'s' if n > 1 else ''} per replica ({', '.join(shapes)})")
    return "Qualified so far: " + "; ".join(parts) + "."
