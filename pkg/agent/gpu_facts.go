package agent

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GPU facts for the startup cache key and routing (ADR-153 agent item 4): compute capability
// and streaming-multiprocessor count beside name, UUID and driver. PyTorch Inductor keys its
// cache on sm_<major><minor>-<SM count>, so an H100 SXM (132 SMs) and an H100 PCIe (114 SMs)
// must never share a cache. nvidia-smi reports the compute capability (driver 510 and later);
// it does not report the SM count, so that comes from a table of exact product names. An
// unknown product reports 0, and the agent then keeps no startup cache for it: a miss, never
// a wrong load.

// smCounts maps nvidia-smi product names to (compute capability, SM count) for the data-center
// GPUs the fleet uses. Sources: NVIDIA product briefs and architecture whitepapers (Hopper
// H100 SXM5 132 SMs, PCIe 114, NVL 132; A100 108; A10G 80; A10 72; L4 58; L40/L40S 142; T4 40;
// B200 148).
var smCounts = map[string]struct {
	cap string
	sms int
}{
	"NVIDIA H100 80GB HBM3": {"9.0", 132},
	"NVIDIA H100 PCIe":      {"9.0", 114},
	"NVIDIA H100 NVL":       {"9.0", 132},
	"NVIDIA H200":           {"9.0", 132},
	"NVIDIA H200 NVL":       {"9.0", 132},
	"NVIDIA GH200 480GB":    {"9.0", 132},
	"NVIDIA A100-SXM4-80GB": {"8.0", 108},
	"NVIDIA A100-SXM4-40GB": {"8.0", 108},
	"NVIDIA A100 80GB PCIe": {"8.0", 108},
	"NVIDIA A100-PCIE-40GB": {"8.0", 108},
	"NVIDIA A10G":           {"8.6", 80},
	"NVIDIA A10":            {"8.6", 72},
	"NVIDIA L4":             {"8.9", 58},
	"NVIDIA L40":            {"8.9", 142},
	"NVIDIA L40S":           {"8.9", 142},
	"Tesla T4":              {"7.5", 40},
	"NVIDIA B200":           {"10.0", 148},
}

// SMCount is the SM count of a product with the given compute capability, or 0 when the
// product is not in the table or its capability disagrees with the table.
func SMCount(name, computeCap string) int {
	known, ok := smCounts[strings.TrimSpace(name)]
	if !ok || known.cap != computeCap {
		return 0
	}
	return known.sms
}

var computeCapValue = regexp.MustCompile(`^[0-9]{1,2}\.[0-9]{1,2}$`)

// ParseComputeCapQuery reads `nvidia-smi --query-gpu=uuid,compute_cap --format=csv,noheader`
// into compute capability per UUID. Lines it cannot read are skipped.
func ParseComputeCapQuery(out []byte) map[string]string {
	caps := map[string]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(out), []byte("\n")) {
		uuid, value, ok := strings.Cut(string(line), ",")
		uuid, value = strings.TrimSpace(uuid), strings.TrimSpace(value)
		if !ok || !gpuUUID.MatchString(uuid) || !computeCapValue.MatchString(value) {
			continue
		}
		caps[uuid] = value
		if len(caps) > MaxGPUs {
			return map[string]string{}
		}
	}
	return caps
}

// Compute capability does not change while the host runs, so it is read once per nvidia-smi
// path, with the same retry rule as the driver read.
var (
	capsMu     sync.Mutex
	capsSeen   = map[string]map[string]string{}
	capsMissed = map[string]time.Time{}
	// capsQuery runs the query; a test seam.
	capsQuery = func(ctx context.Context, nvidiaSMI string) ([]byte, error) {
		return commandOutput(ctx, nvidiaSMI, "--query-gpu=uuid,compute_cap", "--format=csv,noheader")
	}
)

func hostComputeCaps(ctx context.Context, nvidiaSMI string) map[string]string {
	capsMu.Lock()
	defer capsMu.Unlock()
	if v, ok := capsSeen[nvidiaSMI]; ok {
		return v
	}
	if retry, ok := capsMissed[nvidiaSMI]; ok && time.Now().Before(retry) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := capsQuery(ctx, nvidiaSMI)
	caps := map[string]string{}
	if err == nil {
		caps = ParseComputeCapQuery(out)
	}
	if len(caps) == 0 {
		capsMissed[nvidiaSMI] = time.Now().Add(driverRetryAfter)
		return nil
	}
	delete(capsMissed, nvidiaSMI)
	capsSeen[nvidiaSMI] = caps
	return caps
}

// withGPUFacts fills each reading's compute capability and SM count.
func withGPUFacts(readings []GPUReading, caps map[string]string) {
	for i := range readings {
		c := caps[readings[i].UUID]
		readings[i].ComputeCap = c
		readings[i].SMCount = SMCount(readings[i].Name, c)
	}
}

func commandOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}
