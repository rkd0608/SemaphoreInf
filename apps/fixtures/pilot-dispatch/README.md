# Pilot Dispatch

Pilot Dispatch is a synthetic dispatch hotline for exercising Semafore through the customer
container boundary. A caller selects an east or west route using PCM audio, then confirms it
with the same audio command in either case. The second streamed reply must match the selection
made on that connection. Each reply contains eight 20 ms frames of signed 16-bit mono PCM at
16 kHz. The client rejects silence, incorrect audio, missing frames and incomplete turns.
The same connection can run up to 24 dispatch rounds. The concurrency sweep uses eight rounds
per connection so the sessions carry overlapping audio.
The app uses synthesized tones and a fixed state machine. Its results cover this application and
its media path. Real speech quality, model throughput, GPU fit and telephony need separate proof.

The container uses one slot and serves `/health` and `/call`. The app spec keeps one warm replica
and requests a process restart after a session. Each process labels its generation, configured
revision and catalog SHA-256. Semafore owns admission, session pinning and recycle. The client mints
one grant per managed offer, records each offer once and leaves retry policy to the caller.

## Prepare the image and run inputs

From the repository root, compile into a new directory so the image builder sends only the
executable, Dockerfile and catalog.

```sh
fixture=apps/fixtures/pilot-dispatch
build_dir=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false \
  -o "$build_dir/pilot-dispatch" "./$fixture"
cp "$fixture/Dockerfile" "$fixture/catalog.json" "$build_dir/"
go build -trimpath -buildvcs=false -o "$build_dir/pilot-dispatch-client" "./$fixture"
```

The Dockerfile copies only `pilot-dispatch` and `catalog.json`. For the image build, use a context
containing those files and the Dockerfile. Use the existing registry and CLI deployment workflow
after the run is approved. Replace the placeholder image in the app spec with the resulting
registry manifest digest. The same digest must serve the direct and managed arms. Use a copy of the
spec for each frozen revision. A staged revision can pass `-revision v2` after `serve` in the spec
command. A bounded `-warmup 2s` can exercise startup and readiness timing if applied equally to both
arms.

The default catalog is baked in. To exercise private artifact upload and change detection, use an
app spec with a one-file artifact manifest for `catalog.json` and pass
`-catalog /semaphore/artifacts/catalog.json` after `serve`. Set the manifest's file size and SHA-256
from the exact bytes, upload through the existing artifact path, and supply the same catalog to the
client. A missing or invalid catalog fails startup before readiness. For a one-file update,
change a reply frequency within the fixture's allowed range and freeze the changed catalog and
expected revision together. See the [CLI artifact contract](../../../cmd/sema-app/artifacts.go).

## Pilot sequence after approval

1. Run the container directly on the selected hardware and through the managed deployment. Pin the
   Linux image, catalog, trace, platform release, client and initial readiness. Use the same client
   location and clock for both arms. For a hosted comparison, use TLS on both paths. Preserve
   image, revision, readiness and deployment receipts.
2. Replay `overflow.json`. Its 29 offers include a warm call, one short-wait overflow call, one
   cancelling caller, a patient caller, a 24-offer burst, and a call after drain. The direct
   one-slot control returns busy on overflow. The managed control exercises bounded waiting and
   cancels the selected attempt. Check that the patient admission follows release of the first
   slot, has a different process generation under managed recycle, and begins a fresh dialogue.
   Run paired repetitions and preserve every raw receipt, including failed repetitions.
3. Reuse the same app and receipt format for a held session across a staged promotion and for a
   worker replacement. Use a separate replay with the current revision label for the held session
   and the candidate label for new offers after promotion. Check the live revision and allocation
   identities independently and bracket faults with a steady run. Pair an approved private-worker
   window with its approved network and identity receipts if claiming private delivery. The replay
   drives app traffic. The pilot operator controls rollout, faults and teardown through existing
   operations.
4. Join every managed session ID to its launch placement, revision, connection and terminal usage
   record and match each allocation to a release receipt. Require zero unaccounted offers,
   duplicate or overlapping claims on a one-slot replica, and residual slots or waiters. Report
   p50/p95 with counts and successful-only denominators, plus the share of all offers producing
   correct audio inside the predeclared budget. Retain grant/upgrade timing, first verified PCM,
   turn-to-audio, frame gaps, refusals, cancellation, and hang-up to useful output on the next
   generation. Join actual cost and idle time before making an economics claim. Keep the receipts
   under the [existing pilot](../../../docs/verification/semafore-pilot-20261202.md).

Pass the same trace and revision to each arm. Run the client only after the app is ready.

```sh
"$build_dir/pilot-dispatch-client" replay \
  -url "$direct_wss_url" -catalog "$fixture/catalog.json" \
  -trace "$fixture/overflow.json" > direct-dispatch.json
"$build_dir/pilot-dispatch-client" replay \
  -url "$managed_wss_url" -api "$api_origin" -org "$org_id" -app pilot-dispatch \
  -catalog "$fixture/catalog.json" -trace "$fixture/overflow.json" > managed-dispatch.json
```

The managed client reads an app-scoped session-mint key from `SEMA_LOAD_SESSION_KEY`. Receipts
contain redacted outcome fields and session IDs. A failed expectation or a late load generator
produces a receipt and a failing exit status. The replay verdict covers offered outcomes and
audio correctness. Placement, usage, release, revision pinning and performance claims require
their independent receipts. The direct control deliberately refuses over its fixed capacity.
Measured differences describe these two policies. A comparison against another queueing system
needs a direct control with an equivalent wait and capacity policy.

The focused Go checks are prepared for direct loopback and an optional PostgreSQL-backed grant
API and gateway with one preseeded loopback replica. The database check uses reuse to test
admission and settlement without a container supervisor. Hosted recycle and fault proof are
separate pilot cases.

## Concurrency sweep

Use the same fixed slot counts for both arms. This pilot measures 1, 2, 4 and 8 one-session
replicas with reuse enabled and the same image, catalog, hardware and location. For the direct
arm pass the first replica with `-url` and the remaining distinct endpoints with
`-direct-peers` as a comma-separated list. The client assigns the frozen wave's offers to those
endpoints in round-robin order. For the managed arm, use one gateway endpoint and let Semafore
assign the replica. Check the exact warm floor before each replay.

```sh
"$build_dir/pilot-dispatch-client" trace -slots 8 -waves 12 > concurrency-8.json
```

The hosted proposal has twelve waves per tier, five seconds apart. The raw receipt records
peak client attempts in flight, peak pending admission, peak connected sessions and peak
simultaneous reply streams. It also records offered and served sessions per second over the
replay window, outcome counts and p50/p95/p99 with sample counts for admission, first audio,
turn response, frame gaps and generator lateness. The saturation trace retains overflow
behavior as a separate case with restart-after-session.

Report the highest tested tier that reaches the declared concurrency and meets the synthetic
budgets. The frozen budgets are 2,000 ms from offer to first verified audio, 250 ms from turn end
to first verified audio, and 100 ms maximum frame gap, with at least 95% of offers within all
three. Account for every offer, including refusals and client failures. Confirm single-slot
claims and usage from the directory's ledger. A local concurrency pass is an integration
result for tone streams. Hosted capacity, meaningful real-model throughput, and paid economics
require their respective workload and infrastructure evidence.
