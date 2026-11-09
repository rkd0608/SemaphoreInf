# S3 second-stack GPU proof: preparation (2026-11-08, not run)

**Purpose:** prove "any container" is not shaped around Qwen. We deploy a realtime model from a
different stack through the deploy API, unmodified, and a client holds a real **full-duplex**
session through the gateway. Nothing has run, nothing has been claimed, and no allowance has
changed.

## Candidate: Kyutai Moshi (PyTorch server)

Checked against Kyutai's `moshi/server.py` on `main`. The commit is still to be pinned before any
run.

| Fact | Value |
|---|---|
| Stack | Its own PyTorch plus `aiohttp` server. Not vLLM, not OpenAI-Realtime |
| Duplex | Native: audio streams in and out at the same time over one WebSocket |
| Start | `python -m moshi.server --host 0.0.0.0 --port 8998` (defaults: `kyutai/moshiko-pytorch-bf16`, bf16, CUDA) |
| Session path | WebSocket `/api/chat` |
| Wire format | Binary frames with a kind byte: `0x00` handshake, `0x01` + Opus audio, `0x02` + UTF-8 text |
| Concurrency | One connection at a time (an internal lock), so `sessions_per_replica: 1` |
| GPU | One GPU with about 24 GB or more for bf16. One H100 is ample |
| Image | Kyutai publishes a Dockerfile and `docker-compose.yml`, but **no pullable image** |

## Contract findings (the point of this check)

1. **No health endpoint.** Moshi's only plain HTTP route is `/`, and only while it serves its
   web UI, which it fetches from the model repo. With `--static none` there is no HTTP route at
   all. Our spec requires an HTTP health path.
   - The interim fix needs no platform change: use `health.path: "/"` and keep the UI.
   - Real customers will bring servers like this. The base tier likely needs a health mode
     that does not require HTTP: a TCP connect or a WebSocket upgrade check. **Proposed**
     as a small `appspec` addition (`health.mode: http|tcp`). Not built yet.
2. **No published image.** A customer would build Kyutai's Dockerfile and push it. That is
   exactly the private-registry path S3 built, so it is worth exercising.

## Two things the run needs that do not exist yet

1. **A GPU agent on a provider without Docker.** Modal sandboxes cannot run Docker. B5 handled
   this with the container entry: our binary runs inside the customer image. For S3, the agent
   needs a matching **contained mode**:
   - It runs inside the model's own container.
   - It claims its replica from the registry like any agent.
   - It supervises the model as a local process, with the same restart and GPU-baseline release.
   - Everything above is buildable and provable on CPU first.
2. **A control plane the GPU sandbox can reach.** The dev Postgres is on this Mac and is not
   reachable from Modal. For one proof run, the simplest honest setup puts Postgres, the API,
   the gateway and the agent inside the GPU sandbox. This is harness scaffolding, as in B5; the
   model image and its command stay unmodified. A real deployment would run the control plane
   separately; that belongs with S4.

## Proposed steps (CPU first; the GPU only with approval)

1. Pin the Moshi commit. Build Kyutai's own Dockerfile at that commit, without changes.
2. Build `agent --contained`. Prove it on CPU with the echo app: claim, start, serve, recycle,
   retire.
3. Write `apps/examples/moshi.json` (1×H100, `/api/chat`, health `/`,
   `restart_after_session`, `sessions_per_replica: 1`).
4. Write a duplex probe. It sends Opus audio continuously while reading the model's audio and
   text frames, and passes only if input and output overlap in time. It runs inside the image,
   using its own Opus library.
5. Run a CPU rehearsal of the whole in-sandbox stack (Postgres, API, deploy, gateway, contained
   agent) with echo.
6. With approval: **one GPU run**. Deploy Moshi through the API; then, in order:
   - a duplex session;
   - an automatic restart back to the idle baseline;
   - a second session;
   - two usage rows;
   - cleanup.
   - Estimated reservation: about **$10** (1×H100 for 1 h plus CPU, at the ledger's
     conservative rates). Cumulative reservations would be about $203.

## Decisions needed from the user

- **Where the Moshi image is built:**
  - (a) Modal builds Kyutai's Dockerfile directly. Simplest; no registry or credentials needed.
  - (b) It is pushed to a registry you choose, such as GHCR, and pulled with the S3
    private-registry path. This proves more of S3 but needs a registry token from you.
- **Order:** do this before or after S4.

## Progress, 2026-11-08 (the user chose "Modal builds it")

**Done, all CPU-only:**
- **Moshi pinned** at commit `e6a55d2722a65870ef52a6c9f6ecfc0e90f38362`.
  - The build context is `moshi/`: git tree `00fb4661bdd134a294a9798703e24cd8b84ec316`, and
    `git archive --format=tar <commit> moshi` has sha256
    `6fc179efae1044036e3bd67705cd43b172e4d7d588751c6f02ea93acc603af44`. The hash is
    deterministic; it was computed twice.
  - Kyutai's Dockerfile is used unmodified: `FROM ghcr.io/astral-sh/uv:debian`, `WORKDIR /app`,
    `COPY . /app`, with the entrypoint `uv run -p 3.10 -m moshi.server --host 0.0.0.0 --hf-repo
    kyutai/moshika-pytorch-bf16`.
