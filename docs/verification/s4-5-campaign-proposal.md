# S4.5 real-fleet GPU campaign: frozen proposal (2026-11-08)

**Status: PROPOSED. Not approved, not launch-ready.** No authorization, claim, allowance change
or provider contact has happened. This freezes the inputs plan 13 S4.4 requires before any
S4.5 run. The user must approve the run separately, after the CPU blockers below are closed.

## What the run would prove

At least **two real GPU replicas** serving overlapping sessions through the shared control
plane, with:
- measured scale-up from the warm floor;
- safe scale-down;
- a sustained healthy session;
- final cleanup.

Measured and reported:
- cold start, from allocation create to replica ready;
- first audio;
- success rate;
- warm-idle cost;
- cost per successful session-minute.

## Frozen inputs

| Input | Frozen value |
|---|---|
| Provider, region, GPU | Modal, one pinned region (chosen when the adapter is built and recorded in the plan), `H100` × 1 per replica |
| Model | Kyutai Moshi, the S3-proven second stack (`apps/examples/moshi.json`, spec_sha256 `4ed343a0…`, built from the pinned context `6fc179ef…`) |
| Scaling | `min_warm 1`, `max_replicas 2`, cluster allocation cap 2, idle-after 120 s |
| Queue | Gateway queue timeout 600 s, which covers a measured Moshi cold start (about 1 to 4 min, from S3) |
| Workload | `sema-app load` with the Moshi probe: setup = none, since the server sends the `0x00` handshake. Media = **pre-encoded Opus frames** (base64, `0x01`-prefixed) produced once on CPU by the image's own `sphn`. First media = binary prefix `01`. Cadence 80 ms; `max_gap_ms` 2000 |
| Phases | (1) warm floor; (2) 2 overlapping sessions × 120 s, forcing scale-up to 2; (3) 3 concurrent with only 2 allowed, so 1 refusal is expected after the queue timeout; (4) idle scale-down back to 1; (5) **one 10-minute sustained session** with continuous media; (6) delete and full cleanup |
| Topology | Postgres, API, gateway and controller in **one CPU sandbox**, the control plane. GPU sandboxes each run one contained agent that reaches the control plane over a provider tunnel. The gateway reaches each replica through its tunnel URL |
| Prices (estimate inputs) | Ledger-conservative: $7.00 per H100-hour, $3.00 per CPU-hour |

## Pass criteria

- At least 95% of admitted sessions reach first audio; every failure has a reason.
- Usage reconciliation is clean: exactly one usage row per connected session.
- Peak allocations never exceed 2. Scale-up is observed in phase 2, and scale-down in phase 4.
- The 10-minute session keeps every receive gap within 2 s.
- The ledger and the provider agree at the end: zero tagged sandboxes and every allocation
  terminal.
- The report is bound to the workload hash, with cost marked as an estimate.

The 10-minute check is a sustained-session result for that duration only. It is **not** a
one-hour stability claim and does not resume MiniCPM-o Gate A.

## Budget and stop rules

- **Envelope:** at most 2 H100-hours (2 replicas × 60 min) at $14.00, plus at most 1.5 CPU-hours
  at $4.50. Total **$18.50** reserved; image builds are unverified.
- **Cumulative:** reservations would rise from $212.809999 to about **$231.31**. These are
  reservations, not billing.
- **Rules:**
  - at most two S4.5 attempts;
  - after a failure, report it before making one bounded correction;
  - after a second failure, stop for a user scope review;
  - no fallback hardware, retries, hidden allocations or model patches.
- **Single-claim:** an immutable plan, a single-use authorization, an allowance raise, resources
  registered before launch, and process-only test credentials.

## CPU blockers to close before asking for approval

1. **Modal provider adapter.** Implement the S4.1 `Provider` interface:
   - Create: a tagged sandbox from the pinned image, with the agent as its entry;
   - List: by cluster tag;
   - Terminate: idempotent.

   Verify which SDK is available. A Go SDK is unconfirmed; the fallback is a small Python
   provider sidecar. Prove it against the S4.1 contract tests using a recorded fake of the
   provider's semantics.
