package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Plan 38 M2 fixtures. Output shapes follow nvidia-smi and nccl-tests; the exact text of a
// real 8-GPU host is captured in M6 and replaces these fixtures if it differs.

func fabricQuery(states ...string) string {
	var b strings.Builder
	b.WriteString("==============NVSMI LOG==============\n\nAttached GPUs                             : " + strconv.Itoa(len(states)) + "\n")
	for i, s := range states {
		state, status, _ := strings.Cut(s, "/")
		b.WriteString(fmt.Sprintf("GPU 00000000:%02x:00.0\n", 0x18+i))
		b.WriteString("    Product Name                          : NVIDIA H100 80GB HBM3\n")
		b.WriteString("    Fabric\n")
		b.WriteString("        State                             : " + state + "\n")
		b.WriteString("        Status                            : " + status + "\n")
		b.WriteString("        CliqueId                          : 0\n")
		b.WriteString("    Clocks Event Reasons\n")
		b.WriteString("        Idle                              : Active\n")
	}
	return b.String()
}

func TestFabricStateRequiresEveryGPURegistered(t *testing.T) {
	if err := requireFabricRegistered(fabricQuery("Completed/Success", "Completed/Success"), 2); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"fabric manager down": fabricQuery("Completed/Success", "In Progress/N/A"),
		"registration failed": fabricQuery("Completed/Failure", "Completed/Success"),
		"no NVSwitch fabric":  fabricQuery("N/A/N/A", "N/A/N/A"),
		"GPU missing":         fabricQuery("Completed/Success"),
		"no fabric section":   "GPU 00000000:18:00.0\n    Product Name : NVIDIA H100\n",
	} {
		if err := requireFabricRegistered(raw, 2); err == nil {
			t.Fatal(name, "accepted")
		}
	}
}

func topoMatrix(link string, n int) string {
	var b strings.Builder
	b.WriteString("\t")
	for i := 0; i < n; i++ {
		b.WriteString("GPU" + strconv.Itoa(i) + "\t")
	}
	b.WriteString("NIC0\tCPU Affinity\tNUMA Affinity\tGPU NUMA ID\n")
	for i := 0; i < n; i++ {
		b.WriteString("GPU" + strconv.Itoa(i))
		for j := 0; j < n; j++ {
			cell := link
			if i == j {
				cell = " X "
			}
			b.WriteString("\t" + cell)
		}
		b.WriteString("\tPXB\t0-55,112-167\t0\t\tN/A\n")
	}
	b.WriteString("NIC0\tPXB\tPXB\t X\n\nLegend:\n\n  X    = Self\n  SYS  = Connection traversing PCIe\n  NV#  = Connection traversing a bonded set of # NVLinks\n")
	return b.String()
}

