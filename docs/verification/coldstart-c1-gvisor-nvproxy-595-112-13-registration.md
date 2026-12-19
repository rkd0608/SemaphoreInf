# Upstream proposal: register NVIDIA driver 595.112.13 in gVisor nvproxy

Status: **draft, ready for the user to submit. Not submitted or posted by Claude.** Prepared 2026-12-18 for ADR-148 ("Keep .13", user, 2026-12-18) and ADR-153 (customer snapshots under gVisor).

**Why:**
- Our fleet runs NVIDIA 595.112.13. It is the R595 build that fixes **CVE-2026-65152**, from NVIDIA security bulletin 5950 (2026-12-07, updated 2026-12-09): CVSS 8.8, kernel-mode driver, a local unprivileged attacker with GPU device access.
- gVisor's nvproxy registers only 595.112.07 in the R595 branch. That holds for `release-20261214.0` and for master on 2026-12-18. 595.112.07 is affected by the CVE.
- Until 595.112.13 is registered, we run runsc with `--nvproxy-driver-version=595.112.07`. gVisor documents that flag as not officially supported.
- Registering 595.112.13 on the 595.112.07 ABI makes the patched driver a supported nvproxy host for everyone.

## 1. The change

In `pkg/sentry/devices/nvproxy/version.go` (github.com/gvisor/gvisor, master), the 595 branch today ends with:

```go
_ = addDriverABI(595, 112, 07, "1a38ecd538a2da6232a7330184063af59e9fc946c908cca555bd07909848b9f0", "eea42e38a5fdc52ff0a4a6be6c43aab12d9eb898c9bb5f36be5fba514e9bc51d", v595_91_07)
```

The proposed change:

```go
v595_112_07 := addDriverABI(595, 112, 07, "1a38ecd538a2da6232a7330184063af59e9fc946c908cca555bd07909848b9f0", "eea42e38a5fdc52ff0a4a6be6c43aab12d9eb898c9bb5f36be5fba514e9bc51d", v595_91_07)
_ = addDriverABI(595, 112, 13, "786bdedcb2fee53dcac627cdbdee9a25fcac50c7ac7c660b2398334c25cc833f", "4e838b1796db0e453185bbf17f0d2a733b4753fef624a6cd1e75b67387d6be33", v595_112_07)
```

**Checksums.** These are the SHA-256 of the `.run` installers, read 2026-12-18 from NVIDIA's published `.sha256sum` files:

| File | SHA-256 | Source |
|---|---|---|
| `NVIDIA-Linux-x86_64-595.112.13.run` | `786bdedcb2fee53dcac627cdbdee9a25fcac50c7ac7c660b2398334c25cc833f` | `download.nvidia.com/XFree86/Linux-x86_64/595.112.13/…run.sha256sum` |
| `NVIDIA-Linux-aarch64-595.112.13.run` | `4e838b1796db0e453185bbf17f0d2a733b4753fef624a6cd1e75b67387d6be33` | `download.nvidia.com/XFree86/Linux-aarch64/595.112.13/…run.sha256sum` |

- **Cross-check:** NVIDIA's published `.sha256sum` values for 595.112.07 (`1a38ecd5…` x86_64, `eea42e38…` aarch64) equal the checksums gVisor already registers for 595.112.07. So the published files are the inputs gVisor uses.
- The x86_64 value also matches our own pin in `infra/worker-image-nebius/artifacts-r595.json`.
- gVisor's reviewers may still download both installers and hash them; the user's PR should invite that.

## 2. Evidence that the ABI is unchanged