- **Image identity.** The spec validator requires `name@sha256:`, and a Modal build has no
  registry digest. The spec therefore pins the **build inputs**:
  `modal-dockerfile/kyutai-labs/moshi@sha256:<context sha>`. The launcher must recompute the
  context hash and refuse to build on a mismatch.
  - **Finding:** Kyutai's own Dockerfile is not reproducible. Its base tag is unpinned, it has
    no lockfile, and dependencies and weights resolve at container start. We pin what the
    customer gives us, but cannot pin their runtime resolution without modifying their image.
    Startup is therefore slow and needs network; the spec allows 1800 s.
- **Spec:** [`apps/examples/moshi.json`](../../apps/examples/moshi.json) validates with no
  platform change (spec_sha256 `4ed343a0421dd9f260a96eec1144b1f6e6b7be99defea2c8751b6d5748c3bec9`).
  - The command is Kyutai's entrypoint exactly. The model process must start with working
    directory `/app`, the Dockerfile's `WORKDIR`, which is a launcher concern.
- **Contained agent:** `sema-app agent --container-receipt <file>`.
  - It claims only the exact version its container was allocated for (a new `Slot.SpecSHA256`
    filter in `ClaimReplica`).
  - It supervises the model as a local process with the same restart and GPU-baseline release.
  - Every `SEMA_*` variable is now stripped from the model's environment, so it never sees the
    database DSN or any platform keys.
- **CPU proof** (`TestS3ContainedAgentServesOnlyItsReceiptVersion`, real processes and real
  Postgres): echo was deployed through the API and served by the contained agent as a local
  process, with no Docker.
  - The session was billed once, and the process restarted to generation 2.
  - After a redeploy, it retired the old version and **did not** claim the new one.
  - Nothing was left listening after it stopped.

**Duplex probe: built.** [`moshi_probe.py`](../../infra/validation/moshi_probe.py) has 3 CPU
tests: a duplex fake server passes, a turn-taking fake that answers only after the client stops
**fails** the duplex check, and a missing handshake is refused. The codec is injectable; inside
the image it uses Moshi's own `sphn` Opus.

**Remaining before asking for GPU approval:**
1. ~~**Duplex probe.**~~ Done (see above). Sends Opus audio frames (`0x01`) continuously after the `0x00`
   handshake, and reads `0x01` audio and `0x02` text. It passes only if model audio arrives
   while input is still being sent, and the audio is not silent. It runs inside the Moshi image
   with its own `sphn` Opus library. Prove the framing first against a CPU fake that speaks the
   same protocol.
2. **Modal launcher for the in-sandbox stack**, modelled on `infra/validation/app_run.py`:
   - verify the context hash, then `Image.from_dockerfile` on the pinned context;
   - add our binaries and Postgres as harness layers;
   - run 1×H100 with the working directory at `/app` for the model;
   - run migrate, then the API, tenant creation and deploy, then the contained agent and the
     gateway, then the probe twice (with the restart between);
   - check usage, then clean up.
   - Single-use ledger authorization, conservative envelope of about $10.
3. **CPU rehearsal** of the whole launcher with echo, then ask the user for approval.

## Launcher checkpoint, 2026-11-08

The remaining launcher and CPU rehearsal above are now built. See
[launcher evidence and bounded proposal](s3-modal-launcher.md) and the
[actual local CPU result](s3-launcher-cpu-20261108.json). The shared job served two echo sessions
through the deploy API/contained agent/durable gateway with real isolated Postgres, fresh
process generations, exactly two usage rows and confirmed inner cleanup. Outer lifecycle checks
are fake-tested; the Modal recipe constructs locally. No remote build or GPU execution occurred.
Fresh approval and process-only credentials remain required; S3 and outsider onboarding remain open.

## Run-1 result, 2026-11-08

[The approved attempt](s3-moshi-result-20261108.md) built on Modal and reached app readiness on
one H100, then failed at the first session probe with `AttributeError`. No completed sessions or
duplex proof. Inner and outer cleanup confirmed. The probe's sphn API bug was reproduced and
fixed on CPU (11 focused checks pass). No rerun; proposal b needs fresh approval. S3 remains open.

## Subsequent corrected attempt — PASS, 2026-11-08

[Moshi attempt 2](s3-moshi-result-20261108b.md) passed both duplex sessions, automatic restart
and GPU-baseline guards, exactly two usage records and inner/outer cleanup. Independent terminal
poll returned exit 137. It consumes the final approved attempt; no further run is authorized.
Cumulative reserved compute is $212.809999, not billed spend. S3 remains active solely for the
independent outsider quickstart proof; S4 has not started. This supersedes pending-rerun statements
above, while preserving the original failure and preparation evidence.
