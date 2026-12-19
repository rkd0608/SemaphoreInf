# Custom containers on stage, December 18, 2026

Branch `codex/cold-start-diagnosis` from `deb4a673471f`. Both builds report the same dirty version. Identify the candidate by the Linux SHA-256 `47403799956690e43c22287de2d573ae92b861b95d6d4fd38fd60f05e3ab9791`.

## Changes

- Overlap public artifact part uploads with sequential scratch reads, bounded by the placement copy pool. Preserve version order and recompute the whole-file SHA-256. This affects deployment with imported files. It cannot shorten a cold start when those files are already prepared.
- Download the pinned worker binary concurrently with Docker installation on stock CPU instances. Require both operations to succeed and verify the binary before execution.
- The old CPU deployment stayed in warming with empty allocations. The operator supply snapshot at 16:31:33 UTC returned `image_denied`, with account, quota and offering ready and 11 machines of quota headroom. EC2 identified the configured image as public AL2023, available x86_64, owner 137112412989. The controller required a private account-owned image. Accept that publisher and AL2023 name prefix only for the stock CPU path, still requiring the exact configured ID. Prepared workers retain the private account check.
- An HTTP body or path selects HTTP outside a project. The CLI previously defaulted to WebSocket. The local CLI regression supplies a fake grant and checks streamed output. Race-enabled tests also cover out-of-order public uploads, boot script ordering and image publisher restrictions.

## Experiment

Use isolated organizations with the same single public file (2,716,270,024 bytes, SHA-256 `0a88b98e9f96270973f567e6a2c103ede6ccdf915ca3075e21c755604d0377a5`). Measure import creation to success, separately from app launches. Baseline import `imp_39dfee736883d6b8d7a39557476b9c59e391e15e9e1c2c7df4a7be59b547d9da` took 73.225426 s, attempt 1, zero reused bytes.

For CPU launches use independent unweighted HTTP containers that reverse the bytes of POST /reverse. Require the exact response `8121-gnigats` to `staging-1218`. Python uses a known starter base with a new command and one requested warm replica. Node uses a public linux/amd64 manifest resolved directly from node:22-alpine, `sha256:b68355f52e69a1401b0dfa53f8655f4fe906cf92729e6a5a4b25966de109c975` (61,542,661 compressed layer bytes), zero minimum replicas, and this command via node -e.

```js
require('http').createServer((req, res) => {
  const chunks = []
  req.on('data', chunk => chunks.push(chunk))
  req.on('end', () => res.end(Buffer.concat(chunks).reverse()))
}).listen(8765, '0.0.0.0')
```

No catalog entry, engine hook or preload is used. A new deployment does not establish that a registry or upstream cache was cold. Compare CPU measurements only to a matching CPU starting state. See the separate [GPU targets](coldstart-goals-20261218.md).

## Stage observations

The API process reported the candidate digest, HTTP 200 and zero restarts. The rollout completed at 18:53:12 UTC with the normal host health checks. Stage has its release canary disabled. These are separate manual probes.

Two attempts to submit the second import under the first organization's app name returned HTTP 404. The API masks cross-tenant names in importAppIdentity. The CLI incorrectly diagnosed disabled public imports. A local follow-up changes this message and includes a regression test. This follow-up is outside the staged CLI binary.

With a unique name, import `imp_5d997527c7c7f152e4ffa44dcfffc2e893eac166c45cb527687229183978cac2` succeeded at 18:50:55.205806 UTC after 50.132747 s, attempt 1, zero reused bytes. Both receipts identify artifact `fae4de8873c8d6307a9a0366214c9029a3118826f10f889a922e29acb77fd5f2`. Observed reduction 23.093 s (31.5%). One pair, different times, no control for source throughput. This comparison includes queue and source download. It does not isolate upload throughput.

At 18:51:06 UTC the controller reported image ready and an empty refusal reason. Python allocation `stage-aws-cpu-032b199dae9161fa` began at 18:51:07.760171 UTC. EC2 reported launch at 18:51:08. Docker came up but the agent download timed out (curl 28). The worker resolved the public download and registry hosts, but only the private API responded to HTTPS. Its route table contained only VPC-local and S3 routes. TCP 443 egress was restricted to two security groups and S3. The stage Terraform plan for worker_internet adds one worker HTTPS rule and updates one route table to use the existing NAT. No resources replaced. Exclude this interrupted launch from clean latency comparisons and retain it as a failure.

Node revision `rev_1e1597c3232a671470e9421b99ff08215d4525c3f95621fa40c56bf413b6bac6` deployed with min_warm=0, ready_replicas=0, available_slots=0 and allocations=[].

All 19 Terraform offline tests passed with isolated mock state for stock CPU networking. At 18:56 UTC the stage network change was pending approval. The original instance still had no agent and cloud-final was activating. No cold response time can be inferred from these runs. A scale-from-zero measurement requires starting a request after network readiness and checking output, allocation phases and retry history.

## Approved worker HTTPS and assisted probes

The user subsequently approved stage worker HTTPS. Applied the saved Terraform plan (one worker security group rule added, one NAT route table updated, zero destroyed). Production was untouched. The original CPU allocation failed with never_ready at 19:02:08 UTC. Its replacement reached the pinned public agent (200) and the registry (401 authentication challenge) after the change.

The stock worker then failed runtime verification. Docker had no images and the mandatory user-namespace/init probe uses --pull=never. Fetching the platform helper by its exact pinned digest on the two test workers allowed the existing verification to pass. Both probes below include manual assistance.

