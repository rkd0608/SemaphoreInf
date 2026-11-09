# S3 Moshi run 1 — FAIL at first-session probe (2026-11-08)

The one approved attempt built the pinned upstream Dockerfile on Modal and ran the in-container
Postgres/API/deploy/contained-agent/gateway stack on one H100 80GB. The app reached the agent's
HTTP readiness gate. The first session probe then raised `AttributeError`; **zero completed
sessions**, no duplex proof, no restart/reuse proof and no two-session usage proof were retained.
S3 remains active, with outsider onboarding also pending. This is attempt 1 of plan 12's maximum
2 attempts, not a completed milestone.

[Original failed report](gpu-s3-moshi-20261108.json) is retained unchanged, bound to original
[proposal](s3-moshi-plan-20261108.json), run `1f81a8b9807a40c699e505ed96451cd6`, reservation
`28c896e6baf54301bde8cf241007996d`, sandbox `sb-45NHfIGr1K14N9sJT5Karw`.
The job reports `stage=session_1`, `error_type=AttributeError`, no completed sessions and
`inner_cleanup_confirmed=true`. The launcher observed the outer sandbox alive before terminating
it, then confirmed termination. A separate read-only status check returned terminal exit **137**.
No owned cloud job remains, and no creation retry was made.

Bounded startup diagnostics observed Moshi retrieving its checkpoint and an H100 80GB at 4 MiB
before loading. Final loaded GPU memory and session media were not captured. Reaching an HTTP
readiness gate is not a measured GPU-serving or audio result. The upstream image's mutable
base/dependency/model resolutions remain a limitation; the remote resolved sphn version and
full failure traceback were not retained.

## CPU diagnosis and one local correction

The [real codec diagnostic](s3-codec-cpu-20261108.json) resolves Moshi's declared
`sphn>=0.2.0,<0.3.0` range to **0.2.1** locally and reproduces an `AttributeError` in
`SphnCodec.encode`: `OpusStreamWriter` has no `read_bytes` method. Its only public method is
`append_pcm`; the reader's only public method is `append_bytes`, with no `read_pcm` method.
Pinned Moshi `server.py` lines 83 and 122 likewise use return values directly from those append
methods. This demonstrates a real probe bug matching the remote error type, though the remote
report alone cannot establish the exact failing line.

The probe now uses those return values. A real CPU Opus encode/decode roundtrip produces
non-silent PCM, and all **11** focused real-codec/duplex/launcher checks pass. The earlier three
framing fixtures used an identity codec and therefore missed this API incompatibility. No model
source, app command, GPU profile, duplex criterion or pass requirement changed.

Read-only monitoring also exposed an SDK field mismatch: Modal 1.6.3 uses `App.app_id`, not
`App.object_id`. The launcher's ambiguous-create reconciliation now uses `app_id`; the strict
fake fixture matches it. That path did not cause this run's failure.

New proposals require CPU job and real-codec evidence hashes to match current code. The new
[unclaimed rerun proposal](s3-moshi-plan-20261108b.json) binds the correction and both CPU proofs.
It remains one H100 for at most 3,600 seconds, no retry, with $10 estimated sandbox compute plus
unverified image-build charges. A second attempt requires fresh user approval. If it fails, stop
and review scope with the user, per plan 12. No rerun authorization or allowance raise was made.

## Budget and authorization

The user supplied test credentials in response to the explicit single-run proposal; this was
recorded as approval of that run. Credentials were supplied only through process environments;
values are absent from project artifacts. The authorization is claimed and consumed. The $10
reservation remains in the ledger despite failure; reservations are not actual billed spend.
Cumulative reserved compute is **$202.809999**, versus $192.809999 before this attempt. The rerun
proposal would add $10 to **$212.809999** if separately approved; it is not a standing retry budget.
