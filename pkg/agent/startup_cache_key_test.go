package agent

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func cacheSpec(t *testing.T, gpus int, env ...string) appspec.Spec {
	t.Helper()
	spec := appspec.Spec{
		Name: "voice", Image: "registry.example/voice@sha256:" + strings.Repeat("a", 64),
		Command: []string{"python", "serve.py"}, Port: 8000, Path: "/v1", Protocol: "websocket",
		Health:             appspec.Health{Path: "/ready", StartupTimeoutS: 900},
		SessionsPerReplica: 1, Session: appspec.Session{IdleTimeoutS: 60, MaxDurationS: 600},
		Recycle: "reuse", Scaling: appspec.Scaling{MaxReplicas: 1}, Env: env,
		Startup: &appspec.Startup{Cache: &appspec.StartupCache{}},
	}
	if gpus > 0 {
		spec.GPU = appspec.GPU{Type: "H100", Count: gpus}
	}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	return spec
}

func h100(i int) GPUReading {
	return GPUReading{Name: "NVIDIA H100 80GB HBM3", UUID: "GPU-0000000" + string(rune('0'+i)) + "-1234-1234-1234-123456789abc",
		ComputeCap: "9.0", SMCount: 132, DriverVersion: "595.45.04"}
}

func TestStartupCacheKeyChangesWithEveryInput(t *testing.T) {
	base, err := StartupCacheKeyFor(cacheSpec(t, 1), []GPUReading{h100(0)})
	if err != nil {
		t.Fatal(err)
	}
	key, err := base.Key()
	if err != nil || len(key) != 64 {
		t.Fatalf("key %q %v", key, err)
	}
	mutations := map[string]func(*StartupCacheKeyInput){
		"image":   func(in *StartupCacheKeyInput) { in.ImageDigest = "sha256:" + strings.Repeat("b", 64) },
		"config":  func(in *StartupCacheKeyInput) { in.RevisionConfigHash = strings.Repeat("c", 64) },
		"weights": func(in *StartupCacheKeyInput) { in.WeightsArtifactID = strings.Repeat("d", 64) },
		"name":    func(in *StartupCacheKeyInput) { in.GPUName = "NVIDIA H100 PCIe" },
		"cap":     func(in *StartupCacheKeyInput) { in.ComputeCap = "9.1" },
		"sms":     func(in *StartupCacheKeyInput) { in.SMCount = 114 },
		"gpus":    func(in *StartupCacheKeyInput) { in.GPUsPerReplica = 2 },
		"driver":  func(in *StartupCacheKeyInput) { in.DriverVersion = "575.57.08" },
		"arch":    func(in *StartupCacheKeyInput) { in.CPUArch = "arm64x" },
		"cpu":     func(in *StartupCacheKeyInput) { in.CPUModel = "AMD EPYC 9654 96-Core Processor" },
	}
	seen := map[string]string{key: "base"}
	for name, mutate := range mutations {
		in := base
		mutate(&in)
		k, err := in.Key()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if other, dup := seen[k]; dup {
			t.Fatalf("%s collides with %s", name, other)
		}
		seen[k] = name
	}
	again, _ := base.Key()
	if again != key {
		t.Fatal("key is not stable")
	}
}

func TestStartupCacheKeyRefusesUnknownGPUFacts(t *testing.T) {
	spec := cacheSpec(t, 2)
	unknown := h100(1)
	unknown.SMCount = 0
	mixed := h100(1)
	mixed.Name, mixed.SMCount = "NVIDIA H100 PCIe", 114
	noDriver := h100(1)
	noDriver.DriverVersion = ""
	for name, set := range map[string][]GPUReading{
		"unknown sms": {h100(0), unknown},
		"mixed sku":   {h100(0), mixed},
		"no driver":   {h100(0), noDriver},
		"short set":   {h100(0)},
	} {
		if _, err := StartupCacheKeyFor(spec, set); !errors.Is(err, ErrStartupCacheUnkeyed) {
			t.Errorf("%s: got %v, want unkeyed", name, err)
		}
	}
	if in, err := StartupCacheKeyFor(spec, []GPUReading{h100(0), h100(1)}); err != nil || in.GPUsPerReplica != 2 {
		t.Fatalf("two H100s: %+v %v", in, err)
	}
}

func TestStartupCacheKeyCPUAndWeights(t *testing.T) {
	spec := cacheSpec(t, 0)
	in, err := StartupCacheKeyFor(spec, nil)
	if err != nil || in.GPUName != "" || in.WeightsArtifactID != "" {
		t.Fatalf("cpu key %+v %v", in, err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "w.bin", Size: 1, SHA256: "sha256:" + strings.Repeat("e", 64)},
	}}
	in, err = StartupCacheKeyFor(spec, nil)
	if err != nil || len(in.WeightsArtifactID) != 64 {
		t.Fatalf("weights id %+v %v", in, err)
	}
	bad := in
	bad.GPUName = "NVIDIA L4"
	if _, err := bad.Key(); err == nil {
		t.Fatal("a CPU key with GPU facts must be refused")
	}
}

func TestStartupCacheEnvDefaultsOnlyWhatSpecLeaves(t *testing.T) {
	spec := cacheSpec(t, 1, "TRITON_CACHE_DIR=/own/triton", "OTHER=1")
	env := StartupCacheEnv(spec)
	want := []string{
		"SEMAPHORE_CACHE_DIR=/semaphore/cache", "XDG_CACHE_HOME=/semaphore/cache/xdg",
		"TORCHINDUCTOR_CACHE_DIR=/semaphore/cache/torchinductor", "VLLM_CACHE_ROOT=/semaphore/cache/vllm",
		"FLASHINFER_WORKSPACE_BASE=/semaphore/cache/flashinfer", "CUDA_CACHE_PATH=/semaphore/cache/cuda",
	}
	if !slices.Equal(env, want) {
		t.Fatalf("env %v", env)
	}
	spec.Startup.Cache.NoDefaultEnv = true
	if StartupCacheEnv(spec) != nil {
		t.Fatal("opt-out must set nothing")
	}
	spec.Startup = nil
	if StartupCacheEnv(spec) != nil {
		t.Fatal("no cache, no env")
	}
}

func TestStartupCacheKeyCarriesTheHostCPU(t *testing.T) {
	in, err := StartupCacheKeyFor(cacheSpec(t, 1), []GPUReading{h100(0)})
	if err != nil || in.CPUArch == "" || in.CPUModel != hostCPUModel() {
		t.Fatalf("%+v %v", in, err)
	}
	info := filepath.Join(t.TempDir(), "cpuinfo")
	if err := os.WriteFile(info, []byte("processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Xeon(R)  Platinum 8480+\x01\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cpuModelFrom(info); got != "Intel(R) Xeon(R) Platinum 8480+" {
		t.Fatalf("model %q", got)
	}
	bad := in
	bad.CPUModel = "two  spaces"
	if _, err := bad.Key(); err == nil {
		t.Fatal("an uncleaned CPU model was keyed")
	}
	bad = in
	bad.CPUArch = ""
	if _, err := bad.Key(); err == nil {
		t.Fatal("a key without the CPU architecture")
	}
}
