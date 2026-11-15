package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ContainerLimits bounds one app container (CORE-02c, ADR-069). A zero field sets no limit
// of that kind; the operator's agent sizes them from the Docker host and its slots.
type ContainerLimits struct {
	CPUs      float64
	MemoryMB  int
	PIDs      int
	ShmMB     int
	ScratchMB int
}

// defaultDroppedCapabilities are Docker's default capabilities an app container never
// keeps: raw sockets, device nodes, audit writes, file capabilities and chroot. Entrypoints
// that switch user or chown their own files keep working.
var defaultDroppedCapabilities = []string{"NET_RAW", "MKNOD", "AUDIT_WRITE", "SETFCAP", "SYS_CHROOT"}

// DefaultScratchMB bounds the strict profile's /tmp scratch when the operator sets none.
const DefaultScratchMB = 1024

func (l ContainerLimits) scratchMB() int {
	if l.ScratchMB > 0 {
		return l.ScratchMB
	}
	return DefaultScratchMB
}

// containerProfileArgs are the docker create flags of the app's container profile.
func containerProfileArgs(spec appspec.Spec, limits ContainerLimits) []string {
	args := []string{"--security-opt", "no-new-privileges=true"}
	if user := spec.ContainerUser(); user != "" {
		args = append(args, "--user", user)
	}
	if spec.StrictContainer() {
		args = append(args, "--cap-drop", "ALL", "--read-only",
			"--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,size=%dm", limits.scratchMB()))
	} else {
		for _, capability := range defaultDroppedCapabilities {
			args = append(args, "--cap-drop", capability)
		}
	}
	if limits.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(limits.CPUs, 'f', -1, 64))
	}
	if limits.MemoryMB > 0 {
		memory := strconv.Itoa(limits.MemoryMB) + "m"
		args = append(args, "--memory", memory, "--memory-swap", memory)
	}
	if limits.PIDs > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(limits.PIDs))
	}
	if limits.ShmMB > 0 {
		args = append(args, "--shm-size", strconv.Itoa(limits.ShmMB)+"m")
	}
	return args
}

type containerDevice struct {
	PathOnHost string
}

type containerMount struct {
	Type, Source, Destination string
	RW                        bool
}

// containerInspection is the part of `docker inspect` the profile is verified against.
type containerInspection struct {
	Config struct {
		User string
	}
	HostConfig struct {
		Privileged                             bool
		NetworkMode, PidMode, IpcMode, UTSMode string
		UsernsMode                             string
		CapAdd, CapDrop, SecurityOpt           []string
		Devices                                []containerDevice
		ReadonlyRootfs                         bool
		Tmpfs                                  map[string]string
		Memory, MemorySwap, NanoCpus, ShmSize  int64
		PidsLimit                              *int64
	}
	Mounts []containerMount
}

func sharesHost(mode string) bool {
	return mode == "host" || strings.HasPrefix(mode, "container:")
}

// verifyContainerProfile refuses a created container that escaped its profile: privileged,
// sharing a host or another container's namespace, with devices, added or kept capabilities,
// privilege escalation, an unconfined seccomp or AppArmor profile, other limits than
// configured, the engine socket or any mount but the allowed destinations.
func verifyContainerProfile(c containerInspection, spec appspec.Spec, limits ContainerLimits, allowedMounts map[string]bool) error {
	h := c.HostConfig
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if h.Privileged {
		add("privileged")
	}
	for name, mode := range map[string]string{"network": h.NetworkMode, "pid": h.PidMode, "ipc": h.IpcMode, "uts": h.UTSMode, "user": h.UsernsMode} {
		if sharesHost(mode) {
			add("%s namespace %q", name, mode)
		}
	}
	if len(h.Devices) > 0 {
		add("devices %v", h.Devices)
	}
	if len(h.CapAdd) > 0 {
		add("added capabilities %v", h.CapAdd)
	}
	required := defaultDroppedCapabilities
	if spec.StrictContainer() {
		required = []string{"ALL"}
	}
	// Docker may store names with the CAP_ prefix and in any case.
	dropped := make([]string, 0, len(h.CapDrop))
	for _, capability := range h.CapDrop {
		dropped = append(dropped, strings.TrimPrefix(strings.ToUpper(capability), "CAP_"))
	}
	for _, capability := range required {
		if !slices.Contains(dropped, capability) {
			add("capability %s kept", capability)
		}
	}
	noEscalation := false
	for _, opt := range h.SecurityOpt {
		switch opt {
		case "no-new-privileges", "no-new-privileges=true", "no-new-privileges:true":
			noEscalation = true
		case "seccomp=unconfined", "seccomp:unconfined", "apparmor=unconfined", "apparmor:unconfined":
			add("security option %q", opt)
		}
	}
	if !noEscalation {
		add("privilege escalation allowed")
	}
	if want := spec.ContainerUser(); want != "" && c.Config.User != want {
		add("user %q, want %q", c.Config.User, want)
	}
	if spec.StrictContainer() {
		if !h.ReadonlyRootfs {
			add("writable root in the strict profile")
		}
		if _, ok := h.Tmpfs["/tmp"]; !ok {
			add("no /tmp scratch in the strict profile")
		}
	}
	if limits.MemoryMB > 0 && (h.Memory != int64(limits.MemoryMB)<<20 || h.MemorySwap != h.Memory) {
		add("memory %d swap %d, want %d MiB and no swap", h.Memory, h.MemorySwap, limits.MemoryMB)
	}
	if limits.CPUs > 0 && h.NanoCpus != int64(math.Round(limits.CPUs*1e9)) {
		add("cpus %d nano, want %v", h.NanoCpus, limits.CPUs)
	}
	if limits.PIDs > 0 && (h.PidsLimit == nil || *h.PidsLimit != int64(limits.PIDs)) {
		add("pids limit %v, want %d", h.PidsLimit, limits.PIDs)
	}
	if limits.ShmMB > 0 && h.ShmSize != int64(limits.ShmMB)<<20 {
		add("shm %d, want %d MiB", h.ShmSize, limits.ShmMB)
	}
	for _, m := range c.Mounts {
		switch {
		case strings.Contains(m.Source, "docker.sock") || strings.Contains(m.Source, "containerd.sock"):
			add("engine socket mounted at %s", m.Destination)
		case !allowedMounts[m.Destination]:
			add("unexpected mount %s -> %s", m.Source, m.Destination)
		case m.Type == "bind" && m.RW:
			add("writable bind mount at %s", m.Destination)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("app replica: container profile violated: %s", strings.Join(problems, "; "))
	}
	return nil
}

// inspectContainerProfile reads the container's profile from the runtime.
func (r *AppReplica) inspectContainerProfile(ctx context.Context) (containerInspection, error) {
	out, err := r.docker(ctx, "inspect", "--type", "container", r.container)
	if err != nil {
		return containerInspection{}, fmt.Errorf("app replica: inspect profile: %w", err)
	}
	var inspected []containerInspection
	if err := json.Unmarshal([]byte(out), &inspected); err != nil || len(inspected) != 1 {
		return containerInspection{}, errors.New("app replica: unreadable container profile")
	}
	return inspected[0], nil
}
