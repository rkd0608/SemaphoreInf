# ADR-123: read-only capacity evidence and clock-bounded readiness joins

Status: accepted engineering contract, 2026-11-30. Implements the next local
Plan 28 collector boundary; does not authorize a paid run or choose capacity defaults.

## Problem

Client load results do not include authoritative replica-generation pins. Tenant usage
exports omit those pins, and the current-epoch worker-start view is insufficient after
recycling or a worker rejoin. Client request timestamps and directory timeline timestamps
also use different clocks. A short queue wait cannot substitute for readiness evidence.

## Decision

Add the operator-only read endpoint:

`GET /v1/operator/orgs/{org}/apps/{app}/capacity-evidence?from=RFC3339&to=RFC3339`

It uses the existing operator credential and `Cache-Control: no-store`. The store reads
one read-only repeatable-read transaction, with a five-second deadline. The response
contains the current app incarnation, active revision and native spec digest; the database
observation timestamp; immutable session admission pins and settled times; replica identity,
current state/slot/lease values; and retained timeline events across worker epochs.

The window is at most 24 hours. The response bounds are 1,000 sessions, 256 replicas and
10,000 events. Any overflow sets `truncated: true`. Consumers must not qualify a join from
that response. Session rows include earlier admissions still overlapping the window. Events
retain earlier history for the selected incarnation's replicas, so a missing start is visible
as missing evidence. The endpoint exports no payload, command, environment, credentials,
release blob or provider error text. It does not mutate or lock admission/lease rows, alter
capacity, perform provider operations, or change the tenant usage/CSV contract.

The capture client reads an existing operator endpoint over HTTPS or numeric-loopback
HTTP, refuses redirects/proxies, caps response bytes and validates fixed schema fields.
Its credential comes from the process environment only. Exclusive output files are private
even with an unusual caller umask. It records local wall-clock send/receive timestamps and
monotonic elapsed time around the request, together with the database observation timestamp.

Readiness joins require a frozen org/app/incarnation/revision/native-spec identity and an
explicit clock policy. Nearby before-and-after HTTP brackets yield an offset interval;
each interval is widened by the declared maximum drift and intersected with the others.
Client wall-clock steps, inconsistent offsets, gaps, missing pins, ambiguous epochs,
incomplete retained history, invalidated generations and boundary overlap stay unknown.
This model is conditional on the declared drift bound; it is not clock certification.

Join by the session's pinned generation, never the replica's current generation. When
unambiguous, report whether that selected generation's last recorded admittable transition
preceded the entire client-request interval or followed it. Derive the initial ready-idle
floor from an actual pre-load snapshot, with live lease, gateway readiness and zero held
slots; supplied manual floor claims cannot override that observation.

## Limits

The resulting `ready_before_request_rate` describes generation-readiness lead among the
admitted samples and is null if any such sample is unknown. Nonadmitted refusals retain
their independent offered-request denominator. This is **not** a full warm-hit metric:
the retained timeline does not establish continuous slot and lease eligibility across the
request boundary. `warm_hit_rate` remains null. Do not add an admission hot-path write or
claim complete warm availability merely to fill that field.

The endpoint does not collect prices or certify the completeness of the campaign cost
inventory. Existing accounting and cost/wait checks remain required. SQL-backed behavior,
real transport/container lifecycle and the complete campaign require their own rehearsal
results. Unit/API fixtures and a pure readiness join do not establish hosted behavior.