`NVIDIA/open-gpu-kernel-modules`, comparing tag `595.112.07` (`d8257d95`) with `595.112.13` (`8c8e0a62`, 2026-11-23):
- **One commit, 17 files.** No file under `src/common/sdk/nvidia/inc` (the control, class and alloc parameter structs nvproxy mirrors) changes, and no UVM ioctl header changes. That is the test gVisor applied when it registered 570.211.01 on the 570.195.03 ABI (gvisor/gvisor#18329).

What did change:
- **Version stamps:** `README.md`, `kernel-open/Kbuild`, `version.mk`, `src/common/inc/nvBldVer.h`, `src/common/inc/nvUnixVersion.h`.
- **New permission checks**, which look like the CVE-2026-65152 fix: writes through read-only DMA mappings are refused, and so is read-only memory backing an event or a debugger-session buffer.
  - `src/nvidia/inc/kernel/rmapi/mapping_list.h`: `CliCheckDmaMappingAccess`.
  - `kernel_sm_debugger_session_ctrl.c`: `_nv83deCheckMemoryBacking` and a `Control_Prologue` override, with the generated `g_kernel_sm_debugger_session_nvoc.{c,h}` dispatch.
  - `subdevice_ctrl_event_kernel.c`: read-only and size checks.
  - `mem_desc.c`, `method_notification.c`, `kernel_channel.c`, `kernel_channel_gv100.c`, `kernel_graphics.c`, `g_mem_desc_nvoc.h`.
- These change which calls the driver accepts, not the layout or number of any ioctl, control or allocation that nvproxy proxies.

**To run before submitting** (gVisor's own tool, as in #18329):

```
run_differ --base 595.112.07 --next 595.112.13
```

- `tools/nvidia_driver_differ` in the gVisor tree parses the driver's SDK headers at two tags and compares record definitions, type aliases and constants.
- It needs the two driver tags of `open-gpu-kernel-modules`, which are public, and a gVisor checkout; Bazel builds the tool.
- Expected output: no differences. Paste the output into the PR. If it reports a difference, this proposal is wrong, and 595.112.13 needs its own ABI entry.
- gVisor's checksum check (`runsc nvproxy` driver verification) uses the two `.run` checksums above.

## 3. Tests the PR should claim (the user's PR, after our paid evaluation)

- `//pkg/sentry/devices/nvproxy:nvproxy_test` and `//pkg/sentry/devices/nvproxy/nvconf:nvconf_test` pass.
- On an H100 host with 595.112.13 and runsc using the 595.112.07 ABI (today's `--nvproxy-driver-version=595.112.07`):
  - CUDA driver init and copies, `nvidia-smi`, and a PyTorch run pass;
  - vLLM serving passes, plus `runsc checkpoint` / `runsc restore` with `--cuda-checkpoint-path`.
- That is our ADR-127 protocol under runsc (`sema-snapshot-spike --runtime runsc`), a paid-evaluation exit criterion in `coldstart-c1-snapshot-desk-study.md` §8a.
- Only claim these once the evaluation has run.

## 4. Draft commit message (gVisor's style, after #18329)

```
nvproxy: Register NVIDIA GPU driver version 595.112.13.

595.112.13 changes no ABI that nvproxy proxies, so it reuses the
595.112.07 ABI.

Between the 595.112.07 and 595.112.13 tags of
NVIDIA/open-gpu-kernel-modules, no file under
`src/common/sdk/nvidia/inc` or the UVM ioctl headers changes; the
changes add permission checks for read-only memory in RM (the fix for
CVE-2026-65152, NVIDIA security bulletin 5950). `tools/nvidia_driver_differ`
reports no differences:

<paste run_differ output>

Checksums are the SHA-256 of `NVIDIA-Linux-x86_64-595.112.13.run` and
`NVIDIA-Linux-aarch64-595.112.13.run` from download.nvidia.com.

Tested on <host> with nvproxy using 595.112.07 as the ABI: <tests>.

COMPATIBILITY:REGRESSION-APP: 595.112.13 is the R595 build that fixes
CVE-2026-65152; hosts that apply the fix cannot run GPU workloads under
runsc --nvproxy without this, except by forcing the 595.112.07 ABI.

Signed-off-by: <the submitter>
```

## 5. For the user, before submitting

- **It goes out under your name.** gVisor takes pull requests on github.com/gvisor/gvisor and requires the Google CLA. The submitter signs off.
- **Disclosure.** The commit message names a public CVE and bulletin only, so nothing in it is new security information. It names no Semafore systems.
- **Once merged:** pick a gVisor release that contains it, update `artifacts-snapshot.json` (the gVisor entry) and `provision-snapshot.sh`'s release check, and drop the forced ABI from `snapshot.NvproxyPolicy`. A restore then runs on the 595.112.13 ABI. That is a different ABI from snapshots taken with the forced 595.112.07 ABI, so those snapshots miss with `nvproxy_abi_mismatch` and are retaken.
