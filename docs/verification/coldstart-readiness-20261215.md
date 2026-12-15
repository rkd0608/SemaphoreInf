# Cold-start readiness foundation, December15,2026

The user explicitly requested building toward Modal/Reactor-level cold starts. The bounded
[Plan31 M3 target](../plan/31-scale-and-robustness.md#m3--cold-start) is now active: remove VM
boot/enrollment from warm-hit scale-up, verify local image/weight reuse, then qualify the
existing snapshot approach. Proposed1s container/5s selected speech useful-output targets are
engineering goals, not measurements or customer promises. Full request latency, cache misses,
refusals, failures and physical idle/startup cost remain visible.

This first implementation adds the HTTP form of [ADR130](../adr/0130-ready-means-streamable.md):

```json
"warmup": {"path": "/warmup", "timeout_s": 30}
```

The optional spec field is validated, revision-bound and copied into the trusted runtime.
Omission preserves old spec identities. After health, the agent makes one synchronous empty
POST on the app's own loopback port; only200/204 succeeds. Paths cannot name an external host,
traverse directories, carry queries or target the resident lifecycle endpoint. No redirect or
proxy is followed; response bodies never enter errors/logs. Work stays app-owned and generic.
The app must finish compilation/dummy generation and leave clean pre-session state. A successful
hook alone cannot establish real-model quality or first-output latency.

Initial health and warm-up share the startup budget. Each new process after restart/recycle
runs warm-up again, under the existing recycle/startup deadline; ordinary reuse does not rerun
it per session. Timeout, cancellation, refusal or failed phase checkpoint keeps the replica
unready and stops/verifies its owned process. Uncertain cleanup retains capacity ownership.
The fixed `application_warmup` phase is recorded independently in startup/recycle timelines,
status and failure metrics, before readiness and gateway admission.

Local proof:

- Full appspec/agent/appcontrol race suites:200 pass/16 explicit optional skips. Real child apps
  have healthy HTTP endpoints while warm-up is held; start and replacement cannot finish until
  the gate opens. Failure, cancellation and timeout stop the process; asynchronous202, redirects
  and error statuses refuse without body disclosure. No external redirect target is contacted.
- Real PostgreSQL/API startup/timing selection:19 passes in each Go/function profile, including
  durable warm-up phases on cold start/recycle, fixed metrics and separate timing. Vet passes.
- Isolated Linux API/client/manager/runtime rehearsal: two successive CPU allocations on one
  retained enrolled host, each with a fresh process, completed app-owned warm-up and useful
  authenticated echo. Effective cgroups/UID maps/route separation and cleanup checks pass.
  Test duration22.27s is not application startup latency. Host identity is a fixture; workload
  runs under amd64 emulation. No GPU, model loading or production isolation claim follows.
- Fresh native CLI build passes. Reality Quest vision retains canonical identity
  `18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.

Both private databases stopped and disposable data was removed. The owned nested Docker daemon
and its data volume are absent in independent readback. All local registrations are settled.
The root binary, model assets and external app/engine sources were preserved.

Next implementation: one actual retained GPU host bootstrap/profile and independent enrollment
observer wired into API startup, followed by the selected GPU/payload/restart qualification and
matched startup/cache cohorts. The observed94s pre-enrollment interval has not yet been removed
in a production measurement. No GPU snapshot or public latency guarantee is implemented here.
[Exact sources, check logs and raw Linux report](coldstart-readiness-20261215.json).
