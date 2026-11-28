"""The HTTP LLM fixture's serve command, shared by the platform spec and the raw baseline.

Plan 23 fairness rule 3: both arms run the same image, command, flags and weights. The
platform spec (r7_pack.fixture_specs) and the raw container (raw_container.py, vllm mode)
both read these values, so they cannot drift apart.
"""

SERVE_PORT = 8000
MODEL_MOUNT = "/semaphore/artifacts"
MODEL_PATH = MODEL_MOUNT + "/model"

COMMAND = [
    "python3",
    "-m",
    "vllm.entrypoints.openai.api_server",
    "--model",
    MODEL_PATH,
    "--served-model-name",
    "r7",
    "--host",
    "0.0.0.0",
    "--port",
    str(SERVE_PORT),
    "--enforce-eager",
    "--gpu-memory-utilization",
    "0.30",
    "--disable-log-requests",
]

ENV = [
    "HF_HUB_OFFLINE=1",
    "TRANSFORMERS_OFFLINE=1",
    "VLLM_NO_USAGE_STATS=1",
    "DO_NOT_TRACK=1",
    "HF_HOME=/tmp/hf",
]

# Plan-23 Phase 2 request: one greedy streamed completion of a fixed length, sent by both the
# load client (gpu_workers.llm_probe) and the raw container's smoke check (raw_vllm). With
# n=1 and ignore_eos (a vLLM sampling extension) the stream is exactly BENCH_MAX_TOKENS data
# events then "[DONE]", so events per second is tokens per second.
BENCH_MAX_TOKENS = 128
BENCH_REQUEST = {
    "model": "r7",
    "prompt": "Explain why the sky is blue in three sentences:",
    "max_tokens": BENCH_MAX_TOKENS,
    "temperature": 0,
    "ignore_eos": True,
    "stream": True,
}