- Python replacement `stage-aws-cpu-275cbfd505f47db5` reached admittable after 141.534 s. The test POST returned HTTP 502. The handler traceback showed an absent Content-Length. The gateway wrapped the request body without propagating its parsed length. It now preserves the parsed length while retaining the byte cap and stripping raw framing headers. Separate tests cover fixed-length and unknown-length bodies.
- Node `stage-aws-cpu-064b10c89f21badb` reached admittable at 95.301 s, with 87.600 s machine boot. The correct reverse response arrived 97.035 s after CLI invocation. DNF started at 19:04:00 UTC, loaded repository metadata through 19:04:24, began the package transaction at 19:04:29 and generated the completion cache at 19:05:01. Runtime verification began at 19:05:04.800 and passed at 19:05:12.925. This is a diagnostic observation, unsuitable for a speedup comparison.

## Follow-up release and measurement method

Candidate Linux SHA-256 `54923fbf2590252b4045cfe086cfd4f3a77ceafa0fa33092f8c155b1064446f0`. All stock CPU hosts fetch the pinned platform helper before executing the runtime check. DNF omits documentation and shell completion cache generation. Prepared images retain their existing bootstrap. The gateway change applies to all HTTP stream apps. Race-enabled gateway, EC2 provider and artifact package tests passed.

[Stage HTTP probe](../../infra/validation/stage_http_start.py) accepts fixture files for any deterministic CPU HTTP response. It checks the starting state before sending one request and measures from local CLI invocation through the first byte and last expected byte. It verifies exact output, exit status and revision continuity. The CLI and external network are included. A serving result uses an already active process. A cold result requires a new allocation. These checks do not measure an enrolled host starting a fresh process.

A second independent workload uses php:8.4-cli-alpine linux/amd64 manifest `sha256:6e5bd1f1a3e53becac3e2ed3c268dcfa58d2b490d31385d9bab463872ede46ef` (41,958,859 compressed bytes). Its built-in HTTP server responds with the SHA-256 of the POST body. Use the same 12 bytes as Node, compare all 64 lowercase hex characters and require no trailing bytes. The Python app keeps its original handler to test compatibility.

On direct public images the agent pull callback can return immediately. Docker then fetches missing layers during create. See [agentPullWith](../../cmd/sema-app/durable.go) and [replica creation](../../pkg/agent/app_replica.go). A near-zero image_pull span does not prove a cache hit.

## Runtime recommendation

Keep the customer image and command independent of the backend. The current implementation uses Docker for the lifecycle, mounts, networking, isolation checks and GPU configuration. Move runtime installation and the platform-owned helper into a versioned CPU base machine image. Keep per-release agent download and digest verification independent of that image. Retain stock boot as a fallback. Test boot disk latency, patch ownership, isolation and cold miss performance before making it default. The GPU worker already prepares Docker at image build time. Its measured image bottleneck needs separate layer reuse and delivery work.

## Clean stock-host comparison

The release completed at 19:14:56 UTC. Both newly allocated workers reported the candidate agent digest above, passed runtime verification on the first attempt and answered correctly. [Probe reports](coldstart-cpu-20261218.json) include the raw phase timings. The Python application was unchanged and its serving request now passed in 1.419 s on the existing worker. Its original boot remains an assisted run.

| Stage CPU, t3.small | Node | PHP |
| --- | ---: | ---: |
| CLI through exact cold response | 90.371 s | 90.256 s |
| Allocation through admission | 87.895 s | 87.623 s |
| Machine boot including enrollment | 81.902 s | 82.283 s |
| DNF repository access through transaction completion, within boot | 61 s | 64 s |
| Enrollment, within boot | 0.276 s | 0.325 s |
| Container creation including implicit fetch | 4.034 s | 3.390 s |
| App startup | 0.572 s | 0.564 s |
| Next serving request, same allocation | 1.170 s | 1.243 s |

One pair of requests per app, run concurrently from the operator machine. Node DNF began repository access at 19:15:23 UTC and completed at 19:16:24. PHP ran from 19:15:19 through 19:16:23. Skipping docs and completion caches did not eliminate per-machine package installation. Direct public CPU launches and the historical GPU run have different starting states and payloads.

## Runtime-only CPU build and interrupted comparison

User approved a single temporary CPU builder, private image, snapshot and stage tests. Built in eu-north-1 on a private t3.small with no IAM profile. The builder's SSM agent reported AccessDeniedException for the default management role, so verification used the EC2 console. The initial shutdown left the final console buffer empty. The first verification reboot received invalid user data (27 bytes). The corrected 1,059-byte script matched the EC2 readback. On that same builder, verified the marker and absence of the baked agent, ran a checksum-verified temporary preflight binary from /run, confirmed the sole Docker image was the platform helper, stopped Docker, cleared cloud-init state and host keys and reset machine ID. Observed SEMACPU_VERIFIED before stopping. Private AMI `ami-08c47c596d5b5187d`, encrypted 8 GiB snapshot `snap-0ecaf7d2389756edf`. Temporary builder `i-08a79383724b748ed` termination confirmed. The AMI and snapshot are retained.

Linux agent `3962a8d742819c8d817dceb0db73c076835386a0a7c6e101709e42d212d80953` still downloads at boot. Both test instances reported that hash, booted from the new AMI and passed runtime verification. At first, the API verifier still expected the stock AMI. Both workers experienced repeated HTTP 401 refusals. Correcting the exact image pin allowed enrollment and valid output after 136.819 s for Node and 143.900 s for PHP. Keep those results as interrupted samples. No worker identity check was bypassed. The controller's stored legacy AMI setting was also aligned. The deployment code now synchronizes the AMI on bootstrap, release and rollback. Regression coverage checks the profile and both role settings.