2. **Advertised replica URL.** Agents currently advertise `http://host:port`. Behind a provider
   tunnel they need to advertise the tunnel's full `wss` URL. This needs a small
   `--advertise-url` addition and a CPU test.
3. **Opus input fixture.** Encode about 10 s of speech-like input with the image's `sphn`, then
   pin its hash in the workload file.
4. **Full CPU rehearsal** of the launcher with echo standing in for Moshi.

## CPU blockers: closed (2026-11-08); approval pending

All four blockers are closed on CPU. Nothing contacted a provider.

1. **Modal provider adapter.**
   - **Generic exec protocol:** `pkg/provider/execprov`. JSON over stdin and stdout; the agent
     token travels on stdin only; a crash or unreadable reply is ambiguous.
   - **Modal provider:** `infra/validation/modal_provider.py`, using the Modal 1.6.3 Python SDK
     already in the venv. **Name and tags are set inside the create call**, so a sandbox always
     carries its allocation ID from the start. The tunnel URL is returned as the endpoint. A
     failure is "not created" only when the named sandbox is provably absent. Terminate is
     idempotent. It can use a prebuilt image ID.
   - **Controller:** `sema-app controller --provider exec`.
   - **Tests:** 3 Go protocol tests and 6 Python tests against a recorded fake of Modal's
     semantics.
2. **Replica address behind a tunnel.** The provider returns the endpoint from Create, the
   allocator records it (migration
   [0009](../../infra/migrations/0009_allocation_endpoint.sql)), and the allocated agent's claim
   advertises that address. Test: `TestPgProviderAssignedEndpointIsWhatGatewaysUse`. Contained
   agents can read their receipt from `env:SEMA_CONTAINER_RECEIPT`, so no per-allocation image
   layer is needed.
3. **Opus input fixture:**
   [`moshi_input_600s.json`](../../infra/validation/fixtures/moshi_input_600s.json).
   - Built by `infra/validation/moshi_fixture.py` with ffmpeg 9.0.2/libopus: 24 kHz mono, 16
     kb/s, about 80 ms pages; 7503 pages, sha256 `0dd8f9d8…`.
   - The header pages go in the one-time setup, and 600 s means the 10-minute session never
     repeats a page.
   - A test proves the split is lossless and page-aligned.
   - **Not yet proven:** that Moshi accepts ffmpeg's Ogg pages. Phase 1 of the run will show it.
4. **Launcher and rehearsal plan.** The launcher is `infra/validation/fleet_run.py`.
   - **Topology:**
     - one CPU control-plane sandbox (Postgres, API, gateway, controller), with API and gateway
       tunnels;
     - the Moshi image built once from the verified context;
     - load phases driven by the real `sema-app load`.
   - **Registration:** resources are registered before creation and settled on cleanup.
   - **On every exit path:** a full tag sweep, plus termination of the control plane.
   - **Tests** (on fakes): the plan is offline and pinned, the criteria are applied correctly,
     and a failure still sweeps the GPU sandbox, terminates the control plane and clears the
     registry. A run without an owner or credentials is refused before anything is claimed.

**Adjustment to phase 3:** with a 600 s queue and 60 s sessions, a third client **waits and is
served** when a slot frees rather than being refused. Phase 3 therefore proves `max_replicas` by
**peak allocations ≤ 2** and the queue wait. It does not expect a refusal.

**Credentials in the control plane:** the controller runs inside the CPU control-plane sandbox,
so the Modal test credentials reach it as a Modal secret in that sandbox's process environment.
They are never written to files or reports.

**Immutable plans (offline):**
- [Modal CPU rehearsal](s45-rehearsal-plan-20261108.json): echo, no GPU, $1.50, plan
  `04eb8366…`.
- [GPU fleet run](s45-fleet-plan-20261108.json): Moshi, at most 2×H100, $18.50, plan
  `8f55c438…`. It must be **re-planned after the rehearsal settles**, because its prior
  reservation changes from $212.81 to $214.31; the new cumulative total would be about $232.81.
