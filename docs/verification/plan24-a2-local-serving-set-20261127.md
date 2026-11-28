# Plan 24 A2: the worker-local serving check, ADR-117 (local) — 2026-11-27

Local only: no cloud, no paid run, nothing deployed. Implements the accepted
[ADR-117](../adr/0117-worker-local-serving-check.md). The default stays
`--serving-check=directory`, so production behavior is unchanged until the bench compares
both modes on one stack.

## What was built

- **`appdir.ServingSet`** (`pkg/directory/appdir/serving_set.go`). The in-memory set of
  `(replica, generation)` a worker serves, with the ADR's rules:
  - empty at start (1);
  - `Withdraw`, plus a withdrawn mark a refresh cannot undo until `Readmit` (2);
  - `Replace` from the agent's directory rows (3);
  - `Clear` (4);
  - misses return errors the ingress maps to `not_serving` (5);
  - a staleness watchdog: refuses everything when the last `Replace` is older than its bound (6).
  
  Reads are numbered (`Begin`), and `Replace` ignores a read older than one already applied. So
  a reconcile that read before a recycle finished cannot undo that recycle's own refresh.
- **Agent loop** (`pkg/directory/appdir/agent.go`, `AgentConfig.Serving`, optional):
  - every reconcile replaces the set from the `Replicas` rows it already reads, with no new RPC;
  - withdraw before the `ready → failed` transition, at the start of a recycle, in `retireSlot`
    and in `closeSlot` (which covers clear, release and local retirement);
  - after a directory-acknowledged `starting → ready` or `recycling → ready` (with `Readmit`),
    the agent re-reads its rows once, so the generation always comes from the directory and the
    replica serves at once;
  - `Clear` is the first thing `shutdown` does, on fence or stop.
- **Prepared worker flag** (`cmd/sema-app/prepared_worker.go`):
  `--serving-check=directory|local`, default `directory`. With `local`, the ingress callback is
  `ServingSet.Serving` (no network) and the agent maintains the set. The staleness bound is three
  agent ticks (3 × TTL/4 = 7.5 s on the default 10 s lease). An unknown value is refused.

## Tests

- `TestServingSetRules` (unit, fake clock): rules 1, 2 (withdraw survives a refresh that still
  says ready; readmit serves the directory's new generation, never the old), 3 (exact
  generation; drains applied), 4 and 6 (stale at 1.1 s with a 1 s bound, revived by a
  reconcile). Also: withdrawals forgotten when the replica disappears, an older read never
  overwriting a newer one, and a positive staleness bound.
- `TestPgAgentKeepsTheServingSetInStep` (PostgreSQL plus the real agent loop, with a Python echo
  app as the replica):
  - rule 1 before start; generation 1 serves once ready;
  - a real session release triggers a recycle. Sampling every 2 ms, generation 1 is refused from
    the moment the directory shows `recycling`. **Generation 2 served 4–15 µs after the
    directory showed it ready** (refresh on transition, not the next tick);
  - a **new version retires the old replica**: it is refused from the moment the directory shows
    it non-ready;
  - a stalled `Replicas` read makes the set stale (refusal), and it recovers;
  - shutdown clears it;
  - a **restart under a new epoch** starts empty, serves only its new replica, and refuses both
    earlier replicas.
- `TestPreparedServingCheckFlag`: `directory` builds no set, `local` builds an empty refusing
  one, and an unknown value is an error.

**Shown to fail without the rule.** With the `withdraw` calls in `retireSlot` and `closeSlot`
removed (job `plan24-a2-red2`), the test failed 3/3: "the retiring replica served while the
directory showed "removed"". An earlier red run removed only the recycle's withdraw (job
`plan24-a2-red`) and still passed 3/3. That is correct behavior, not a weak test: a recycle only
starts because a reconcile saw the replica `draining`, and that reconcile's `Replace` has already
dropped it. Withdrawal there is defense in depth. Retirement is where it is essential, and that
is what the test now checks. The code was restored after each red run.

## Gates (exit codes)

- `go build ./pkg/... ./cmd/...`, `go vet` on the changed packages: 0.
- Serving set and agent tests (`-race`, `-count=3`, job `plan24-a2-green`): 0.
- Suite `./pkg/directory/appdir ./pkg/appapi ./pkg/gateway ./pkg/ingress ./cmd/sema-app`
  (`-race`, job `plan24-a2-suite`): all 0 except appapi's known
  `TestPgHostedArtifactUploadOnMinIO` (fixture lacks migration 0073). All jobs had cleanup
  confirmed and were settled.

## Not yet verified

- The compiled prepared worker under Docker with `--serving-check=local`. The compiled-worker
  tests ran in the default `directory` mode only.
- Latency. The point of A2 is the `ingress_check` setup stage on the real Finland worker, and
  only the bench measures it. Plan: one Phase 2b stack, the same campaign run once per mode.
