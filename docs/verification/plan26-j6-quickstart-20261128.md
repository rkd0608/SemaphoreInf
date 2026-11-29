# Plan 26 J6: the quickstart, run as a test, local, 2026-11-28

Local build only. No cloud or new authorization. It implements
[Plan 26](../plan/26-developer-journey.md) J6: a new [quickstart](../quickstart.md) for the
five-command journey, and a test that runs its commands literally, so the doc cannot drift from
the CLI again.

## What was built

- **`docs/quickstart.md`, rewritten.** The old version (2026-11-16) described the
  operator-supplied tenant-key flow and claimed HTTP streaming did not exist. The new one is:
  1. install (`curl -fsSL <origin>/install | bash`, plus `doctor`);
  2. `auth login` (`org use` for several organizations, `SEMA_API_KEY` for CI);
  3. `init` (echo, `--template llm`, `--gpu`);
  4. `run` with `./client.sh`;
  5. `deploy`;
  6. `connect`;
  7. `app status`, `app logs --follow` and `app usage`;
  8. `app delete`.

  A reference section keeps the `app.json` fields, how a backend mints grants for WebSocket,
  browser and HTTP-streaming clients, close codes, metering and exit codes.
- **`TestQuickstartCommandsAreAllCovered`** (no database, runs in every suite). It extracts every
  line of every `bash` block in the quickstart. It fails when:
  - the doc has a command the end-to-end test does not run;
  - the test lists a command the doc no longer has;
  - a documented `sema-app` command or action does not exist in this CLI.
- **`TestPgDockerQuickstartEndToEnd`** (PostgreSQL and Docker) runs the documented commands in
  order as a **real installed `sema-app` process** in an empty `HOME`.

  The platform it runs against:
  - the real API on PostgreSQL;
  - the platform registry, with a password, issued per ADR-118;
  - a real durable gateway with session grants;
  - the API's background sweep;
  - a stand-in worker that serves the deployed app's slot (a WebSocket echo), renews its lease,
    and stops when the app's delete starts.

  How each command runs:
  - `curl … /install | bash` installs this build from a local origin with the real install
    script.
  - `auth login` and `org use` need a browser and a hosted HTTPS origin, so the doc's CI path
    (`SEMA_API_KEY`, `SEMA_ORG`) stands in for them.
  - `run` starts, the test waits for ready, and `./client.sh` must pass; then Ctrl-C.
  - `deploy` must print "is live".
  - `connect` must print the reply and "first output".
  - `logs --follow` must still be running after 3 s.
  - `session grant` runs with an app `sessions:mint` key, as the doc says a backend does. It runs
    before the delete, while the app is live.
  - `app delete` must print "Deleted my-app".

  Afterwards the app's delete phase must be `deleted` with no open sessions.
- **A fix the test found: `sema-app app delete` now completes the delete itself.** It waited by
  polling GET, which only reads the phase, so it depended on the API's sweep to mark the app
  deleted. It now repeats the idempotent DELETE on each poll, so the waiting client finishes the
  delete once nothing remains.

## Evidence

| Check | Result |
| --- | --- |
| `TestQuickstartCommandsAreAllCovered` | pass (15 documented commands, all covered, all exist) |
| `TestPgDockerQuickstartEndToEnd` (PostgreSQL 17.6, Docker Desktop) | **pass**, 19.0 s with warm Docker layers; all 15 steps in order; 0 app containers left |
| `go test -race ./cmd/sema-app` | pass, 129.0 s |

**Earlier attempts, kept for the record:**
1. **Hung at `app delete`, stopped by hand after about 10 minutes.** The stand-in worker never
   renewed its 1-minute lease, so after the cold Docker build it could not confirm its stop. This
   was a test-harness fault, fixed by renewing the lease each tick. Each step also got a 5-minute
   limit.
2. **`app delete` killed at the 5-minute limit,** stuck at "everything stopped; finishing". The
   test had no API sweep, and the CLI only read the phase. Fixed in the CLI (above) and by
   running the sweep in the test.
3. **`session grant` failed with "app not found",** because it ran after the delete in doc
   order. The test now runs it before the delete.
4. **The grant check expected compact JSON;** the CLI pretty-prints. The check now parses the
   JSON.

## Limits and open items

- **The worker is a stand-in.** A real local worker running the deployed image is the user's
  rehearsal (J7) on the local stack. A real hosted worker is J8.
- **Not exercised here:** browser sign-in, `org use` and `doctor`'s hosted checks need a hosted
  HTTPS origin (J8). `doctor` ran, and its output is not judged.
- **The llm path** (`init --template llm`, weights, `connect --body`) is not in the end-to-end
  run. It needs a GPU (J8).
- **The download origin** in the doc is still a placeholder (`<download-origin>`) until one is
  chosen (J8).
