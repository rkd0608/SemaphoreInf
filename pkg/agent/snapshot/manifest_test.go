package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnabledFromEnv(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "TRUE": true, "": false, "0": false, "yes": false} {
		t.Setenv(FlagEnv, v)
		if got := EnabledFromEnv(); got != want {
			t.Errorf("%s=%q: enabled=%v, want %v", FlagEnv, v, got, want)
		}
	}
}

func TestIdentityValidate(t *testing.T) {
	good := testIdentity()
	if err := good.Validate(); err != nil {
		t.Fatalf("valid identity refused: %v", err)
	}
	cases := map[string]func(*Identity){
		"org with slash":     func(i *Identity) { i.Org = "a/b" },
		"empty app":          func(i *Identity) { i.App = "" },
		"tag not digest":     func(i *Identity) { i.ImageDigest = "vllm:latest" },
		"short config":       func(i *Identity) { i.RevisionConfigDigest = "sha256:abc" },
		"revision traversal": func(i *Identity) { i.Revision = "../r1" },
	}
	for name, mutate := range cases {
		id := testIdentity()
		mutate(&id)
		if err := id.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestKeyIgnoresUUIDButPinsEverythingElse(t *testing.T) {
	base, err := Key(testIdentity(), h100Facts(), GPUModePlugin)
	if err != nil {
		t.Fatal(err)
	}
	other := h100Facts()
	other.GPUs[0].UUID = "GPU-99999999-2222-3333-4444-555555555555"
	if k, _ := Key(testIdentity(), other, GPUModePlugin); k != base {
		t.Error("a different device of the same model changed the key")
	}
	changes := map[string]func(*Identity, *HostFacts){
		"driver":  func(_ *Identity, h *HostFacts) { h.Driver = "595.112.14" },
		"cuda":    func(_ *Identity, h *HostFacts) { h.CUDA = "13.3" },
		"model":   func(_ *Identity, h *HostFacts) { h.GPUs[0].Name = "NVIDIA H100 PCIe" },
		"cc":      func(_ *Identity, h *HostFacts) { h.GPUs[0].ComputeCap = "8.9" },
		"sm":      func(_ *Identity, h *HostFacts) { h.GPUs[0].SMCount = 114 },
		"count":   func(_ *Identity, h *HostFacts) { h.GPUs = append(h.GPUs, h.GPUs[0]) },
		"org":     func(i *Identity, _ *HostFacts) { i.Org = "other" },
		"secrets": func(i *Identity, _ *HostFacts) { i.SecretVersion = "v2" },
		"image":   func(i *Identity, _ *HostFacts) { i.ImageDigest = "sha256:" + strings.Repeat("c", 64) },
	}
	for name, mutate := range changes {
		id, h := testIdentity(), h100Facts()
		mutate(&id, &h)
		k, err := Key(id, h, GPUModePlugin)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if k == base {
			t.Errorf("changing %s kept the key", name)
		}
	}
	if _, err := Key(testIdentity(), HostFacts{Driver: "x", CUDA: "y"}, GPUModePlugin); err == nil {
		t.Error("key without GPUs accepted")
	}
	if _, err := Key(testIdentity(), h100Facts(), "fast"); err == nil {
		t.Error("key with an unknown GPU mode accepted")
	}
	plugin, _ := Key(testIdentity(), h100Facts(), GPUModePlugin)
	if manual, _ := Key(testIdentity(), h100Facts(), GPUModeManual); manual == plugin {
		t.Error("plugin and manual snapshots share a key")
	}
	if _, err := Key(testIdentity(), HostFacts{GPUs: h100Facts().GPUs}, GPUModePlugin); err == nil {
		t.Error("key without driver accepted")
	}
}

func TestCompatible(t *testing.T) {
	m := Manifest{Schema: ManifestSchema, Identity: testIdentity(), Host: h100Facts(), GPUMode: GPUModePlugin}
	if r := m.Compatible(testIdentity(), h100Facts(), GPUModePlugin); r != "" {
		t.Fatalf("matching host refused: %s", r)
	}
	cases := []struct {
		name   string
		mutate func(*Manifest, *Identity, *HostFacts)
		want   string
	}{
		{"schema", func(m *Manifest, _ *Identity, _ *HostFacts) { m.Schema = 99 }, ReasonSchema},
		{"revision", func(_ *Manifest, i *Identity, _ *HostFacts) { i.Revision = "r2" }, ReasonIdentity},
		{"count", func(_ *Manifest, _ *Identity, h *HostFacts) { h.GPUs = nil }, ReasonGPUCount},
		{"model", func(_ *Manifest, _ *Identity, h *HostFacts) { h.GPUs[0].Name = "NVIDIA H200" }, ReasonGPUModel},
		{"cc", func(_ *Manifest, _ *Identity, h *HostFacts) { h.GPUs[0].ComputeCap = "10.0" }, ReasonComputeCap},
		{"sm", func(_ *Manifest, _ *Identity, h *HostFacts) { h.GPUs[0].SMCount = 114 }, ReasonSMCount},
		{"unknown sm", func(_ *Manifest, _ *Identity, h *HostFacts) { h.GPUs[0].SMCount = 0 }, ReasonUnknownGPUFields},
		{"unknown cc", func(m *Manifest, _ *Identity, _ *HostFacts) { m.Host.GPUs[0].ComputeCap = "" }, ReasonUnknownGPUFields},
		{"driver", func(_ *Manifest, _ *Identity, h *HostFacts) { h.Driver = "575.57.08" }, ReasonDriver},
		{"cuda", func(_ *Manifest, _ *Identity, h *HostFacts) { h.CUDA = "12.9" }, ReasonCUDA},
		{"criu", func(_ *Manifest, _ *Identity, h *HostFacts) { h.CRIU = "4.2" }, ReasonTool},
		{"gpu mode", func(m *Manifest, _ *Identity, _ *HostFacts) { m.GPUMode = GPUModeManual }, ReasonGPUMode},
	}
	for _, c := range cases {
		mm := Manifest{Schema: ManifestSchema, Identity: testIdentity(), Host: h100Facts(), GPUMode: GPUModePlugin}
		id, h := testIdentity(), h100Facts()
		c.mutate(&mm, &id, &h)
		if got := mm.Compatible(id, h, GPUModePlugin); got != c.want {
			t.Errorf("%s: reason %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStoreCommitGetCheck(t *testing.T) {
	s := Store{Root: t.TempDir()}
	staging, err := s.Stage()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(staging, "criu"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "criu", "pages-1.img"), []byte("pages"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, diffFile), []byte("diff!"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, _ := Key(testIdentity(), h100Facts(), GPUModePlugin)
	m, err := s.Commit(staging, Manifest{Key: key, Identity: testIdentity(), Host: h100Facts()})
	if err != nil {
		t.Fatal(err)
	}
	if m.TotalBytes != 10 || len(m.Files) != 2 || m.Files[0].Path != "criu/pages-1.img" {
		t.Fatalf("manifest files %+v total %d", m.Files, m.TotalBytes)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Error("staging directory still exists after commit")
	}
	got, err := s.Get(key)
	if err != nil || got.Key != key || got.Schema != ManifestSchema {
		t.Fatalf("get: %+v %v", got, err)
	}
	if err := s.Check(got, true); err != nil {
		t.Fatalf("check: %v", err)
	}
	dir, _ := s.Dir(key)
	if err := os.WriteFile(filepath.Join(dir, diffFile), []byte("DIFF!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(got, false); err != nil {
		t.Errorf("same-size tamper must pass the size-only check: %v", err)
	}
	if err := s.Check(got, true); err == nil {
		t.Error("hash check missed a tampered file")
	}
	if err := os.WriteFile(filepath.Join(dir, diffFile), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(got, false); err == nil {
		t.Error("size check missed a truncated file")
	}
	if err := s.Delete(key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(key); err != ErrNotFound {
		t.Errorf("get after delete: %v", err)
	}
}

func TestStoreRefusesUnsafeInput(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if _, err := s.Dir("../etc"); err == nil {
		t.Error("bad key accepted")
	}
	key, _ := Key(testIdentity(), h100Facts(), GPUModePlugin)
	if _, err := s.Commit(t.TempDir(), Manifest{Key: key}); err == nil {
		t.Error("commit from outside the store accepted")
	}
	m := Manifest{Key: key, Files: []FileEntry{{Path: "../../etc/passwd", Size: 1}}}
	if err := s.Check(m, false); err == nil {
		t.Error("escaping manifest path accepted")
	}
	staging, _ := s.Stage()
	if err := os.Symlink("/etc/passwd", filepath.Join(staging, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(staging, Manifest{Key: key}); err == nil {
		t.Error("symlink in snapshot accepted")
	}
	if _, err := (Store{}).Stage(); err == nil {
		t.Error("store without root accepted")
	}
}
