# Haru voice fixture (Plan 31 M0)

The pilot's voice workload: [Haru-4B](https://huggingface.co/higurashi-ai/Haru-4B), an
Apache 2.0 full-duplex spoken dialogue model, served by vLLM-Omni on one GPU. The
`m0-curve-haru` workload runs it at 1, 2, 4 and 8 simultaneous conversations on one replica.

| Piece | What it is |
| --- | --- |
| `Dockerfile` | vLLM 0.32.0 image (digest-pinned), vllm-omni 0.32.0, Haru at commit `69442f2` (release 0.2.0): the versions Haru's `haru_vllm` README says it was tested with |
| `serve-haru.sh` | Starts `vllm serve` with Haru's deploy config at `HARU_MAX_SESSIONS` (default 8), Haru's WebSocket demo server on it, then the wrapper. Any of the three exiting ends the replica |
| `session.py` | The only port the platform sees. Haru registers a conversation over HTTP before its WebSocket opens; the gateway proxies only the WebSocket. The wrapper registers each session with a fixed character card and the pinned voice, then copies frames both ways unchanged. `/health` is 200 only after the model has loaded and the voice is registered |

Weights and voice come from the pinned artifact bundle (`infra/validation/r7_pack.py`): the
Haru-4B revision in `apps/fixtures/r7-models.json` (about 10.5 GB, bound 12 GiB) and a 12-second
WAV cut from the pilot's locally synthesized speech (`infra/validation/fixtures/s5_moshi_speech.pcm.gz`).
Haru ships no voices; this clip is synthetic, so no person's voice is imitated.

The caller's audio is `infra/validation/fixtures/duplex_speech_60s.json`: the same synthesized
speech as Ogg/Opus pages of 80 ms, built by `python -m infra.validation.moshi_fixture --speech ...`.

## Not yet verified

Nothing here has run on a GPU. Before the hosted run:

1. Build and push the image to the pilot registry, then set its digest as `haru.image` in
   `apps/fixtures/r7-models.json`. Until then the pack leaves Haru out and `m0-curve-haru`
   refuses to start.
2. Run one direct smoke on an H100 (no platform): `vllm serve` on the local weights directory
   with `--served-model-name`, the demo server's `--backend vllm`, and one conversation through
   `session.py` that returns audible speech. These three are the riskiest assumptions.
3. Only then include `m0-curve-haru` in the pilot's M0 row.

Tests: `infra/validation/.venv/bin/python -m pytest apps/fixtures/haru-voice -q` (a fake Haru
server; no GPU or model).
