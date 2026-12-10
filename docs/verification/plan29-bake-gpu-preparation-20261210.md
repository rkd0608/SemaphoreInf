# Remote-build AMI and hosted GPU preparation

2026-12-10 ET. Preparation and local checks only. No AMI bake, AWS/Nebius resource launch,
cloud image publication, hosted workload or GPU validation was executed.

## Prepared bake

`infra/validation/remote_build_prepare.py` creates a private, deterministic local pack. It has
no cloud client, subprocess launcher or build action. Start with a review template:

```sh
python3 infra/validation/remote_build_prepare.py --write-template --out /tmp/build-inputs.json
```

The template pins the current six recipe files. Every unobserved environment identity is an
invalid `REQUIRED_REVIEWED_VALUE`; it cannot pass preparation. Fill those values from reviewed
inputs, keeping private keys and credentials outside the file:

- The reviewed source commit and SHA-256 of six **Linux amd64 ELF binaries**: `sema-app`,
  `buildctl`, `buildkitd`, `rootlesskit`, `slirp4netns`, `runc`. Use the selected BuildKit
  **v0.30.0** release and explicitly pinned compatible dependency releases. ELF checks establish
  format, not binary provenance; review upstream checksums and the compiled binary's source.
- Exact base AMI and its owner, target account/region, root device (`/dev/sda1` or `/dev/xvda`),
  `uname -r`, SHA-256 of `/boot/vmlinuz-<release>`, and the complete installed Debian/Ubuntu
  package set. `verify-base.sh` hashes sorted `dpkg-query -W -f='${binary:Package}\t${Version}\n'`
  output and refuses kernel/package drift before provisioning. The fresh base must already
  supply all dependencies in `provision.sh`; the recipe installs no floating packages.
- The uncommented Ed25519 supervisor **public** key, RFC1918 transfer and VPC resolver addresses.
  These must agree with the build service and guest network. The TLS origin must resolve to
  the transfer address and chain to a trust root already present in the pinned base.
- A separate reviewed bake namespace, private subnet, existing restricted SSH security group
  and passwordless-sudo base user. The operator needs a private route to that subnet. This is
  the trusted bake network; the disposable runtime uses the independent restricted build SG.

Then prepare and verify locally, without invoking Packer:

```sh
python3 infra/validation/remote_build_prepare.py --config /tmp/build-inputs.json \
  --inputs /absolute/verified-linux-binaries --out /absolute/new-private-bake-pack
python3 infra/validation/remote_build_prepare.py --out /absolute/new-private-bake-pack --verify
```

The pack contains only allowlisted binaries, public inputs, recipe files, the canonical image
manifest, a generated Packer template and a hash inventory. It refuses wrong digests, symlinked
binaries, wrong architecture, recipe drift and an existing output directory. Verification refuses
missing, extra, changed or symlinked pack entries. Nothing in the input directory outside the
allowlist is copied. The preparation receipt stays `not_run`, `launch_ready=false`,
`paid_run_started=false`.

The generated template pins **Packer 1.14.0 / Amazon plugin 1.8.4**, one `c7i.xlarge`, an encrypted
40 GiB gp3 root and a fixed base AMI plus owner/architecture filters. It disables public IPs,
uses private SSH and an existing security group, attaches no instance role and does not share
the resulting AMI or snapshots. It tags the instance, volumes, image and snapshots with the
bake namespace and manifest hash. Same-name images cannot be forcibly replaced.

The trusted bake enables IMDSv2 with hop limit 1 so base cloud-init can install Packer's temporary
SSH public key. Packer clears that key afterwards. The runtime guest has **metadata disabled**,
no role and no user-data, as before. Packer `init` and `validate` are tooling checks; **`build`
creates paid resources** and remains held. Execute a later approved bake from a separate evidence
directory so logs and `packer-manifest.json` do not modify the immutable input pack.

Before that future bake: authenticate and confirm the exact target account/region; inspect the
base owner, disk mappings, private route and complete bake SG rules; register one owned job with
a deadline and temporary-resource cleanup instructions; review the exact diff and obtain fresh
paid approval. Keep the resulting AMI/snapshots under explicit retention ownership. Reconcile all
temporary Packer keypairs, instances, ENIs, volumes and intermediate images/snapshots from raw
logs/provider inventory. The preparation tool neither launches nor performs that reconciliation.
Price collection remains waived; this does not waive approval or resource ownership.

## Hosted CPU and real-GPU rows

