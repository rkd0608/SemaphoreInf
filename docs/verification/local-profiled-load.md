# Profiled WebSocket and WebRTC load

OPS-02 local load generation, 2026-11-15. The compiled `sema-app load` supports the profiles
and result definitions in [ADR-076](../adr/0076-profiled-load-and-decoded-media.md).

## Run a profile

Use the control API origin in `SEMA_API_URL`, the app's `sessions:mint` service key in
`SEMA_LOAD_SESSION_KEY`, and its `usage:read` service key in `SEMA_API_KEY`. The optional
operator credential `SEMA_APP_ADMIN_TOKEN` enables the existing allocation-cost estimate
when the workload names a cluster. Keep process credentials out of the workload and report.

```sh
sema-app load --workload workload.json --out report.json --settle 45s
```

Example profile for an organization echo app with a seeded Poisson arrival process and
bounded log-normal duration draws.

```json
{
  "app": "echo",
  "org": "org_example",
  "gateway_url": "wss://gateway.example.test/v1/apps/echo/sessions",
  "sessions": 50,
  "concurrency": 25,
  "arrival_interval_ms": 750,
  "dial_timeout_s": 15,
  "profile": {
    "seed": 42,
    "arrival": "poisson",
    "length": {
      "kind": "lognormal",
      "min_seconds": 1,
      "median_seconds": 3,
      "p90_seconds": 8,
      "max_seconds": 15
    },
    "abandon_percent": 5,
    "reconnect_percent": 3,
    "reconnect_delay_ms": 500
  },
  "probe": {
    "media": [{"text": "ping"}],
    "cadence_ms": 100,
    "first_media": {"text_contains": "ping"},
    "max_gap_ms": 500
  }
}
```

Use `arrival: "burst"` with `burst_size` for batches spaced by `arrival_interval_ms`.
`arrival: "fixed"` uses the interval for every arrival. A fixed duration uses
`session_seconds`. Uniform duration uses `length.kind: "uniform"` with its minimum and maximum.
Each run records the SHA-256 of the exact workload file.

For the WebRTC CPU fixture, set `transport` to `webrtc`, pass the HTTP(S) gateway origin in
`gateway_url`, and set `probe.media` to `[{"text":"blue"},{"text":"red"}]` with a cadence.
The decoded fixture pixels define first useful output. The default browser driver origin is
`http://127.0.0.1:8783`. Add it to the gateway allowlist or use `--browser-listen` to pick an
allowed numeric loopback address. `--browser` selects a Chrome or Chromium executable.
Set `dial_timeout_s` to at least 30 when using `late_attach_percent`. Use a settlement wait
long enough for the 30-second attach window when testing abandonment.

## Reading the report

The transport result carries the planned arrival, attempted connect, useful output, end time,
and exact session ID when admitted. A reconnect carries its previous session ID and replacement
attempt number. `usage` shows the settled reason and the absolute difference between the
recorded usage duration and the transport's observed service duration. Race timing, attachment,
and the close handshake can account for a small difference. `generator_bound` means the run
hit its generator cap, its CPU threshold, or its send-lateness threshold. Treat a bound run as
evidence about the generator and repeat service capacity measurements with a healthy generator.

## Observed locally

Chrome decoded controlled video through a scoped TURN relay on both sides of a reconnect.
The compiled command reconciled both session IDs. A separate admission was abandoned without
attaching, reached the real attach timeout, and reconciled to an unconnected receipt.
The late-attachment case held the reservation for its seeded 25–29 second delay, attached,
decoded fixture media, and reconciled one settled row.

The compiled WebSocket command sent a two-client burst to one available slot. One client
received useful output, one was refused, and the single metered row reconciled. The report
recorded 0.02 denied minutes and zero failed minutes. Race-enabled focused checks exercised
the seeded distributions, scheduled cancellation, failure accounting, generator limits, and
the two saturation thresholds. The full Go race suite and vet passed against local PostgreSQL,
MinIO and Docker, with the browser path enabled. The wrappers confirmed teardown.

The first legacy S4.4 fleet regression stopped at the warm floor. Its explicit fixture
migration list omitted the organization revision table that the current controller queries.
The test now uses the CLI's default migration bundle and removes its anonymous Docker
volumes on teardown. Docker event history tied three detached volumes from the failed
attempt to the fixture, and their removal was confirmed.

With the complete schema, saturation passed and the fixture reached its old 90-second
scale-down timeout during the default retirement cooldown. The final test waited through
the real cooldowns and passed in 264 seconds. Three of six saturation attempts served and
three were refused, with 0.250 denied minutes and clean usage. Killing a worker during the
next pair left one successful attempt and one disconnect, with 0.111 failed minutes and both
usage rows matched. The fixture returned to its warm floor before injection and released all
its workers after deletion. Docker events confirmed removal of the final run's volumes.

This run used CPU fixtures. Hosted capacity, real model media, phase-level provider cost,
storage, egress and invoice reconciliation remain open.
