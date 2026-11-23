# R6 replacement image and frozen rerun, 2026-11-22

Image build `r6img-20261122-202513-cf80` passed under approved plan
`0aaee96e243ec47612b3fbbeb452714921b58bf896e9945f9fd40f3343dbb85d`.
One cpu-d3/2vcpu-8gb VM in Nebius us-north1, one 30 GiB disk, temporary
SSH ingress only from 68.33.207.112/32, with the private key held in ssh-agent
memory. Four initial SSH observations timed out or refused before a later probe
succeeded. Boot logs show ssh.service starting after early connection probes.
This supports a normal boot readiness delay in this attempt. The first attempt's
remote cause remains unproved; its uncaught-timeout handler defect is corrected.

The exact replacement agent passed SHA256 verification and worker-preflight on
this VM. New image `computeimage-u02qjeaymmgdrgm0sn` (`sema-worker-88115d03-cf80`)
is READY, AMD64, image resource version 1, min_disk_size_bytes 32212254720.
Agent SHA256: `88115d03a7ca1eb17974cfb5cf88c8fc68599f4259bd257288b3a8aabb68c6c6`.
This qualifies the build/preflight path; the new image's actual prepared-worker
session path still requires R6. Source image was `computeimage-u02sbf72mcj47p2k7k`.

Build receipt: `dist/r6-session.XEf6El/r6img-20261122-202513-cf80/result.json`.
status pass, cleanup_errors [], cleanup_verified true; all-page run-owned instance,
disk and security-group listings empty. The SSH agent was terminated. Only the
successful output image is intentionally retained. Boot log and preflight output
are alongside the receipt. No R6 staging infrastructure has been created yet.

The new pack's artifact manifest was refreshed after recompilation and every file
hash was verified. New inputs `dist/r6-session.XEf6El/nebius-r6e.json` name the new
image and request 30 GiB; old r6d inputs/plan/results and r6c pack remain intact.
Fresh read-only freeze used AWS_PROFILE=w0-console and the previous compact R6
capacity (8 Standard vCPUs, t2.small hosts/workers, two gateways and two peak AWS
workers), the existing pilot identity and current Nebius references.

Frozen R6 run: `s5-20261122-2030-94ab`.
Packet: `dist/r6-session.XEf6El/plan-r6e.json`.
SHA256: `4794de03db2355ecf86f0d34c72327555d2d6513cf90a34aa507af7fbc007839`.
Offline staging-suite validation passes for mc-01-cheapest, mc-02-fallback,
mc-03-confined, mc-04-caps-cooldown, mc-05-artifact-identity and mc-06-pools.

Launch from the native Codex terminal using
`bash /Users/rakshitdwivedi/SemaphoreInf/dist/r6-session.XEf6El/run-r6e.sh`.
The launcher requires this exact plan digest and an unused work directory, loads
existing Auth0 runtime credentials through the project's environment/Keychain
wrapper, and keeps stdin a TTY while teeing live output to
`dist/r6-session.XEf6El/run-r6e-live.log`. It uses the owning native session ID.
The native app tools can open/read that terminal, but do not expose command input;
the user must paste this one command there. No fallback background R6 launch.
