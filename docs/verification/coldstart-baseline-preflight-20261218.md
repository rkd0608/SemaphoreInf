# Cold-start baseline preflight, December 18, 2026

User authorized a real baseline after the diagnosis on branch `codex/cold-start-diagnosis`, HEAD `deb4a67`. No timed GPU baseline has run yet.

AWS login was renewed with explicit user approval. `aws sts get-caller-identity --profile w0-run` succeeded for the expected account. Nebius login completed too. The configured project instance list returned `{}` with exit status zero. No GPU was created.

Stage and prod status both failed at Terraform output `platform` missing. A paginated AWS CLI EC2 query in the configured region eu-north-1 for pending/running/stopping/stopped instances returned `[]`. This is scoped to that region and those states. The stage API hostname failed DNS resolution. These findings supersede the continuation registry's old prod-running assumption for this attempted baseline.

A read-only stage Terraform plan succeeded, with 199 additions, zero changes and zero destroys. It includes API, controller, analytics, gateway and relay hosts plus RDS. The plan is local at `/tmp/sema-coldstart-stage.tfplan` with text at `/tmp/sema-coldstart-stage-plan.log`. It was not applied. Auth0 bootstrap secret is absent from the current process environment. Rebuilding stage introduces ongoing platform costs and requires separate user confirmation, requested during this session.

The selected comparison is Reality Quest Vision on one fresh H100, with the 465 GiB non-replicated worker disk and concurrent image/weight download. The local app spec pins image digest `sha256:893ad97e9a16d0eacf0846746879a98bab2d0d72df2f0d90062522373b3583ea`, requests one H100, has min/max replica count one, and has no warmup hook. First useful inference must be measured separately from health readiness. Rebuilding an organization may require import/rebinding of the old prod artifact and image proof. This is preparation, not evidence of a speedup.

No paid resources were launched and no infrastructure was changed. Existing root binary modifications were preserved. Baseline execution awaits an available platform or approval to rebuild stage, then bootstrap access and exact launch review.

## Approved stage rebuild in progress

The user approved rebuilding stage and keeping it running on December 18. Terraform apply is running from the reviewed saved plan; log `/tmp/sema-coldstart-stage-apply.log`. No prod deployment is requested or needed for this baseline. The existing user-held bench environment contains the Auth0 bootstrap key name, so it can be injected into the bootstrap process without exposing its value.

The release compiled from `deb4a673471f` with documentation changes (`deb4a673471f-dirty`). The build wrapper failed only at final logging because its output argument was relative. Independent `Release.load` validated both binaries against the generated manifest. Linux agent SHA-256 `3ee648f3c4673a84b5d62af7b0fdce565b2a253561cc8d14f8bd08cbd77739ae`; CLI SHA-256 `fccb38bd1b6a067864d83292398d9fb93c8ceb64005ddc28860084b491583f1d`. Release directory `dist/releases/coldstart-baseline-deb4a67-20261218`.

Focused `go test` suites passed for `pkg/agent`, `pkg/appartifact` and `pkg/provider/nebiusprov`. Registered local job `coldstart-checks-20261218` is settled. Stage rebuild remains registered with handover unsafe until resolved.

Stage Terraform apply completed successfully with 199 additions, zero changes and zero destroys. Bootstrap is running with the verified candidate, AWS_PROFILE=w0-run and the Auth0 key sourced only into its process environment from the existing user-held file. Log `/tmp/sema-coldstart-stage-boot.log`. Agent published by its content hash. No model GPU has launched yet.

## Bootstrap and public-import failure

Stage bootstrap completed at 2026-12-18 15:46:37 UTC. All five roles booted. User completed stage CLI authentication. Test organization `org_d7f79bf1bd5c6300bca60ce70a6dcc36eaa993573deefb0963873ecbfe6fc867` was created. First import `imp_0f36e95d9860986eb71078a8d963b05cdf0f04bc9f418b017d46ff3be20a1aab` failed before downloading (`downloaded_bytes=0`, `failure_code=import_capacity_unavailable`). Full API warning recorded `needed_bytes=4999831048`. Host readback showed `/tmp` is tmpfs with 4,099,837,952 bytes available and root disk has 83,141,173,248 bytes available.

Earlier artifact preparation fixes did not cover public import. Preparation streaming is described in ADR-141. Public import still calls `os.MkdirTemp` and checks `os.TempDir`. API bootstrap now renders a private disk state directory and `TMPDIR=/var/lib/sema-artifact-import`. Equivalent stage systemd drop-in `/etc/systemd/system/sema-stage.service.d/import-scratch.conf` was applied and API restarted successfully. Root disk capacity was independently read back. Bootstrap renderer suite passed 19 tests. Retry import `imp_08ef7712bb7b6a77fd5489a6f9feca11fa99083a4fb5613b836b3b244db4ab15` is running. No H100 baseline has run yet.

## H100 baseline started

Public import retry succeeded, with 17,545,914,364 downloaded bytes and zero reused bytes, from 15:49:04.311622 to 15:57:01.186090 UTC (476.874 seconds). Artifact identity `18455e2446e5d674db768d672335de525cf3a5fa379f3dea87673716114c6c34`. Candidate deployment accepted revision `rev_efef98c4233e844a9330f2e28a734d9bfe033d551fe883f98228b13722b0d7ac`. API artifact verification completed before the worker allocation.

Allocation `stage-nebius-h100-d902afc1147b64ae` recorded intent at 16:00:06.813589 UTC. Provider instance `computeinstance-e00q7c32cvwn3ax0k6` matches that allocation. Live provider readback confirms preset `1gpu-16vcpu-200gb`, platform `gpu-h100-sxm`, boot disk 465 GiB `NETWORK_SSD_NON_REPLICATED`, managed encryption and source image `computeimage-e00q00k3ynmtj8rs8k`. Worker is booting; readiness and first inference remain pending.
