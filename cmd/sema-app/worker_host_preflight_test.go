package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestHostPreflightVerifiesAllEightDevicesAndRejectsContainerLeaks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "probes")
	t.Setenv("PROBE_LOG", log)
	writeFakeGPUHost(t, dir, 8)
	p := setProfile(8)
	devices, topology, err := verifyWorkerHostRuntime(t.Context(), p)
	if err != nil || len(devices) != 8 {
		t.Fatal(devices, err)
	}
	if topology == nil || topology.Interconnect != "nvswitch" || len(topology.Links) != 8 || topology.Links[2][6] != "NV18" || topology.AllReduceBusGBps != 408.031 {
		t.Fatal("measured topology not returned", topology)
	}
	for i, d := range devices {
		if topology.Order[i] != d.UUID {
			t.Fatal("topology order is not the device index order", topology.Order)
		}
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) != 9 {
		t.Fatal("not every device and the whole set probed", lines)
	}
	uuids := make([]string, 0, len(devices))
	for i, d := range devices {
		if lines[i] != d.UUID {
			t.Fatal("wrong isolated probe", lines, devices)
		}
		uuids = append(uuids, d.UUID)
	}
	if lines[8] != strings.Join(uuids, ",") {
		t.Fatal("the whole GPU set was not probed in one container", lines[8])
	}
	t.Setenv("LEAK_GPU", "1")
	if _, _, err := verifyWorkerHostRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "exact host GPU") {
		t.Fatal("extra container GPU accepted", err)
	}
}

// Plan 38 M1: a dedicated (prepared) worker serves the replica's whole GPU set. Its preflight
// attests every device alone and then the exact set together in one container, the way the
// replica receives it; an omitted count keeps the single-GPU contract.
func TestPreparedWorkerPreflightAttestsAMultiGPUSet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "probes")
	t.Setenv("PROBE_LOG", log)
	writeFakeGPUHost(t, dir, 4)
	p := setProfile(4)
	devices, err := verifyWorkerRuntime(t.Context(), p)
	if err != nil || len(devices) != 4 {
		t.Fatal(devices, err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Fields(string(raw)); len(lines) != 5 || strings.Count(lines[4], ",") != 3 {
		t.Fatal("set probe missing", lines)
	}
	t.Setenv("DROP_FROM_SET", "1")
	if _, err := verifyWorkerRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "whole GPU set") {
		t.Fatal("a set probe that lost devices was accepted", err)
	}
	t.Setenv("DROP_FROM_SET", "0")
	p.GPUCount = 0
	if _, err := verifyWorkerRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "inventory differs") {
		t.Fatal("an omitted count must keep the single-GPU contract on a 4-GPU host", err)
	}
}

// A dedicated worker serves one slot, and no spec asks for more than MaxGPUsPerReplica, so a
// larger profile would enroll a worker no app can ever be placed on.
func TestPreparedWorkerRefusesASetNoSpecCanUse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("PROBE_LOG", filepath.Join(dir, "probes"))
	writeFakeGPUHost(t, dir, appspec.MaxGPUsPerReplica+1)
	p := setProfile(appspec.MaxGPUsPerReplica + 1)
	if _, err := verifyWorkerRuntime(t.Context(), p); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatal("a dedicated worker larger than any replica was attested", err)
	}
}

// Each GPU adds a container run to the preflight, so its bound and the boot retry window grow
// with the set; one GPU keeps the qualified 45-second attempt and 2-minute window.
func TestPreflightBudgetGrowsWithTheGPUSet(t *testing.T) {
	if workerPreflightBudget(0) != 45*time.Second || workerPreflightBudget(1) != 45*time.Second {
		t.Fatal("single-GPU budget changed", workerPreflightBudget(1))
	}
	if workerRetryWindow(1) != 2*time.Minute {
		t.Fatal("single-GPU retry window changed", workerRetryWindow(1))
	}
	if b := workerPreflightBudget(16); b < 45*time.Second+15*10*time.Second {
		t.Fatal("sixteen-GPU preflight budget", b)
	}
	if w := workerRetryWindow(8); w < 2*workerPreflightBudget(8) {
		t.Fatal("retry window holds fewer than two eight-GPU attempts", w)
	}
}

