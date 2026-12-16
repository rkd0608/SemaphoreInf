package main

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/agent"
)

// CORE-02c: app container limits are sized from the Docker host and the worker's slots, after
// a reserve for the agent, unless the operator sets them; nothing exceeds the host.
func TestResolveSlotLimits(t *testing.T) {
	const gib = int64(1) << 30
	got, err := resolveSlotLimits(slotLimitFlags{}, 10, 8*gib, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := (agent.ContainerLimits{CPUs: 4.87, MemoryMB: 3840, PIDs: 4096, ShmMB: 960, ScratchMB: 1024}); got != want {
		t.Fatalf("derived limits %+v, want %+v", got, want)
	}
	// A dedicated worker has one slot: nearly the whole host, shared memory capped at 16 GiB.
	if one, err := resolveSlotLimits(slotLimitFlags{}, 192, 2048*gib, 1, 1); err != nil || one.ShmMB != 16384 || one.CPUs != 191.75 {
		t.Fatalf("dedicated worker limits %+v %v", one, err)
	}
	set := slotLimitFlags{cpus: 1.5, memoryMB: 2048, pids: 512, shmMB: 256, scratchMB: 128}
	if got, err := resolveSlotLimits(set, 10, 8*gib, 2, 0); err != nil || got != (agent.ContainerLimits{CPUs: 1.5, MemoryMB: 2048, PIDs: 512, ShmMB: 256, ScratchMB: 128}) {
		t.Fatalf("operator limits %+v %v", got, err)
	}
	for name, tc := range map[string]struct {
		flags slotLimitFlags
		ncpu  int
		mem   int64
		slots int
	}{
		"negative cpus":     {slotLimitFlags{cpus: -1}, 10, 8 * gib, 1},
		"negative memory":   {slotLimitFlags{memoryMB: -1}, 10, 8 * gib, 1},
		"negative pids":     {slotLimitFlags{pids: -1}, 10, 8 * gib, 1},
		"cpus over host":    {slotLimitFlags{cpus: 11}, 10, 8 * gib, 1},
		"memory over host":  {slotLimitFlags{memoryMB: 9000}, 10, 8 * gib, 1},
		"shm over memory":   {slotLimitFlags{memoryMB: 1024, shmMB: 2048}, 10, 8 * gib, 1},
		"host too small":    {slotLimitFlags{}, 1, 256 << 20, 4},
		"no slots":          {slotLimitFlags{}, 10, 8 * gib, 0},
		"unknown host size": {slotLimitFlags{}, 0, 0, 1},
	} {
		if _, err := resolveSlotLimits(tc.flags, tc.ncpu, tc.mem, tc.slots, 0); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestParseDockerCapacity(t *testing.T) {
	if ncpu, mem, err := parseDockerCapacity("10 8321515520\n"); err != nil || ncpu != 10 || mem != 8321515520 {
		t.Fatalf("parse: %d %d %v", ncpu, mem, err)
	}
	for _, out := range []string{"", "10", "x 1", "10 -1", "0 100"} {
		if _, _, err := parseDockerCapacity(out); err == nil {
			t.Fatalf("%q accepted", out)
		}
	}
}

func TestParseUsernsRemap(t *testing.T) {
	for out, want := range map[string]bool{
		`["name=seccomp,profile=builtin","name=userns"]`:   true,
		`["name=seccomp,profile=builtin","name=cgroupns"]`: false,
		`[]`: false,
	} {
		got, err := parseUsernsRemap(out)
		if err != nil || got != want {
			t.Fatalf("%s: %v %v", out, got, err)
		}
	}
	if _, err := parseUsernsRemap("not json"); err == nil {
		t.Fatal("unreadable docker info accepted")
	}
}

// A prepared worker that requires user-namespace remapping refuses, before it contacts the
// control plane, to serve on a Docker host without it (this development host has none).
func TestPreparedWorkerRequiresUserNamespaceRemap(t *testing.T) {
	if remapped, err := dockerUsernsRemap(t.Context()); err != nil || remapped {
		t.Skipf("needs a reachable Docker host without remapping (remapped=%v, err=%v)", remapped, err)
	}
	t.Setenv("SEMA_API_URL", "https://127.0.0.1:1")
	t.Setenv("SEMA_WORKER_ARTIFACT_TOKEN", "test-token")
	err := runPreparedWorker([]string{
		"--allocation", "alloc-1", "--artifact-root", t.TempDir(), "--base-port", "18080",
		"--ingress-port", "18443", "--require-userns-remap",
	})
	if err == nil || !strings.Contains(err.Error(), "user-namespace remapping") {
		t.Fatalf("worker without remapping: %v", err)
	}
}

// Plan 38 M1: a GPU set runs one engine rank per GPU, so the default process/thread limit and
// the shared-memory cap grow with the set; operator values are kept as given.
func TestSlotLimitsScaleWithTheGPUSet(t *testing.T) {
	const gib = int64(1) << 30
	one, err := resolveSlotLimits(slotLimitFlags{}, 192, 2048*gib, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	eight, err := resolveSlotLimits(slotLimitFlags{}, 192, 2048*gib, 1, 8)
	if err != nil {
		t.Fatal(err)
	}
	if eight.PIDs != 8*one.PIDs || eight.ShmMB != 8*one.ShmMB || eight.MemoryMB != one.MemoryMB || eight.CPUs != one.CPUs {
		t.Fatalf("eight-GPU slot %+v, one-GPU slot %+v", eight, one)
	}
	small, err := resolveSlotLimits(slotLimitFlags{}, 16, 64*gib, 1, 8)
	if err != nil || small.ShmMB != small.MemoryMB/4 {
		t.Fatalf("shared memory must stay within a quarter of memory: %+v %v", small, err)
	}
	set := slotLimitFlags{pids: 512, shmMB: 256}
	if got, err := resolveSlotLimits(set, 10, 8*gib, 1, 8); err != nil || got.PIDs != 512 || got.ShmMB != 256 {
		t.Fatalf("operator limits changed by GPU count: %+v %v", got, err)
	}
}
