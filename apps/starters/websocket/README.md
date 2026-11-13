# WebSocket echo starter

The app accepts text and binary WebSocket messages on `/echo`. The fixture sends each
message through a SemaphoreInf session and checks its exact response type and bytes.

Run these commands in the project directory with Docker and `sema-app` available.

```sh
sema-app validate --spec app.json
export SEMA_APP_CONTROL_TOKEN="$(openssl rand -hex 32)"
export SEMA_APP_SESSION_TOKEN="$(openssl rand -hex 32)"
sema-app app run --image-proof image-proof.json
```

Wait for `admitted app gateway ready`. In another terminal in the project directory, set
`SEMA_APP_SESSION_TOKEN` to the same value used by `app run` and run the client.

```sh
./client.sh
```

Press Ctrl-C in the first terminal when you finish. The runner stops the gateway and its
container and leaves the local usage journal in `sema-usage.jsonl`.

By default the gateway listens on `127.0.0.1:8080`, control listens on `127.0.0.1:8097`,
and Docker publishes the app on `127.0.0.1:8765`. Set `--listen`, `--control`, or
`--host-port` on `app run` to select other ports. Pass the complete WebSocket session URL
to `./client.sh --url` if the gateway port differs.

`app.json` pins the Linux amd64 base image and embeds the original echo command so the
starter can run directly. `image-proof.json` binds that manifest to its exact config. To
ship changes to `server.py`, build and publish the provided Dockerfile using your registry
tag and Docker credentials.

```sh
sema-app image build --tag registry.example/team/my-echo:v1
sema-app image publish --tag registry.example/team/my-echo:v1 --proof-out release-image-proof.json
```

Set `image` in `app.json` to the receipt's `image` value and set `command` to
`["python", "-u", "/app/server.py"]`. Pass `release-image-proof.json` to `app run` or
the organization deployment command with `--image-proof`.