// setProfile is a pinned NVSwitch H100 profile for a set of n GPUs.
func setProfile(n int) *workerGPUProfile {
	return &workerGPUProfile{GPUType: "H100", DockerVersion: "28.3.0", DriverVersion: "575.57.08", ToolkitVersion: "1.18.0", GPUName: "NVIDIA H100 80GB HBM3", MinimumMemoryMiB: 80000, GPUCount: n,
		Interconnect: "nvswitch", CollectiveProbeImage: "registry.example/nccl-tests@sha256:" + strings.Repeat("a", 64), MinAllReduceBusGBps: 300}
}

// writeFakeGPUHost puts docker, nvidia-ctk and nvidia-smi fakes for an n-GPU NVSwitch host on
// dir. Readiness output comes from files in dir (fabric, topo, p2p, allreduce), which a test may
// overwrite to inject a fault. Every device probe's set is appended to $PROBE_LOG; the
// collective probe's arguments go to dir/collective.
func writeFakeGPUHost(t *testing.T, dir string, gpus int) {
	t.Helper()
	states := make([]string, gpus)
	for i := range states {
		states[i] = "Completed/Success"
	}
	writeHostFixture(t, dir, "fabric", fabricQuery(states...))
	writeHostFixture(t, dir, "topo", topoMatrix("NV18", gpus))
	writeHostFixture(t, dir, "p2p", topoMatrix("OK", gpus))
	writeHostFixture(t, dir, "allreduce", allReduceOutput)
	commands := map[string]string{
		"docker": showFn + `case "$1" in
info) printf '%s\n' '["name=userns"]';;
version) printf '%s\n' '28.3.0';;
run)
  device=''
  collective=0
  for arg in "$@"; do
    arg=${arg#\"}; arg=${arg%\"}
    case "$arg" in device=GPU-*) device=${arg#device=};; all_reduce_perf) collective=1;; esac
  done
  if test "$collective" = 1; then
    printf '%s\n' "$*" > "` + dir + `/collective"
    show "` + dir + `/allreduce"
    exit 0
  fi
  if test -n "$device"; then
    printf '%s\n' "$device" >> "$PROBE_LOG"
    IFS=,; set -- $device; IFS=' '
    if test "${DROP_FROM_SET:-0}" = 1 && test $# -gt 1; then shift; fi
    for one in "$@"; do printf '%s, NVIDIA H100 80GB HBM3, 81559, 575.57.08\n' "$one"; done
    if test "${LEAK_GPU:-0}" = 1; then printf '%s\n' 'GPU-ffffffff-1234-1234-1234-123456789abc, NVIDIA H100 80GB HBM3, 81559, 575.57.08'; fi
  fi;;
*) exit 1;;
esac`,
		"nvidia-ctk": `printf '%s\n' 'NVIDIA Container Toolkit CLI version 1.18.0'`,
		"nvidia-smi": showFn + `case "$1 $2" in
"-q "*) show "` + dir + `/fabric";;
"topo -m") show "` + dir + `/topo";;
"topo -p2p") show "` + dir + `/p2p";;
*) ` + fmt.Sprintf(`i=0; while test $i -lt %d; do printf 'GPU-%%08x-1234-1234-1234-123456789abc, NVIDIA H100 80GB HBM3, 81559, 575.57.08\n' "$i"; i=$((i+1)); done`, gpus) + `;;
esac`,
	}
	for name, script := range commands {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

// showFn prints a file with shell builtins only: the tests' PATH holds just the fakes.
const showFn = `show() { while IFS= read -r line || test -n "$line"; do printf '%s\n' "$line"; done < "$1"; }
`

func writeHostFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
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
