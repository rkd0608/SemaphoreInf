# Local WebSocket starter workflow

Build or install the CLI from the current source, then generate a project and validate its app
spec offline.

```sh
sema-app init my-echo
cd my-echo
sema-app validate --spec app.json
```

The project includes the app spec, Python echo source, Dockerfile, image proof, request and
response fixture, and executable `client.sh`. `init` requires a new directory and refuses to
overwrite a project. The starter pins a Linux amd64 image and can run immediately from the spec.
The Dockerfile packages changes to the source. Its build context includes only `server.py`.

```sh
export SEMA_APP_CONTROL_TOKEN="$(openssl rand -hex 32)"
export SEMA_APP_SESSION_TOKEN="$(openssl rand -hex 32)"
sema-app app run --image-proof image-proof.json
```

Wait for `admitted app gateway ready`. Set the same `SEMA_APP_SESSION_TOKEN` in another terminal
and run `./client.sh` from the project directory. The client uses `sema-app app test` and expects
two exact replies, one text and one binary. Success prints a JSON result with `exchanges: 2` and
the admitted session ID. Stop `app run` with Ctrl-C. It closes the gateway and its Docker
replicas and preserves the local usage journal.

`app run` uses the existing loopback gateway, admission controller, Docker worker, and recycle
path. Supply `--image-proof`, `--artifact-root`, and `--org` to run a CPU spec with a bundle
published by `prepare-artifacts`. The bundle uses the same spec mount path and read-only worker
mount as a local organization rollout. `--listen`, `--control`, `--host-port`, and `--usage-log`
select local addresses and journal location.

`app test --fixture FILE` accepts 1–32 ordered `send` and `expect` pairs. Each message contains
either `text` or `base64`. Use `--url` to choose the session endpoint. Numeric loopback `ws://`
uses `SEMA_APP_SESSION_TOKEN`. A `wss://` ingress uses a fresh one-use grant in
`SEMA_SESSION_GRANT`, minted separately by an app-scoped session issuer. The probe refuses
redirects and bounds connection and exchange time with `--timeout`. A connection with a wrong
message type, wrong bytes, or no response fails.

## Verification, 2026-11-12

- The native CLI scaffolded and validated a new project with a missing `PATH`. A repeat refused
  to overwrite it. The generated Linux amd64 Dockerfile built and the image served `/health`.
- A real local Docker worker ran the pinned image through the admitted WebSocket gateway.
  The client matched both fixture replies. A deliberately incorrect expected reply failed.
  Fresh process IDs appeared after both sessions. The journal recorded two distinct sessions.
- An artifact-backed run used the same image proof, loaded the declared file at the spec's mount
  path, and showed a read-only Docker bind mount. The client passed, a fresh process appeared
  after settlement, and the journal contained one session. The worker received neither gateway
  token in its environment.
- A local TLS WebSocket fixture verified the bearer-header path and exact text and binary
  matching. Wrong bytes, wrong frame type, silence, and a redirect all failed. This exercised
  the TLS client locally. Public hosted ingress remains unverified.
- Focused tests passed three race-enabled runs. The PostgreSQL 17.11-backed Go race suite,
  `go vet ./...`, and diff checks passed at base `52f8f0b36189` with working-tree changes.
  PostgreSQL shutdown and removal of the owned test containers and image tag were confirmed.

The browser WebRTC and opt-in stateful starters remain open under their corresponding
transport and continuity gates.
