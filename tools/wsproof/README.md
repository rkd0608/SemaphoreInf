# WebSocket transport proof (CORE-03a)

A loopback fixture that puts the production `gateway.AppProxy` in front of an opaque echo app,
with a single-use grant authority and an app page served on a separate origin. Three independent
clients drive it: Chromium (the page), Python `websockets` (bearer header) and Node's built-in
WebSocket (browser carrier). Results are recorded in
[the verification record](../../docs/verification/local-websocket-transport.md).

Everything listens on ephemeral `127.0.0.1` ports. The key is a throwaway local value.

```bash
umask 077; openssl rand -hex 24 > /tmp/wsproof.key
```

```bash
go build -o /tmp/wsproof ./tools/wsproof
```

```bash
FIXTURE_KEY=$(cat /tmp/wsproof.key) FIXTURE_PAGE=tools/wsproof/page.html /tmp/wsproof
```

The fixture prints one JSON event per line. The first line names `gateway_port` and
`page_port`. Then, in another shell:

1. Open `http://localhost:<page_port>/` in a browser. The page runs eight cases and prints JSON.
2. Open `http://127.0.0.1:<page_port>/`. That origin is not allowed, so the connection must fail.
3. Run the server clients:

```bash
FIXTURE_KEY=$(cat /tmp/wsproof.key) infra/validation/.venv/bin/python -I tools/wsproof/py_client.py <gateway_port> <page_port>
```

```bash
node tools/wsproof/node_client.mjs <gateway_port> <page_port>
```

Stop the fixture with Ctrl-C. Its last event is `stopped`. Every `connected` event must have a
matching `release`, and no `app_upgrade` event may show an Authorization header, cookie, Origin,
`sema-` subprotocol or grant in the query.