The paid index now records this order: held AMI preparation/bake, `remote-build` CPU fault row,
then the separate `remote-build-gpu` real-model delivery row. These are opt-in prerequisites and
selectors, not an automatic launch chain. Existing M0 and default workload schedules are unchanged.

Both rows require `plan29_build_ami_manifest`, the exact object in `payload/manifest.json`.
The service's `ami_manifest_sha256` is `sha256:` plus the hash of that file's canonical bytes.
Freeze/preflight bind its account, region, transfer address and current recipe hashes. Before
admitting source, the hosted row reads the exact AMI, launch permissions and root snapshot:
private/unshared image, matching owner/manifest tag, x86_64 HVM/EBS, one encrypted disposable
40 GiB root, and completed owned encrypted snapshot. This is ingredient/provider evidence;
the actual rootless `RUN`, grant delivery and denial probes still have to pass. Inventory
credentials additionally need `DescribeImages`, `DescribeImageAttribute` and `DescribeSnapshots`.

The existing CPU selector `pre-m0-remote-builds` retains all four attempts: success, nonzero
exit, cancellation and worker loss, with reconnect recovery, exact image/weight/revision joins,
useful output, metering and positive build cleanup. Review its raw evidence against the same
AMI/configuration before approving the GPU companion.

The new selector **`pre-m0-remote-build-gpu`** selects `remote-build-gpu`. Use the existing R7
`http_llm` release pack with its pinned Qwen model bundle and public vLLM base. Add this frozen
object to the suite configuration (hashes are unprefixed hex):

```json
{
  "plan29_remote_build_gpu": {
    "base_image": "<http_llm image from model-manifest.json, public digest reference>",
    "fixture_spec_sha256": "<SHA-256 of http_llm-spec.json>",
    "model_manifest_sha256": "<SHA-256 of model-manifest.json>"
  }
}
```

The exact spec/model files must also be in the release's artifact inventory. The row verifies
their hashes, model base, vLLM serve command/environment, HTTP stream protocol, weight file
sizes/hashes and exact single-GPU spec. It requires the existing **real-device** R7 receipt,
matching GPU/profile/agent/image and host/CDI device agreement. It refuses a CPU or simulated
fallback before any hosted work. The guest builds on CPU; only the serving worker needs a GPU.

This row performs one successful remote build through the frozen CLI with an empty executable
search path, uploads model weights separately, reconnects to the same operation, and checks the
serving image/revision. It requires a fresh real-GPU device/catalog observation, **128 generated
model events**, one clean matched usage settlement, a useful response after invocation, and
the same worker/generation in a fresh post-response observation. The suite's existing release
path suspends the app and verifies that serving allocations are gone. Build cleanup remains
positively verified before completion. Raw logs, reports and provider records stay subject to
independent qualification review; index receipt joining never marks qualification proven.

The additional build and GPU boot/model-load/reply/release time require their own fresh approval
and frozen capacity/wall-clock allowance. Preflight requires at least `timeout_s + 3600` seconds
for the GPU row; the CPU row retains `4 * timeout_s + 600`. They require separate bounded
invocations. The fixed automatic service, private persistent source
storage, server preparation scratch, separate process-only EC2 credentials, SSH-agent signer and
trusted TLS listener remain required hosted setup inputs described in the
[implementation record](plan29-remote-build-20261210.md). They are not created by this offline tool.

## Local verification and remaining proof

The full local Python validation/localstack suites passed: **1,343 passed, 7 skipped**. The new
checks exercise deterministic held packs, input/architecture/symlink/digest refusals, pack drift,
private AMI/root/owner/sharing refusals, real-device/model preflight, generated-output/usage/retry
refusals and worker movement. Their synthetic files and provider responses are local test data.
Packer 1.14.0 with the actual Amazon 1.8.4 plugin accepted the generated template using `validate`,
with AWS credentials removed and cloud network access blocked. No `packer build` ran.

A real base/kernel/package inventory and reviewed Linux binary inputs have **not** been frozen
into a qualified bake pack here. The AMI bake/boot, private network/grants, hosted CPU fault cohort,
real-model GPU delivery and live cleanup inventories remain unrun. This preparation does not
close those gates or claim that Plan 29's independent developer qualification is complete.

The template follows the official [Amazon EBS builder configuration](https://developer.hashicorp.com/packer/integrations/hashicorp/amazon/latest/components/builder/ebs)
and [directory upload semantics](https://developer.hashicorp.com/packer/docs/provisioners/file).
