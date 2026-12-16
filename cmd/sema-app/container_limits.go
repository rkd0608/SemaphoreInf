package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
)

// App container limits per worker slot (CORE-02c, ADR-069). Unless the operator sets them,
// they are sized from the Docker host after a reserve for the agent and the runtime.
const (
	agentReserveCPUs   = 0.25
	agentReserveMB     = 512
	minSlotCPUs        = 0.1
	minSlotMemoryMB    = 128
	defaultSlotPIDs    = 4096
	maxDefaultSlotShMB = 16384
)

type slotLimitFlags struct {
	cpus                             float64
	memoryMB, pids, shmMB, scratchMB int
}

func (f *slotLimitFlags) register(flags *flag.FlagSet) {
	flags.Float64Var(&f.cpus, "slot-cpus", 0, "app container CPUs per slot (0: the host's CPUs after the agent reserve, divided by slots)")
	flags.IntVar(&f.memoryMB, "slot-memory-mb", 0, "app container memory per slot in MiB, no swap (0: the host's memory after the agent reserve, divided by slots)")
	flags.IntVar(&f.pids, "slot-pids", 0, "app container process and thread limit per slot (0: 4096)")
	flags.IntVar(&f.shmMB, "slot-shm-mb", 0, "app container shared memory per slot in MiB (0: a quarter of the memory limit, at most 16384)")
	flags.IntVar(&f.scratchMB, "slot-scratch-mb", 0, "strict-profile /tmp scratch per slot in MiB (0: 1024)")
}

// resolveSlotLimits sizes one slot's limits; an operator value may not exceed the host.
// gpusPerSlot is the largest GPU set a slot serves (0 for CPU slots): default process and
// shared-memory limits grow with it, because a tensor-parallel app runs one rank per GPU.
func resolveSlotLimits(f slotLimitFlags, ncpu int, memBytes int64, slots, gpusPerSlot int) (agent.ContainerLimits, error) {
	switch {
	case slots < 1 || ncpu < 1 || memBytes <= 0:
		return agent.ContainerLimits{}, errors.New("container limits need at least one slot and a known host size")
	case f.cpus < 0 || f.memoryMB < 0 || f.pids < 0 || f.shmMB < 0 || f.scratchMB < 0:
		return agent.ContainerLimits{}, errors.New("--slot-* limits must not be negative")
	}
	hostMB := int(memBytes >> 20)
	limits := agent.ContainerLimits{CPUs: f.cpus, MemoryMB: f.memoryMB, PIDs: f.pids, ShmMB: f.shmMB, ScratchMB: f.scratchMB}
	if limits.CPUs == 0 {
		limits.CPUs = math.Floor((float64(ncpu)-agentReserveCPUs)/float64(slots)*100) / 100
		if limits.CPUs < minSlotCPUs {
			return agent.ContainerLimits{}, fmt.Errorf("the host's %d CPUs leave under %.1f per slot for %d slots", ncpu, minSlotCPUs, slots)
		}
	} else if limits.CPUs > float64(ncpu) {
		return agent.ContainerLimits{}, fmt.Errorf("--slot-cpus %v exceeds the host's %d CPUs", limits.CPUs, ncpu)
	}
	if limits.MemoryMB == 0 {
		limits.MemoryMB = (hostMB - agentReserveMB) / slots
		if limits.MemoryMB < minSlotMemoryMB {
			return agent.ContainerLimits{}, fmt.Errorf("the host's %d MiB leave under %d MiB per slot for %d slots", hostMB, minSlotMemoryMB, slots)
		}
	} else if limits.MemoryMB > hostMB {
		return agent.ContainerLimits{}, fmt.Errorf("--slot-memory-mb %d exceeds the host's %d MiB", limits.MemoryMB, hostMB)
	}
	if limits.PIDs == 0 {
		limits.PIDs = gpuSetPIDs(gpusPerSlot)
	}
	if limits.ShmMB == 0 {
		limits.ShmMB = gpuSetShmMB(limits.MemoryMB, gpusPerSlot)
	} else if limits.ShmMB > limits.MemoryMB {
		return agent.ContainerLimits{}, fmt.Errorf("--slot-shm-mb %d exceeds the memory limit %d MiB", limits.ShmMB, limits.MemoryMB)
	}
	if limits.ScratchMB == 0 {
		limits.ScratchMB = agent.DefaultScratchMB
	}
	return limits, nil
}

func parseDockerCapacity(out string) (int, int64, error) {
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("unexpected docker info output %q", out)
	}
	ncpu, err1 := strconv.Atoi(fields[0])
	mem, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil || ncpu < 1 || mem <= 0 {
		return 0, 0, fmt.Errorf("unexpected docker info output %q", out)
	}
	return ncpu, mem, nil
}

// dockerHostCapacity reads the CPUs and memory of the Docker host the containers run on.
func dockerHostCapacity(ctx context.Context) (int, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.NCPU}} {{.MemTotal}}").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("docker info: %w", err)
	}
	return parseDockerCapacity(string(out))
}

// parseUsernsRemap reads `docker info --format '{{json .SecurityOptions}}'`.
func parseUsernsRemap(out string) (bool, error) {
	var options []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &options); err != nil {
		return false, fmt.Errorf("unreadable docker security options: %w", err)
	}
	for _, option := range options {
		if option == "name=userns" || strings.HasPrefix(option, "name=userns,") {
			return true, nil
		}
	}
	return false, nil
}

// dockerUsernsRemap reports whether the Docker daemon remaps container users.
func dockerUsernsRemap(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{json .SecurityOptions}}").Output()
	if err != nil {
		return false, fmt.Errorf("docker info: %w", err)
	}
	return parseUsernsRemap(string(out))
}

// agentSlotLimits sizes the limits for an agent's slots from its Docker host.
func agentSlotLimits(ctx context.Context, f slotLimitFlags, layout []slotPlan) (agent.ContainerLimits, error) {
	ncpu, mem, err := dockerHostCapacity(ctx)
	if err != nil {
		return agent.ContainerLimits{}, err
	}
	gpus := 0
	for _, slot := range layout {
		gpus = max(gpus, len(slot.gpus))
	}
	return resolveSlotLimits(f, ncpu, mem, len(layout), gpus)
}

// gpuSetPIDs is the default process/thread limit: 4096 per GPU of the set, at least 4096.
func gpuSetPIDs(gpus int) int {
	return defaultSlotPIDs * max(1, gpus)
}

// gpuSetShmMB is the default /dev/shm: a quarter of memory, capped at 16 GiB per GPU of the set.
func gpuSetShmMB(memoryMB, gpus int) int {
	return min(memoryMB/4, maxDefaultSlotShMB*max(1, gpus))
}
