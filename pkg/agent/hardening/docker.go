package hardening

import (
	"fmt"
	"path/filepath"
	"strconv"
)

// DockerArgs are docker create flags for the profile, for using option E as a baseline on
// a Docker container. seccompPath is a file holding SeccompJSON(p.Arch); the AppArmor profile
// must already be loaded (LoadAppArmor). GPU devices come from the caller's --device or
// --gpus flags, which must name only p.Devices.
func DockerArgs(p Profile, seccompPath string) ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(seccompPath) {
		return nil, fmt.Errorf("hardening: seccomp profile path %q is not absolute", seccompPath)
	}
	mem := strconv.FormatInt(p.MemoryBytes, 10)
	return []string{
		"--user", fmt.Sprintf("%d:%d", p.UID, p.GID),
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges=true",
		"--security-opt", "seccomp=" + seccompPath,
		"--security-opt", "apparmor=" + p.apparmor(),
		"--read-only",
		"--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,mode=1777,size=%dm", p.tmpfsMB()),
		"--pids-limit", strconv.FormatInt(p.PIDs, 10),
		"--memory", mem, "--memory-swap", mem,
	}, nil
}
