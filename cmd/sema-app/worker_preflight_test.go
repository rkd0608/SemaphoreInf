package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerPreflightChecksRuntimeAndExactCDIDevice(t *testing.T) {
	const device = "GPU-12345678-1234-1234-1234-123456789abc"
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	profile := filepath.Join(dir, "gpu.json")
	if err := os.WriteFile(profile, []byte(`{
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
    *" --device=nvidia.com/gpu=` + device + ` "*)
      printf '%s\n' "${INSIDE_UUID:-` + device + `}, NVIDIA H100 80GB HBM3, 81559, 575.57.08" ;;
    *" --pull=never --network=none --init "*"/proc/self/uid_map"*)
      test "${FAILED_INIT:-0}" = 0 ;;
    *) exit 1 ;;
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

func TestPinnedGPUProfilesForL4AndA10G(t *testing.T) {
	for _, tc := range []struct{ file, name string }{
		{"../../infra/worker-ami/gpu/l4.json", "NVIDIA L4"},
		{"../../infra/worker-ami/gpu/a10g.json", "NVIDIA A10G"},
	} {
		p, err := readWorkerGPUProfile(tc.file)
		if err != nil || p == nil || p.GPUName != tc.name || p.MinimumMemoryMiB < 23000 ||
			p.DriverVersion == "" || p.ToolkitVersion == "" || p.DockerVersion == "" {
			t.Fatalf("%s: %+v %v", tc.file, p, err)
		}
	}
}
