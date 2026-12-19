package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// SMIProcesses lists CUDA processes with nvidia-smi: a container PID holds a CUDA context
// when nvidia-smi reports it as a compute app on one of the replica's GPUs.
type SMIProcesses struct {
	NvidiaSMI string // default "nvidia-smi"
	GPUs      []string
	Runner    Runner
}

// CUDAPids implements CUDAProcesses.
func (s SMIProcesses) CUDAPids(ctx context.Context, pids []int) ([]int, error) {
	args := []string{"--query-compute-apps=pid", "--format=csv,noheader"}
	if len(s.GPUs) > 0 {
		args = append(args, "--id="+strings.Join(s.GPUs, ","))
	}
	out, err := s.Runner.Run(ctx, orDefault(s.NvidiaSMI, "nvidia-smi"), args...)
	if err != nil {
		return nil, fmt.Errorf("snapshot: list compute apps: %w", err)
	}
	onGPU := map[int]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil {
			return nil, fmt.Errorf("snapshot: compute app pid %q: %w", line, err)
		}
		onGPU[pid] = true
	}
	var cuda []int
	for _, p := range pids {
		if onGPU[p] {
			cuda = append(cuda, p)
		}
	}
	return cuda, nil
}

// ProcNsPid returns a host PID's PID inside its innermost PID namespace, from
// /proc/<pid>/status. CRIU restores namespace PIDs exactly, but host PIDs change, so manual GPU
// mode records namespace PIDs at checkpoint and maps them back to host PIDs at restore.
func ProcNsPid(hostPid int) (int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", hostPid))
	if err != nil {
		return 0, fmt.Errorf("snapshot: read status of pid %d: %w", hostPid, err)
	}
	return ParseNsPid(data)
}

// ParseNsPid reads the innermost PID from a /proc/<pid>/status NSpid line.
func ParseNsPid(status []byte) (int, error) {
	for line := range strings.SplitSeq(string(status), "\n") {
		rest, ok := strings.CutPrefix(line, "NSpid:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			break
		}
		return strconv.Atoi(fields[len(fields)-1])
	}
	return 0, errors.New("snapshot: status has no NSpid line")
}
