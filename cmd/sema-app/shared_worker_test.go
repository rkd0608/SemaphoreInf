package main

import (
	"encoding/json"
	"errors"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedWorkerRegisteredOfflineDigestDoesNotEnroll(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.json")
	raw, _ := json.Marshal(sharedWorkerConfig{Host: "offline-host", HostEpoch: 1})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"shared-worker", "--config", path, "--print-config-digest"}); err != nil {
		t.Fatal("registered CLI command could not reach offline validation", err)
	}
}

func TestSharedLimitsAccountForArtifactsAndHelpers(t *testing.T) {
	a := appdir.HostAssignment{HostAssignmentRequest: appdir.HostAssignmentRequest{Resources: appdir.HostResources{CPUMilli: 4000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30}}}
	s := appspec.Spec{Artifacts: &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 3 << 30, SHA256: "sha256:" + strings.Repeat("a", 64)}}}}
	l, err := sharedContainerLimits(a, s)
	if err != nil {
		t.Fatal(err)
	}
	if l.CPUs != 3.75 || l.MemoryMB != 3840 || l.DiskMB != 7104 || l.PIDs != 4096 {
		t.Fatal("incorrect per-allocation budget", l)
	}
	s.GPU = appspec.GPU{Type: "H100", Count: 4}
	if l4, err := sharedContainerLimits(a, s); err != nil || l4.PIDs != 4*l.PIDs || l4.ShmMB != l.ShmMB {
		t.Fatal("a four-GPU allocation needs four ranks' processes within the same memory", l4, err)
	}
	s.GPU = appspec.GPU{}
	a.Resources.DiskBytes = 3 << 30
	if _, err := sharedContainerLimits(a, s); err == nil {
		t.Fatal("artifact-filled disk accepted")
	}
	a.Resources.DiskBytes = 10 << 30
	a.Resources.MemoryBytes = 256 << 20
	if _, err := sharedContainerLimits(a, s); err == nil {
		t.Fatal("management memory not reserved")
	}
}
func TestHostStatePrivateAtomicAndConfigBound(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0700)
	path := filepath.Join(root, "state.json")
	state := sharedWorkerState{ConfigSHA256: "sha256:" + strings.Repeat("a", 64)}
	if err := writeHostState(path, state); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0600 {
		t.Fatal("state is not private")
	}
	var read sharedWorkerState
	if err := privateJSON(path, &read); err != nil || read.ConfigSHA256 != state.ConfigSHA256 {
		t.Fatal(err, read)
	}
	os.Chmod(path, 0644)
	if privateJSON(path, &read) == nil {
		t.Fatal("public credential state accepted")
	}
	os.Chmod(path, 0600)
	link := filepath.Join(root, "link")
	os.Symlink(path, link)
	if privateJSON(link, &read) == nil {
		t.Fatal("symlink credential state accepted")
	}
}

func TestHostLaunchPolicyPinPrecedesProviderAssignedReference(t *testing.T) {
	cfg := sharedWorkerConfig{Host: "host-one", HostEpoch: 1, Profile: "physical-profile", BaselineToleranceMiB: 32}
	before := cfg.digest()
	cfg.Ref = "provider-assigned-after-create"
	if cfg.digest() != before {
		t.Fatal("provider-assigned reference made the launch policy impossible to freeze")
	}
	cfg.BaselineToleranceMiB++
	if cfg.digest() == before {
		t.Fatal("release policy not pinned")
	}
	cfg.BaselineToleranceMiB--
	cfg.HostEpoch++
	if cfg.digest() == before {
		t.Fatal("host incarnation not pinned")
	}
}

// Plan 38 M4: a CPU replica on a GPU host samples no device.
func TestSharedCPUReplicaSamplesNoGPU(t *testing.T) {
	if _, err := sampleSetGPUs(nil)(t.Context()); !errors.Is(err, appdir.ErrNoGPUs) {
		t.Fatal(err)
	}
}

// Review fix (Plan 38 M4): faults survive an agent restart, so cleanup still excuses a GPU seen
// faulting only as an Xid; a kept fault for a GPU outside the inventory is refused.
func TestSharedHostKeepsGPUFaultsAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	gpu := "GPU-00000001-1234-1234-1234-123456789abc"
	inventory := appdir.HostInventory{Devices: []string{"GPU-00000000-1234-1234-1234-123456789abc", gpu}}
	first := &sharedAllocationRuntime{inventory: inventory, faultsFile: filepath.Join(dir, "state.gpu-faults")}
	if err := first.loadFaults(); err != nil {
		t.Fatal("a missing faults file is no faults", err)
	}
	if err := first.recordFaults([]agent.DeviceFault{{UUID: gpu, Reason: "xid_79"}}); err != nil {
		t.Fatal(err)
	}
	again := &sharedAllocationRuntime{inventory: inventory, faultsFile: first.faultsFile}
	if err := again.loadFaults(); err != nil {
		t.Fatal(err)
	}
	if reason, ok := again.faulted.Load(gpu); !ok || reason != "xid_79" {
		t.Fatal("fault lost across restart", reason, ok)
	}
	other := &sharedAllocationRuntime{inventory: appdir.HostInventory{Devices: []string{"GPU-00000000-1234-1234-1234-123456789abc"}}, faultsFile: first.faultsFile}
	if err := other.loadFaults(); err == nil {
		t.Fatal("a fault for a GPU outside the inventory was kept")
	}
}

// Plan 38 M7: a GPU an operator returned to service is forgotten on disk before in memory, so a
// restart never brings the fault back; a failed write forgets nothing.
func TestSharedHostForgetsAClearedGPUDurably(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	a, b := "GPU-00000000-1234-1234-1234-123456789abc", "GPU-00000001-1234-1234-1234-123456789abc"
	inventory := appdir.HostInventory{Devices: []string{a, b}}
	r := &sharedAllocationRuntime{inventory: inventory, faultsFile: filepath.Join(dir, "state.gpu-faults")}
	if err := r.recordFaults([]agent.DeviceFault{{UUID: a, Reason: "lost"}, {UUID: b, Reason: "xid_79"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.forgetFaults([]string{b}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.faulted.Load(b); ok {
		t.Fatal("cleared GPU still excused")
	}
	restarted := &sharedAllocationRuntime{inventory: inventory, faultsFile: r.faultsFile}
	if err := restarted.loadFaults(); err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.faulted.Load(b); ok {
		t.Fatal("cleared GPU came back after a restart")
	}
	if reason, ok := restarted.faulted.Load(a); !ok || reason != "lost" {
		t.Fatal("the other fault was dropped", reason, ok)
	}
	broken := &sharedAllocationRuntime{inventory: inventory, faultsFile: filepath.Join(dir, "missing", "state.gpu-faults")}
	broken.faulted.Store(a, "lost")
	if err := broken.forgetFaults([]string{a}); err == nil {
		t.Fatal("forgot a fault it could not write")
	}
	if _, ok := broken.faulted.Load(a); !ok {
		t.Fatal("a failed write still forgot the fault")
	}
}