func TestTopologyMatrixReadsEveryPair(t *testing.T) {
	m, err := readGPUMatrix(topoMatrix("NV18", 8), 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 8 || m[0][0] != "X" || m[3][5] != "NV18" {
		t.Fatal(m)
	}
	if err := requireNVLinkMesh(m); err != nil {
		t.Fatal(err)
	}
	pcie, err := readGPUMatrix(topoMatrix("SYS", 4), 4)
	if err != nil || requireNVLinkMesh(pcie) == nil {
		t.Fatal("a PCIe-only set passed as an NVLink mesh", err)
	}
	broken := strings.Replace(topoMatrix("NV18", 4), "GPU2\tNV18", "GPU2\tSYS", 1)
	if m, err := readGPUMatrix(broken, 4); err != nil || requireNVLinkMesh(m) == nil {
		t.Fatal("a missing NVLink pair passed", err)
	}
	if _, err := readGPUMatrix(topoMatrix("NV18", 4), 8); err == nil {
		t.Fatal("a matrix smaller than the set was accepted")
	}
}

func TestPeerAccessRequiresEveryPairOK(t *testing.T) {
	m, err := readGPUMatrix(topoMatrix("OK", 4), 4)
	if err != nil || requirePeerAccess(m) != nil {
		t.Fatal(m, err)
	}
	m, err = readGPUMatrix(topoMatrix("CNS", 4), 4)
	if err != nil || requirePeerAccess(m) == nil {
		t.Fatal("unsupported peer access accepted", err)
	}
}

const allReduceOutput = `# nThread 1 nGpus 8 minBytes 1073741824 maxBytes 1073741824 step: 1048576(bytes) warmup iters: 5 iters: 20 agg iters: 1 validation: 1 graph: 0
#
#                                                              out-of-place                       in-place
#       size         count      type   redop    root     time   algbw   busbw #wrong     time   algbw   busbw #wrong
#        (B)    (elements)                               (us)  (GB/s)  (GB/s)            (us)  (GB/s)  (GB/s)
  1073741824     268435456     float     sum      -1   4612.3  232.80  407.40      0   4598.1  233.52  408.66      0
# Out of bounds values : 0 OK
# Avg bus bandwidth    : 408.031
#
`

func TestAllReduceBandwidthFloor(t *testing.T) {
	bw, err := readAllReduceBusBW(allReduceOutput)
	if err != nil || bw < 408 || bw > 408.1 {
		t.Fatal(bw, err)
	}
	// NCCL prints default-level warnings on stdout; they are not results.
	warned := "host-1:123:123 [0] NCCL INFO NET/Plugin: Could not find: libnccl-net.so\nhost-1:123:140 [3] NCCL WARN some benign warning\n" + allReduceOutput
	if bw, err := readAllReduceBusBW(warned); err != nil || bw < 408 {
		t.Fatal("an NCCL log line refused a healthy set", bw, err)
	}
	for _, v := range []string{"NaN", "+Inf", "0"} {
		if _, err := readAllReduceBusBW(strings.Replace(allReduceOutput, "408.031", v, 1)); err == nil {
			t.Fatal("bandwidth", v, "accepted")
		}
	}
	if _, err := readAllReduceBusBW(strings.Replace(allReduceOutput, "0 OK", "3 FAILED", 1)); err == nil {
		t.Fatal("wrong results accepted")
	}
	if _, err := readAllReduceBusBW(strings.Replace(allReduceOutput, "# Avg bus bandwidth    : 408.031\n", "", 1)); err == nil {
		t.Fatal("missing bandwidth accepted")
	}
	if _, err := readAllReduceBusBW(strings.Replace(allReduceOutput, "      0   4598.1", "      2   4598.1", 1)); err == nil {
		t.Fatal("a row with wrong elements accepted")
	}
}

// Plan 38 M2: a multi-GPU host is refused unless its whole set can run a collective: fabric
// registered, NVLink on every pair, peer access, and an all-reduce over the pinned floor.
func TestHostPreflightRefusesASetThatCannotRunACollective(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("PROBE_LOG", filepath.Join(dir, "probes"))
	writeFakeGPUHost(t, dir, 8)
	p := setProfile(8)
	if _, _, err := verifyWorkerHostRuntime(t.Context(), p); err != nil {
		t.Fatal("a ready 8-GPU host was refused", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "collective"))
	if err != nil {
		t.Fatal("no collective probe ran", err)
	}
	for _, want := range []string{"--pull=never", "--network=none", "--shm-size=1g", p.CollectiveProbeImage, "-g 8"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("collective probe lacks %q: %s", want, raw)
		}
	}
	if strings.Count(string(raw), "GPU-") != 8 {
		t.Fatal("collective probe did not get the whole set", string(raw))
	}
	good := map[string]string{}
	for _, name := range []string{"fabric", "topo", "p2p", "allreduce"} {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		good[name] = string(b)
	}
	states := []string{"Completed/Success", "Completed/Success", "Completed/Success", "In Progress/N/A", "Completed/Success", "Completed/Success", "Completed/Success", "Completed/Success"}
	for _, fault := range []struct{ file, content, want string }{
		{"fabric", fabricQuery(states...), "fabric"},
		{"topo", strings.Replace(good["topo"], "GPU5\tNV18", "GPU5\tSYS", 1), "NVLink"},
		{"p2p", strings.Replace(good["p2p"], "GPU2\tOK", "GPU2\tCNS", 1), "peer access"},
		{"allreduce", strings.Replace(good["allreduce"], "408.031", "120.5", 1), "bandwidth"},
		{"allreduce", strings.Replace(good["allreduce"], "0 OK", "4 FAILED", 1), "verified"},
	} {
		writeHostFixture(t, dir, fault.file, fault.content)
		if _, _, err := verifyWorkerHostRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), fault.want) {
			t.Fatalf("%s fault: %v", fault.want, err)
		}
		writeHostFixture(t, dir, fault.file, good[fault.file])
	}
	// A PCIe host has no fabric or NVLink requirement; its collective floor still applies.
	pcie := setProfile(8)
	pcie.Interconnect = "pcie"
	writeHostFixture(t, dir, "fabric", fabricQuery("N/A/N/A", "N/A/N/A", "N/A/N/A", "N/A/N/A", "N/A/N/A", "N/A/N/A", "N/A/N/A", "N/A/N/A"))
	writeHostFixture(t, dir, "topo", topoMatrix("SYS", 8))
	writeHostFixture(t, dir, "p2p", topoMatrix("CNS", 8))
	if _, _, err := verifyWorkerHostRuntime(t.Context(), pcie); err != nil {
		t.Fatal("a PCIe host meeting its floor was refused", err)
	}
}

// A multi-GPU profile must say how its set is connected and pin the collective probe and floor;
// a one-GPU profile keeps the original contract.
func TestMultiGPUProfileMustPinItsSetReadiness(t *testing.T) {
	write := func(p *workerGPUProfile) string {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "profile.json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := readWorkerGPUProfile(write(setProfile(8))); err != nil {
		t.Fatal(err)
	}
	one := setProfile(1)
	one.Interconnect, one.CollectiveProbeImage, one.MinAllReduceBusGBps = "", "", 0
	if _, err := readWorkerGPUProfile(write(one)); err != nil {
		t.Fatal("one-GPU profile now needs set fields", err)
	}
	for name, change := range map[string]func(*workerGPUProfile){
		"no interconnect":      func(p *workerGPUProfile) { p.Interconnect = "" },
		"unknown interconnect": func(p *workerGPUProfile) { p.Interconnect = "infiniband" },
		"unpinned image":       func(p *workerGPUProfile) { p.CollectiveProbeImage = "nccl-tests:latest" },
		"no floor":             func(p *workerGPUProfile) { p.MinAllReduceBusGBps = 0 },
		"absurd floor":         func(p *workerGPUProfile) { p.MinAllReduceBusGBps = 1e6 },
	} {
		p := setProfile(8)
		change(p)
		if _, err := readWorkerGPUProfile(write(p)); err == nil {
			t.Fatal(name, "accepted")
		}
	}
}
