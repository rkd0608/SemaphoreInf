# Settlement hardware result and local binding correction — 2026-11-06

## Result: fail, preserved unchanged

The one authorized v0.27 H100 attempt failed with
`deferred_settlement_pending_append_mismatch`. The immutable
[raw report](gpu-settlement-capture-20261106.json) has SHA256
`21d5e4a6556f5d210b0e610f1f744331964dc09669fee07f95ef4aac1df0d460`.
Its manifest is `7696bb177b282579f8641a0b59795a7c0959df5d40bc2e61a1b475bbf5eb09d5`;
the saved offline plan and executed bundle hashes match. This is a failed test, not a hardware
settlement pass or a full state-recovery result.

Exact-image CPU preparation passed, including native host/private-RNG bookkeeping, MessagePack
receipt checks, playback serialization, append counters and sticky barrier poisoning. Its import/
canary took 25.516 seconds; the CPU container terminated before H100 creation. H100 startup took
220.252 seconds. Actual history/reconnect/stale-lease checks and a preparatory turn passed: six
input chunks, 263,040 fresh audio bytes, two naturally completed responses and confirmed simulated
playback. All-stage keep-pause acknowledged input sequence 8, turn epoch 1 and accepted output 35.

The new worker settlement guard then refused before device/host mutation. Capture and resume were
not attempted. The raw scenario's failed resume status means the scenario did not complete, not
that a resume operation was observed to fail. Native session close/release remains unverified.
The engine process group stopped; the same UUID returned from 4 MiB before startup to 4 MiB after
termination. Both owned containers confirmed termination. No GPU remains owned by this test.

## Reproduction and correction

The provider incorrectly expected `(epoch, seq)` inside `pending.row_payloads[row]`.
The pinned whole native `model_executor/duplex_sampling.py` instead builds sampling rows from
outer `additional_information_cpu["duplex"]` or the worker intermediate buffer. The outer mapping
owns session/epoch/sequence; `DuplexSamplingRow.payload` is its inner **media-only** object.
`prepare_duplex_sampling` publishes that media object unchanged. Earlier local fixtures placed
epoch/sequence inside media and therefore did not test the actual native boundary.

The regression now loads the whole unmodified native sampling module, verifies its bytes against
the pinned Git base, executes its real request selection/row construction and actual model row
publication. With a real native row lacking media epoch/sequence, the positive settlement/capture
test reproduced the same failure before the fix. It passes after the correction.

New patch 29 / experimental **v0.28** binds the selected request's real outer native session/epoch/
sequence to the prepared append and requires the exact inner media object alias. The owner fence
revalidates mapping/object identities and native cursors. Forged media cursors cannot override stale
outer metadata. Changed-at-fence metadata, foreign sessions and replaced media objects refuse;
native cached-metadata fallback works. The guard was corrected, not removed. Existing failure
poisoning and receipt/authority checks remain intact.

The native sampling source is now an explicitly hash-checked runtime dependency in the candidate
manifest. The new manifest SHA256 is
`2139c0222253225f9419cec375298b2d8efc436f843ce4e1557baf9d70430e72`.
The original patch 28 and failed GPU report remain unchanged. The future exact-image CPU canary
also now exercises this real native row/outer-metadata binding; that latest canary addition has
**not** run in the actual image after the correction.

## Current verification and next boundary

All **28 focused settlement tests pass in 3.77s**; all **164 validation-harness tests pass in 4.27s**.
The complete current engine CPU suite passes **1,105 tests in 92.86s**, including full patch-series
reproduction. Source/profile verification checks **29 patches / 56 files**; the unchanged owner census
verifies 84 owners / 919 fields. The changed provider/new tests and harness pass Ruff checks; the diff is clean.
No v0.28 GPU result is claimed. Candidate image remains null; hardware/all-stage capability flags
remain false. Settlement/capture must pass in the real loaded model before proceeding to any
hardware recovery claim; coordinated all-stage/device apply and activation remain missing software.

The claimed reservation is `afbb8661d325459eb3912181e4d813b1`. All prior envelopes and this full
$1.266667 maximum are retained: **$56.143328** under the **$56.176661** ceiling. Actual billing is
unverified. This one-attempt authorization is consumed; **no GPU retry** was started or is admitted
by this record. Continued work after the failure was the local native-boundary reproduction/fix.
