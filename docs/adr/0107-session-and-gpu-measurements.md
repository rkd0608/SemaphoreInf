# ADR-107 — Session timing and GPU readings, measured where they happen

Accepted, 2026-11-20 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-A4). Builds on
[ADR-102](0102-console-read-api.md) and [ADR-103](0103-live-streams-in-commit-order.md).

## Context

The approved console shows how quickly an app answers and how busy each worker's GPUs are.
Neither may be guessed on the client, and neither may depend on what an app chooses to report.

## Decision

**The gateway measures sessions from message boundaries only.** It relays every message, so it
sees when each side speaks without reading content:

- *first output*: connect to the app's first message;
- *first answer*: the client's first message to the app's next message;
- *reply time*: each exchange, from the first client message after the app last spoke to the
  app's next message (the first 200 are kept; the count is exact);
- *longest silence*: the longest gap between two app messages with no client message between.

**Measurements go to the directory twice at most.** The first output is written once, as soon
as it happens (a partial record, written only while the column is empty). The final record is
written before the session is released, so the `session.ended` event carries it: the trigger
adds the fields to the event, and ClickHouse computes chart medians from those events with
re-sent rows folded first. Only the gateway epoch that holds the session can write it.

**Percentiles.** A session's own p50 and p95 use nearest rank. The summary (last 15 minutes)
and chart buckets show the interpolated median across sessions.

**Each worker's agent reads its GPUs every ten seconds** through `nvidia-smi` (which reads the
NVIDIA management library), and reports through its epoch credential (`gpu_sample`). The
directory keeps the latest reading per worker, a 15-minute trend (90 points), accepts at most
one reading per 5 seconds, ignores reports from workers that are not running organization
workers, and drops rows a day old. A host without `nvidia-smi` stops sampling. Readings are
bounded (16 devices, sane ranges, printable names) and never shown for stopped workers.

## Consequences and limits

- No GPU events enter the outbox: ten-second readings would flood it. The console reads the
  worker row; GPU history beyond 15 minutes is not kept yet.
- Using the `nvidia-smi` binary instead of NVML bindings keeps cgo out of the agent; the
  readings are the same.
- Cold start by step, also planned for A4, is not built yet.
- The gateway's numbers match the client's own measurement within 25 ms in the end-to-end test;
  the acceptance run against a load client on real GPUs waits for approved live runs.
