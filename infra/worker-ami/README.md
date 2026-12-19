# Prepared-worker AMI and network requirements

This directory defines the dedicated-worker image used by `sema-app controller --provider ec2`.
It has not been built or launched. Building it needs an approved run packet and process-only AWS
credentials.

## Image

`provision.sh` runs as root on a temporary Amazon Linux 2023 x86_64 build instance. It performs
these steps:

- Verifies the uploaded `sema-app` linux/amd64 binary against `AGENT_SHA256` and installs it at
  `/opt/semaphore/sema-app`. The boot user data verifies the same digest again at every start.
- Installs and enables Docker, and enables the SSM agent, which carries the enrollment relay.
- Pre-pulls the pinned helper image used for secret seeding and the egress forwarder. A test
  keeps it equal to the agent's pin (`pkg/agent/worker_ami_test.go`).
- Installs `pigz`, so Docker decompresses layers with `unpigz`, and sets Docker's
  `max-concurrent-downloads` to 6 beside the hardening keys (ADR-150 item 3, ADR-153).
- Pre-pulls `PREPULL_IMAGES`, space-separated `repository@sha256:<digest>` references; tags are
  refused before anything is installed. For a GPU image pass that GPU profile's list from
  `prepull-images.json`, which `infra/validation/engine_prepull.py --write` generates from the
  engine catalog (`pkg/engines/catalog.json`): built engines for the GPU type whose CUDA the
  profile's driver supports. An app built on a catalog engine then fetches only its own layers.
  `engine_prepull.py infra/worker-ami/gpu/<profile>.json` prints the list; a test fails when the
  file drifts from the catalog. L4 and A10G lists stay empty until `vllm@0.32-cu129` is built.
- Runs the shared `sema-app worker-preflight` against the pinned helper with networking
  disabled. The probe checks Docker user namespace remapping, the effective container UID
  map, and the presence of init. The booted prepared worker repeats the CPU probe before
  enrolling. An image that already carries the selected GPU stack can set
  `WORKER_GPU_PROFILE` to a bounded JSON file with `docker_version`, `driver_version`,
  `toolkit_version`, `gpu_name`, and `minimum_memory_mib`. The probe requests the
  host-discovered UUID through CDI and requires matching inventory inside the container.
  The pinned GPU image and its H100 verification are still pending.
- Removes SSH authorized keys, build-host credentials and cloud-init state.

It writes no credential, token, key or secret. Register the result as the `SEMA_WORKER_EC2_AMI`
the launch profile pins. Record the AMI ID and the agent digest in the run packet.

GPU builds now accept `WORKER_GPU=l4|a10g|h100`. Supply the frozen Docker static archive as
`DOCKER_SOURCE`/`DOCKER_SHA256` along with the pinned NVIDIA driver/toolkit sources and runtime
profile. The installer does not substitute the distro's moving Docker package for the profile's
exact version. CDI regenerates before Docker at every boot. The physical GPU preflight verifies
the runtime version and actual device; none of these source changes proves an H100 AMI exists.
Catalog GPU profiles must include `gpu_profile_path` and `gpu_profile_sha256`; EC2 now verifies
the file and passes it to the prepared worker before enrollment.

Current EC2 user data uses self-enrollment (`--enroll-self --identity ec2`) over private HTTPS.
The historical relay recipe below remains available for operator-assisted qualification.

## Worker storage (ADR-153 scratch tier)

The launcher (`pkg/provider/ec2prov/storage.go`) never boots a worker on the AMI's default root
volume. Every launch maps the root device (`root_volume.device`, default `/dev/xvda`) to an
encrypted gp3 volume, deleted with the instance, sized from the revision's bytes by
`pkg/provider/scratch` (weights from the spec; image and startup cache estimated) with provisioned
throughput and IOPS: GPU 1,000 MiB/s and 16,000 IOPS from a 200 GiB floor, CPU 250 MiB/s and
3,000 IOPS from 40 GiB. The floor must be at least the AMI's snapshot size, or RunInstances
refuses the mapping; raise `scratch.min_gib` for a larger image. A profile whose instance type has
NVMe instance store declares it as `scratch.local_nvme_gib`; when it holds the revision, the boot
script formats and mounts it as the artifact root (striped with mdadm when there are several and
mdadm is installed) and the root volume holds only the OS and Docker. Docker's data root stays on
the root volume, where the pre-pulled layers are; they are read lazily from the snapshot unless
`root_volume.initialization_mibps` (100-300, billed) asks EBS to hydrate the volume.

## Network

The worker runs in a private subnet with no public address. It carries exactly the worker
security group (`SEMA_WORKER_EC2_SECURITY_GROUP`).

- **Inbound:** the ingress port from the gateways' security group only.
- **Outbound:** HTTPS to the control-plane API, the artifact store (an S3 gateway endpoint), and
  the `ssm`, `ssmmessages` and `ec2messages` interface endpoints. Nothing else.
- **Pulls:** the app image must be pullable through an allowed registry path or pre-baked into
  the image. Hosted private registry pulls remain open.

Instance metadata requires IMDSv2 with a hop limit of 1, which the launcher sets and the identity
verifier checks. The instance profile needs the EC2 instance identity role and
`AmazonSSMManagedInstanceCore`, and nothing that can read other workers' data.

## Enrollment relay

User data opens `/run/semaphore/relay/to-worker` and `/run/semaphore/relay/from-worker`
read-write and starts `prepared-worker --enroll-stdio --identity ec2`. The operator then runs:

```sh
SEMA_API_URL=... SEMA_APP_ADMIN_TOKEN=... SEMA_SSM_ACCESS_KEY=... SEMA_SSM_SECRET_KEY=... \
  sema-app worker-relay --allocation "$allocation" --ssm-instance "$instance"
```

Both relay payloads, the worker public key and the challenge, are non-secret by design.
Systems Manager may therefore retain them in command history.

## Runtime-only CPU image

For CPU placements with a separately downloaded release agent, use `runtime-only.sh` on a disposable AL2023 builder. Set `PROVISION_SCRIPT` to the absolute path of this directory's `provision.sh`. Supply a temporary binary and digest as above. Run after cloud-init completes, with no instance profile, customer images, data, keys or registry credentials. The script runs the CPU recipe and preflight, removes the temporary agent, records a runtime marker and clears machine-specific state. Capture the successful exit before stopping and imaging the builder. Keep the image private and encrypted.

A release can pin the verified AMI by environment in `CPU_RUNTIME_IMAGES`. The deployment updates only the EC2 aws-cpu placement. The controller requires an exact private account-owned image, checks the marker on boot, and downloads and verifies the release agent. Docker checks for the platform helper by digest and pulls it if missing. The agent always repeats runtime verification. Update the image for OS, runtime and helper changes. Remove the pin and release to return to stock bootstrap. Rolling back to a binary without prepared_runtime restores the stock CPU image and removes the optional field.
