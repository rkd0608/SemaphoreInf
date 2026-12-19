package agent

import (
	"context"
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
	DiskMB    int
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
	if limits.DiskMB > 0 && !spec.StrictContainer() {
		args = append(args, "--storage-opt", fmt.Sprintf("size=%dm", limits.DiskMB))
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
		User   string
		Env    []string
		Labels map[string]string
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
		DeviceRequests                         []containerDeviceRequest
		StorageOpt                             map[string]string
		LogConfig                              struct {
			Type   string
			Config map[string]string
		}
	}
	Mounts []containerMount
}

type containerDeviceRequest struct {
	Driver       string
	Count        int
	DeviceIDs    []string
	Capabilities [][]string
	Options      map[string]string
}

// verifyContainerGPUAssignment checks Docker's effective device request before
// start. The CPU path cannot inherit image/env settings that expose host GPUs.
func verifyContainerGPUAssignment(c containerInspection, expected []string) error {
	requests := c.HostConfig.DeviceRequests
	if len(expected) == 0 {
		if len(requests) != 0 {
			return fmt.Errorf("app replica: CPU container requested GPUs")
		}
	} else {
		if len(requests) != 1 {
			return fmt.Errorf("app replica: expected one explicit GPU device request")
		}
		r := requests[0]
		if (r.Driver != "" && r.Driver != "nvidia") || r.Count != 0 || len(r.Options) != 0 || len(r.Capabilities) != 1 || !slices.Equal(r.Capabilities[0], []string{"gpu"}) || len(r.DeviceIDs) != len(expected) {
			return fmt.Errorf("app replica: GPU device request differs from allocation")
		}
		want := map[string]bool{}
		for _, d := range expected {
			key := strings.ToLower(d)
			if want[key] {
				return fmt.Errorf("app replica: duplicate allocated GPU")
			}
			want[key] = true
		}
		for _, d := range r.DeviceIDs {
			key := strings.ToLower(d)
			if !want[key] {
				return fmt.Errorf("app replica: unassigned GPU in container")
			}
			delete(want, key)
		}
	}
	for _, env := range c.Config.Env {
		value, ok := strings.CutPrefix(env, "NVIDIA_VISIBLE_DEVICES=")
		if !ok {
			continue
		}
		if len(expected) == 0 {
			if value != "void" && value != "none" && value != "" {
				return fmt.Errorf("app replica: CPU container GPU visibility is not disabled")
			}
			continue
		}
		ids := strings.Split(value, ",")
		if len(ids) != len(expected) {
			return fmt.Errorf("app replica: GPU visibility differs from allocation")
		}
		want := append([]string(nil), expected...)
		slices.Sort(want)
		slices.Sort(ids)
		if !slices.Equal(want, ids) {
			return fmt.Errorf("app replica: GPU visibility differs from allocation")
		}
	}
	return nil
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
		case m.Type == "bind" && m.RW && !writableCacheMount(spec, m.Destination):
			// The startup cache (ADR-153) is the one writable bind; the agent verifies its
			// source separately.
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
	snapshot, err := r.inspectContainerSnapshot(ctx)
	return snapshot.profile, err
}

// writableCacheMount reports whether destination is the spec's declared startup cache path.
func writableCacheMount(spec appspec.Spec, destination string) bool {
	return spec.Startup != nil && spec.Startup.Cache != nil && destination == spec.Startup.Cache.MountPath()
}
