"""semaphore-bench: benchmark + chaos harness.

Wave 1 (Sim agent) implements:
- deterministic fleet simulator driving pkg/placement pure core with injected failure scripts
- workload profiles (60-min sessions, concurrency curves 1/2/4/8 per GPU)
- fault injector: kill-runner, kill-transport, lease-expiry race, gateway restart, slow client
- reporting: docs/plan/05-testing.md §7 thresholds are the pass/fail contract

Every chaos scenario (CH-01..CH-30) = one bench scenario; reports assert invariants I1-I6.
"""
