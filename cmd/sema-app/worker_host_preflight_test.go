package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostPreflightVerifiesAllEightDevicesAndRejectsContainerLeaks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "probes")
	t.Setenv("PROBE_LOG", log)
	commands := map[string]string{
		"docker": `case "$1" in
info) printf '%s\n' '["name=userns"]';;
version) printf '%s\n' '28.3.0';;
run)
  device=''
  for arg in "$@"; do case "$arg" in device=GPU-*) device=${arg#device=};; esac; done
  if test -n "$device"; then
    printf '%s\n' "$device" >> "$PROBE_LOG"
    printf '%s, NVIDIA H100 80GB HBM3, 81559, 575.57.08\n' "$device"
    if test "${LEAK_GPU:-0}" = 1; then printf '%s\n' 'GPU-ffffffff-1234-1234-1234-123456789abc, NVIDIA H100 80GB HBM3, 81559, 575.57.08'; fi
  fi;;
*) exit 1;;
esac`,
		"nvidia-ctk": `printf '%s\n' 'NVIDIA Container Toolkit CLI version 1.18.0'`,
		"nvidia-smi": `for i in 0 1 2 3 4 5 6 7; do printf 'GPU-%08x-1234-1234-1234-123456789abc, NVIDIA H100 80GB HBM3, 81559, 575.57.08\n' "$i"; done`,
	}
	for name, script := range commands {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := &workerGPUProfile{GPUType: "H100", DockerVersion: "28.3.0", DriverVersion: "575.57.08", ToolkitVersion: "1.18.0", GPUName: "NVIDIA H100 80GB HBM3", MinimumMemoryMiB: 80000, GPUCount: 8}
	devices, err := verifyWorkerHostRuntime(t.Context(), p)
	if err != nil || len(devices) != 8 {
		t.Fatal(devices, err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) != 8 {
		t.Fatal("not every device probed", lines)
	}
	for i, d := range devices {
		if lines[i] != d.UUID {
			t.Fatal("wrong isolated probe", lines, devices)
		}
	}
	if _, err := verifyWorkerRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "single-GPU worker") {
		t.Fatal("legacy path accepted host profile", err)
	}
	t.Setenv("LEAK_GPU", "1")
	if _, err := verifyWorkerHostRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "exact host GPU") {
		t.Fatal("extra container GPU accepted", err)
	}
}

func TestHostGPUInventoryRejectsMissingExtraDuplicateAndMalformedDevices(t *testing.T) {
	row := func(i int) string {
		return fmt.Sprintf("GPU-%08x-1234-1234-1234-123456789abc, NVIDIA H100 80GB HBM3, 81559, 575.57.08\n", i)
	}
	for _, raw := range []string{"", row(0), row(0) + row(0), row(0) + row(1) + row(2), "broken\n", strings.Repeat("x", (16<<10)+1)} {
		if _, err := readWorkerGPUs(raw, 2); err == nil {
			t.Fatal("invalid inventory accepted")
		}
	}
	if devices, err := readWorkerGPUs(row(0)+row(1), 2); err != nil || len(devices) != 2 {
		t.Fatal(devices, err)
	}
}

func TestPreflightSubprocessOutputIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if out, err := workerPreflightCommand(ctx, "/usr/bin/head", "-c", "70000", "/dev/zero"); err == nil || out != "" {
		t.Fatal("oversized subprocess output accepted", len(out), err)
	}
}
