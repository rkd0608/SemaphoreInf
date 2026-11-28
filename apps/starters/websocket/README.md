# WebSocket echo starter

A tiny app that echoes every WebSocket message on `/echo`. Edit `server.py` to make it yours;
`sema-app` builds the `Dockerfile` on every run and deploy, so your changes always ship.

## Run it on this machine (needs Docker)

```sh
sema-app run
```

Wait for `ready`, then in another terminal in this directory:

```sh
./client.sh
```

The client sends two messages and checks the replies. Press Ctrl-C in the first terminal to stop.

## Deploy it

```sh
sema-app deploy
```

`deploy` builds the image, pushes it to Semaphore, pins the exact digest in `app.json`, and waits
until the app is live. Then:

```sh
sema-app connect --message "hello"   # send one message to the live app, print the reply
sema-app app logs --follow
sema-app app delete
```

To run on a GPU worker instead, set `"gpu": {"type": "L40S", "count": 1}` in `app.json` (or start
the project with `sema-app init --gpu L40S`). Nothing else changes.

`app.json` describes the app: its port, path, health check, session limits and scaling. Keep
`command` pointing at `/app/server.py` so the built image's code is what runs.
