package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var testLimits = ContainerLimits{CPUs: 1.5, MemoryMB: 2048, PIDs: 512, ShmMB: 256, ScratchMB: 128}

func profileSpec(process *appspec.Process) appspec.Spec {
	return appspec.Spec{Name: "app", Image: "img@sha256:" + strings.Repeat("a", 64), Command: []string{"serve"}, Port: 8080, Process: process}
}

// pairs reports whether args contain flag followed by value.
func pairs(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestContainerProfileArgsDefaultExplicitAndStrict(t *testing.T) {
	args := containerProfileArgs(profileSpec(nil), testLimits)
	for _, want := range [][2]string{
		{"--security-opt", "no-new-privileges=true"},
		{"--cpus", "1.5"},
		{"--memory", "2048m"},
		{"--memory-swap", "2048m"},
		{"--pids-limit", "512"},
		{"--shm-size", "256m"},
	} {
		if !pairs(args, want[0], want[1]) {
			t.Fatalf("default profile lacks %s %s: %v", want[0], want[1], args)
		}
	}
	for _, capability := range defaultDroppedCapabilities {
		if !pairs(args, "--cap-drop", capability) {
			t.Fatalf("default profile keeps %s: %v", capability, args)
		}
	}
	if slices.Contains(args, "--user") || slices.Contains(args, "--read-only") || pairs(args, "--cap-drop", "ALL") {
		t.Fatalf("default profile is strict: %v", args)
	}
	explicit := containerProfileArgs(profileSpec(&appspec.Process{User: "1000:1000"}), testLimits)
	if !pairs(explicit, "--user", "1000:1000") || slices.Contains(explicit, "--read-only") {
		t.Fatalf("explicit user: %v", explicit)
	}
	strict := containerProfileArgs(profileSpec(&appspec.Process{Strict: true}), testLimits)
	for _, want := range [][2]string{
		{"--user", "65532:65532"}, {"--cap-drop", "ALL"}, {"--tmpfs", "/tmp:rw,nosuid,nodev,size=128m"},
	} {
		if !pairs(strict, want[0], want[1]) {
			t.Fatalf("strict profile lacks %s %s: %v", want[0], want[1], strict)
		}
	}
	if !slices.Contains(strict, "--read-only") || pairs(strict, "--cap-drop", "NET_RAW") {
		t.Fatalf("strict profile: %v", strict)
	}
	unlimited := containerProfileArgs(profileSpec(nil), ContainerLimits{})
	for _, flag := range []string{"--cpus", "--memory", "--memory-swap", "--pids-limit", "--shm-size"} {
		if slices.Contains(unlimited, flag) {
			t.Fatalf("zero limits still set %s: %v", flag, unlimited)
		}
	}
}

func goodInspection() containerInspection {
	var c containerInspection
	pids := int64(512)
	c.HostConfig.NetworkMode = "bridge"
	c.HostConfig.IpcMode = "private"
	c.HostConfig.SecurityOpt = []string{"no-new-privileges=true"}
	c.HostConfig.CapDrop = append([]string(nil), defaultDroppedCapabilities...)
	c.HostConfig.Memory, c.HostConfig.MemorySwap = 2048<<20, 2048<<20
	c.HostConfig.NanoCpus, c.HostConfig.PidsLimit, c.HostConfig.ShmSize = 1_500_000_000, &pids, 256<<20
	c.Mounts = []containerMount{{Type: "bind", Source: "/store/org/bundle", Destination: "/models", RW: false}}
	return c
}

func TestVerifyContainerProfileRefusesEveryEscape(t *testing.T) {
	allowed := map[string]bool{"/models": true}
	if err := verifyContainerProfile(goodInspection(), profileSpec(nil), testLimits, allowed); err != nil {
		t.Fatalf("good container refused: %v", err)
	}
	prefixed := goodInspection()
	for i, capability := range prefixed.HostConfig.CapDrop {
		prefixed.HostConfig.CapDrop[i] = "CAP_" + capability // as Docker 29 stores them
	}
	if err := verifyContainerProfile(prefixed, profileSpec(nil), testLimits, allowed); err != nil {
		t.Fatalf("CAP_-prefixed drops refused: %v", err)
	}
	for name, mutate := range map[string]func(*containerInspection){
		"privileged":         func(c *containerInspection) { c.HostConfig.Privileged = true },
		"host network":       func(c *containerInspection) { c.HostConfig.NetworkMode = "host" },
		"shared network":     func(c *containerInspection) { c.HostConfig.NetworkMode = "container:other" },
		"host pid":           func(c *containerInspection) { c.HostConfig.PidMode = "host" },
		"host ipc":           func(c *containerInspection) { c.HostConfig.IpcMode = "host" },
		"host uts":           func(c *containerInspection) { c.HostConfig.UTSMode = "host" },
		"host userns":        func(c *containerInspection) { c.HostConfig.UsernsMode = "host" },
		"device":             func(c *containerInspection) { c.HostConfig.Devices = []containerDevice{{PathOnHost: "/dev/sda"}} },
		"added capability":   func(c *containerInspection) { c.HostConfig.CapAdd = []string{"SYS_ADMIN"} },
		"capability kept":    func(c *containerInspection) { c.HostConfig.CapDrop = c.HostConfig.CapDrop[1:] },
		"escalation allowed": func(c *containerInspection) { c.HostConfig.SecurityOpt = nil },
		"seccomp off": func(c *containerInspection) {
			c.HostConfig.SecurityOpt = append(c.HostConfig.SecurityOpt, "seccomp=unconfined")
		},
		"apparmor off": func(c *containerInspection) {
			c.HostConfig.SecurityOpt = append(c.HostConfig.SecurityOpt, "apparmor=unconfined")
		},
		"memory": func(c *containerInspection) { c.HostConfig.Memory = 0 },
		"swap":   func(c *containerInspection) { c.HostConfig.MemorySwap = -1 },
		"cpus":   func(c *containerInspection) { c.HostConfig.NanoCpus = 0 },
		"pids":   func(c *containerInspection) { c.HostConfig.PidsLimit = nil },
		"shm":    func(c *containerInspection) { c.HostConfig.ShmSize = 64 << 20 },
		"engine socket": func(c *containerInspection) {
			c.Mounts = append(c.Mounts, containerMount{Type: "bind", Source: "/var/run/docker.sock", Destination: "/models/sock"})
		},
		"host mount": func(c *containerInspection) {
			c.Mounts = append(c.Mounts, containerMount{Type: "bind", Source: "/etc", Destination: "/host-etc"})
		},
		"writable artifacts": func(c *containerInspection) { c.Mounts[0].RW = true },
	} {
		c := goodInspection()
		mutate(&c)
		if err := verifyContainerProfile(c, profileSpec(nil), testLimits, allowed); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// The user and the strict profile are verified too.
	explicit := goodInspection()
	if err := verifyContainerProfile(explicit, profileSpec(&appspec.Process{User: "1000"}), testLimits, allowed); err == nil {
		t.Fatal("a container without the declared user accepted")
	}
	explicit.Config.User = "1000"
	if err := verifyContainerProfile(explicit, profileSpec(&appspec.Process{User: "1000"}), testLimits, allowed); err != nil {
		t.Fatalf("declared user refused: %v", err)
	}
	strict := goodInspection()
	strict.Config.User, strict.HostConfig.CapDrop = "65532:65532", []string{"ALL"}
	if err := verifyContainerProfile(strict, profileSpec(&appspec.Process{Strict: true}), testLimits, allowed); err == nil {
		t.Fatal("a strict container with a writable root accepted")
	}
	strict.HostConfig.ReadonlyRootfs = true
	strict.HostConfig.Tmpfs = map[string]string{"/tmp": "rw,nosuid,nodev,size=128m"}
	if err := verifyContainerProfile(strict, profileSpec(&appspec.Process{Strict: true}), testLimits, allowed); err != nil {
		t.Fatalf("strict container refused: %v", err)
	}
}
