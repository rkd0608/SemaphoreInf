# Reality Quest customer deployment continuation

2026-12-11 ET. The user released the platform checkout and this chat claimed packet
`59286bc89772e82637d17a4d` as writer `01a26213-a050-72e1-b6f0-2c76dd0e658a`.
Existing source, the dirty root binary and historical cleanup-only registrations are preserved.
The user authorized finishing the hosted game through the public Semafore CLI and existing
email account. This does not waive the exact paid launch/source/IAM/DNS review or authorize teardown.

## Fresh provider readback

The user approved renewing `aws login --profile w0-console` and completed sign-in. STS verified
account `014498623375`. The waiting local login process was stopped after a separate STS check
succeeded; its local job was settled. No credential values were read or recorded.

Stockholm `eu-north-1` readback:

- H100 request `3999ee7b67c94d77a5eb1319d4797490ZzMk7zCv` remains **`CASE_OPENED`**,
  `DesiredValue=16.0`, support case `179695709500678`.
- Applied EC2 P-family quota `L-417A185B` remains **`Value=0.0`**.
- All-page EC2, RDS and owned-AMI results are respectively `Reservations=[]`,
  `DBInstances=[]`, `Images=[]`. These are selected-region observations only.
- The existing site bucket contains the installer/latest pointers and six v0.1.0 release files.
  No v0.1.1 objects were present at that read. Its Terraform outputs still identify
  `semafore-site-014498623375` and CloudFront `E1716G08J2Z37P`.

The stack requires a fresh deployment. No paid control plane, GPU allocation, image bake,
model transfer, DNS/IAM change or teardown has occurred here. An applied quota of 16 supports
one p5.4xlarge, whereas Reality Quest's three current isolated H100 model profiles require
48 P-family vCPUs for simultaneous warm service. Do not silently colocate or change models,
precision or hardware. The pending 16-vCPU request is not full-game capacity approval.

## Bounded platform correction

The previously reported `TestPgNameReuseWaitsForTheDeleteToComplete` failure reproduced the
cleanup lock-order problem: the organization row lock blocked before the later `SKIP LOCKED`
guard. A second sweeper could then call the provider remover after the first call timed out.
`RemoveRetiredRepository` now skips an already-locked organization before taking the
build-target lock, retaining incarnation/access checks and the transaction-held provider call.

The first full affected run also found a missing PostgreSQL diagnostic preload in this chat's
disposable fixture, and the old single-profile test still expected pre-Plan-34 controller
selection. The fixture now enables `pg_stat_statements` and I/O timing; controller tests use
explicit provider identities and retain the local path while asserting cloud supply monitoring.

Fresh real PostgreSQL race checks passed **617 test/subtest results, 28 explicit skips** across
`pkg/appapi`, `pkg/directory/appdir` and `cmd/sema-app`; `go vet` passed for all three packages.
The cleanup test passed in 0.31 seconds in the first run. This does not qualify all Plan-34
adapters or any hosted/GPU behavior. The skipped Docker/MinIO/hosted fixtures remain unproved.

Logs: `/var/folders/v_/sxq9zc4d1xl7p3zgmd5prw480000gn/T/rq-platform-recheck-hl8rkq_j`.
The wrapper stopped its private database and settled its owned job on exit0. Only stopped
disposable PostgreSQL data from this chat's two completed runs was removed, reclaiming about
885 MB; logs remain. Historical resources and shared compiler caches are preserved.

## Public CLI release candidate

The installed public v0.1.0 CLI refuses Reality Quest's 17,545,914,364-byte vision manifest
at 8 GiB. Normal customer authentication also cannot reach the not-yet-deployed public API.

Candidate v0.1.1 source is isolated on `codex/cli-release-0.1.1`, commit
`7b01ce5e9c44a85784a7ad1da43e8225330030a4`, tree
`3ff3d594451feb2363f41c14afa3dff27add5d39`. It uses the verified pre-Plan-34 commit
`fa34955e103c4fc137163955c650244b6bf9c6b8`, with only the bounded repository-cleanup
fix backported. All 2,476 tracked candidate files match the committed tree exactly.
No worktree or second writer was created; unfinished provider code is excluded.

Selected real PostgreSQL/race CLI, manifest, artifact, authentication, deployment, image and
installer checks passed **90 test/subtest results, 2 optional skips**; vet passed, and all
**12 release-builder tests** passed. All four binaries built successfully with the existing
release builder's fixed source/compiler and hosted origins.

Candidate logs and receipts:
`/var/folders/v_/sxq9zc4d1xl7p3zgmd5prw480000gn/T/rq-cli-release-8foe4740`.
The existing publisher changes only the versioned CLI assets and installer/latest pointers
in the shared site bucket, then invalidates those two CDN paths. No distribution or DNS
configuration change is needed. [AWS invalidation API](https://docs.aws.amazon.com/cli/latest/reference/cloudfront/create-invalidation.html).

### Published and installed through the customer path

The exact source branch was pushed before publication. The existing publisher completed
successfully for **v0.1.1**, updating only CLI assets and the installer/latest pointers.
The installed public v0.1.0 reported the available upgrade; normal `sema-app upgrade`
installed v0.1.1 at `~/.local/bin/sema-app`. Subsequent `version` reports
`sema-app v0.1.1 darwin/arm64`, and `upgrade --check` reports it already installed.
The installed SHA-256 matches the built release:
`6e397554018070bb1fb582f975524f889e6adcd4e38e3cdc99ae879015b6675e`.

The actual installed public CLI now validates the full vision spec, returning `valid=true`
and canonical spec SHA-256
`18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
Normal `auth login --origin https://api.semafore.app --device reality-quest-customer`
still reports `could not reach the hosted authentication API`; no substitute credentials
or development endpoint were used. Runtime deployment remains unproved.

Release binary SHA-256:

| Target | SHA-256 |
| --- | --- |
| darwin/amd64 | `48c4c3314d70f48ce8f2b9d6ae301a69f6c53940872fdcd35a365be824e42b6c` |
| darwin/arm64 | `6e397554018070bb1fb582f975524f889e6adcd4e38e3cdc99ae879015b6675e` |
| linux/amd64 | `53b5cccc2766da4586c4fda6821bc7d3193e495cf3c6f71d12a4ddf4366df331` |
| linux/arm64 | `473c45fdbf51c56b56832f9a886e60cd6d3e1d4a21de13c816521f24988b281c` |

## Application and web host

Reality Quest uses pip-installed `semafore==0.1.1`. The app/session and vision, TTS and ASR
models are Semafore apps; Vercel serves the frontend and bounded invitation/grant admission.
Browser media connects directly to the admitted Semafore session. The SDK does not replace
the inference engine; Qwen TTS remains on semafore-engines.

[Deployment packages PR2](https://github.com/semafore-inc/reality-quest/pull/2) passed CI.
The protected [Vercel preview](https://reality-quest-o6ovdcqjy-rkd0608s-projects.vercel.app)
built successfully. Invitation/grant admission remains closed until actual Semafore app IDs,
scoped keys, exact origin and configured Vercel rate-limit rules are verified. No real hosted
model inference or physical camera/microphone test is claimed.

Next: prepare the exact worker-image/stack freeze;
once the GPU route is viable and reviewed, deploy the stack, complete normal email login,
publish images/import pinned artifacts, bind scoped secrets and deploy all four apps through
the CLI. Open the invited web demo only after real game/model/output/metering checks pass.
