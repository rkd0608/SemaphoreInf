# ADR-086 Shared worker runtime preflight

Accepted 2026-11-16 for the first PROV-05 build. Keep package installation,
provider identity, and delivery in the machine provider. The builder and
boot script verify the trusted agent digest before executing it.

`sema-app worker-preflight` uses the pinned platform helper to verify the
Docker daemon and the effective root mapping inside a running container.
It requests an init process and verifies the shell is below it. The helper
uses no network or mounts and must already be present. The EC2 builder runs
the command after installation. A prepared worker started with
`--require-userns-remap` repeats the CPU probe before enrollment.

A GPU image can pass `--gpu-profile` to verify the exact Docker server,
NVIDIA driver and toolkit versions, one device of the declared model with
the required memory, and the same UUID and inventory when opened through
Docker CDI. The device UUID comes from trusted host inspection after the
VM is assigned. Native CDI uses the qualified UUID from the installed
specification. The planned image must provide that alias.
[Docker CDI](https://docs.docker.com/reference/cli/docker/container/run/#cdi-devices) ·
[NVIDIA CDI](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/cdi-support.html)

The GPU profile defines a verification contract for an image that already
has the pinned stack. The GPU image build, GPU worker admission, and H100
hardware verification remain in PROV-05 and CORE-02b/c.
