package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWorkerPreflightChecksRuntimeAndExactGPUSDevice(t *testing.T) {
	const device = "GPU-12345678-1234-1234-1234-123456789abc"
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	profile := filepath.Join(dir, "gpu.json")
	if err := os.WriteFile(profile, []byte(`{
	  "gpu_type":"H100",
	  "docker_version":"28.3.0",
	  "driver_version":"575.57.08",
	  "toolkit_version":"1.18.0",
	  "gpu_name":"NVIDIA H100 80GB HBM3",
	  "minimum_memory_mib":80000
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmds := map[string]string{
		"docker": `case "$1" in
info) printf '%s\n' "[\"name=${REMAP:-userns}\"]" ;;
version) printf '%s\n' '28.3.0' ;;
run)
  case " $* " in
    *" --gpus device=` + device + ` "*)
      test "${FAILED_GPU:-0}" = 0 || exit 1
      printf '%s\n' "${INSIDE_UUID:-` + device + `}, NVIDIA H100 80GB HBM3, 81559, 575.57.08" ;;
    *" --pull=never --network=none --init "*"/proc/self/uid_map"*)
      test "${FAILED_INIT:-0}" = 0 ;;
    *) echo "unexpected docker args: $*" >&2; exit 1 ;;
  esac ;;
*) exit 1 ;;
esac`,
		"nvidia-smi": `printf '%s\n' '` + device + `, NVIDIA H100 80GB HBM3, 81559, 575.57.08'`,
		"nvidia-ctk": `printf 'NVIDIA Container Toolkit CLI version %s\n' "${TOOLKIT:-1.18.0}"`,
	}
	for name, script := range cmds {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name, env, value, errorText string
		gpu                         bool
	}{
		{name: "CPU"},
		{name: "GPU", gpu: true},
		{name: "daemon without user namespaces", env: "REMAP", value: "seccomp", errorText: "remapping is required"},
		{name: "unusable container init", env: "FAILED_INIT", value: "1", errorText: "init or effective UID"},
		{name: "toolkit drift", env: "TOOLKIT", value: "1.18.1", gpu: true, errorText: "toolkit version"},
		{name: "different container GPU", env: "INSIDE_UUID", value: "GPU-00000000-1234-1234-1234-123456789abc", gpu: true, errorText: "exact host GPU"},
		{name: "GPU device probe failure", env: "FAILED_GPU", value: "1", gpu: true, errorText: "GPU device probe"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(tc.env, tc.value)
			}
			args := []string{"worker-preflight"}
			if tc.gpu {
				args = append(args, "--gpu-profile", profile)
			}
			err := run(args)
			if tc.errorText == "" && err != nil || tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText)) {
				t.Fatalf("preflight error %v, want %q", err, tc.errorText)
			}
		})
	}
}

func TestPinnedGPUProfilesForL4A10GAndL40S(t *testing.T) {
	for _, tc := range []struct {
		file, name string
		minimum    int
	}{
		{"../../infra/worker-ami/gpu/l4.json", "NVIDIA L4", 23000},
		{"../../infra/worker-ami/gpu/a10g.json", "NVIDIA A10G", 23000},
		// The R7 freeze candidate: the same pinned driver and toolkit as the baked AMI; the
		// approved L40S bake's real-device preflight verifies the exact name and memory.
		{"../../infra/worker-ami/gpu/l40s.json", "NVIDIA L40S", 46000},
	} {
		p, err := readWorkerGPUProfile(tc.file)
		if err != nil || p == nil || p.GPUName != tc.name || p.MinimumMemoryMiB < tc.minimum ||
			p.GPUType == "" || p.DriverVersion == "" || p.ToolkitVersion == "" || p.DockerVersion == "" {
			t.Fatalf("%s: %+v %v", tc.file, p, err)
		}
	}
}

// The bake's two NVIDIA artifacts are pinned by digest and match the profiles' versions, so a
// driver or toolkit change is always a new profile and a new image (ADR-113).
func TestGPUArtifactPinsMatchTheProfiles(t *testing.T) {
	raw, err := os.ReadFile("../../infra/worker-ami/gpu/artifacts.json")
	if err != nil {
		t.Fatal(err)
	}
	var pins map[string]struct {
		File, URL, SHA256 string
		Size              int64
	}
	if err := json.Unmarshal(raw, &pins); err != nil {
		t.Fatal(err)
	}
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, kind := range []string{"driver", "toolkit"} {
		p := pins[kind]
		if !digest.MatchString(p.SHA256) || p.Size <= 0 || !strings.HasPrefix(p.URL, "https://") || !strings.HasSuffix(p.URL, "/"+p.File) {
			t.Fatalf("%s pin %+v", kind, p)
		}
	}
	for _, file := range []string{"../../infra/worker-ami/gpu/l4.json", "../../infra/worker-ami/gpu/a10g.json"} {
		profile, err := readWorkerGPUProfile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(pins["driver"].File, "-"+profile.DriverVersion+".run") ||
			!strings.Contains(pins["toolkit"].File, "_"+profile.ToolkitVersion+"_rpm_x86_64") {
			t.Fatalf("%s versions do not match the pinned artifacts", file)
		}
	}
}
