package main

import (
	"encoding/json"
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
