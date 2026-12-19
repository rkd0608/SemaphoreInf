package hardening

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// baseDevices are the device nodes runc gives every container.
var baseDevices = []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/console", "/dev/ptmx"}

// Check verifies that the running process pid (a container's init, in the host's PID
// namespace) matches the profile. host is the host's root filesystem, os.DirFS("/") in
// production. It reads /proc/<pid>/status, the AppArmor label, mountinfo, the device nodes
// under the container's root and the cgroup v2 limits. An empty result means the container
// matches. A runsc container is checked with CheckSpec on its bundle and CheckStatus on a
// status read inside the sandbox, because its processes live inside gVisor.
func Check(host fs.FS, pid int, p Profile) []string {
	if pid <= 1 {
		return []string{fmt.Sprintf("pid %d is not a container process", pid)}
	}
	proc := "proc/" + strconv.Itoa(pid)
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	status, err := fs.ReadFile(host, proc+"/status")
	if err != nil {
		return []string{"read status: " + err.Error()}
	}
	problems = append(problems, CheckStatus(status, p)...)

	label := readFirst(host, proc+"/attr/apparmor/current", proc+"/attr/current")
	if label != p.apparmor()+" (enforce)" {
		add("apparmor label %q, want %q", label, p.apparmor()+" (enforce)")
	}

	if mountinfo, err := fs.ReadFile(host, proc+"/mountinfo"); err != nil {
		add("read mountinfo: %v", err)
	} else {
		problems = append(problems, checkMounts(string(mountinfo), p)...)
	}

	problems = append(problems, checkDevices(host, proc+"/root/dev", p)...)

	if cgroup, err := fs.ReadFile(host, proc+"/cgroup"); err != nil {
		add("read cgroup: %v", err)
	} else {
		problems = append(problems, checkCgroup(host, string(cgroup), p)...)
	}
	return problems
}

// CheckStatus checks one process's /proc/<pid>/status: uid and gid, no capabilities,
// no-new-privileges and a seccomp filter. It is the part of Check that also works on a gVisor
// sandbox, where the status is read from inside the sandbox (runsc exec).
func CheckStatus(status []byte, p Profile) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	fields := statusFields(string(status))
	want := strconv.FormatUint(uint64(p.UID), 10)
	for _, id := range strings.Fields(fields["Uid"]) {
		if id != want {
			add("uid %s, want %s", fields["Uid"], want)
			break
		}
	}
	if fields["Uid"] == "" {
		add("no Uid line in status")
	}
	wantGID := strconv.FormatUint(uint64(p.GID), 10)
	for _, id := range strings.Fields(fields["Gid"]) {
		if id != wantGID {
			add("gid %s, want %s", fields["Gid"], wantGID)
			break
		}
	}
	if fields["Gid"] == "" {
		add("no Gid line in status")
	}
	for _, set := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if v, ok := fields[set]; !ok || strings.Trim(v, "0") != "" {
			add("%s %q, want none", set, v)
		}
	}
	if fields["NoNewPrivs"] != "1" {
		add("no-new-privileges %q", fields["NoNewPrivs"])
	}
	if fields["Seccomp"] != "2" {
		add("seccomp mode %q, want 2 (filter)", fields["Seccomp"])
	}
	return problems
}

func statusFields(status string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(status, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

func readFirst(host fs.FS, names ...string) string {
	for _, n := range names {
		if data, err := fs.ReadFile(host, n); err == nil {
			return strings.TrimSpace(strings.TrimRight(string(data), "\x00"))
		}
	}
	return ""
}

// checkMounts reads /proc/<pid>/mountinfo: field 5 is the mount point, field 6 the per-mount
// options, and the filesystem type follows the " - " separator.
func checkMounts(mountinfo string, p Profile) []string {
	var problems []string
	allowedRW := p.allowedRWMounts()
	sawRoot, sawTmp := false, false
	for _, line := range strings.Split(strings.TrimSpace(mountinfo), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		f := strings.Fields(left)
		if !ok || len(f) < 6 {
			continue
		}
		point, opts := unescapeMount(f[4]), strings.Split(f[5], ",")
		fstype := strings.Fields(right)
		typ := ""
		if len(fstype) > 0 {
			typ = fstype[0]
		}
		rw := slices.Contains(opts, "rw")
		switch {
		case point == "/":
			sawRoot = true
			if rw {
				problems = append(problems, "root is mounted read-write")
			}
		case point == "/tmp":
			sawTmp = true
			if typ != "tmpfs" {
				problems = append(problems, fmt.Sprintf("/tmp is %s, want tmpfs", typ))
			}
		case rw && !slices.Contains(allowedRW, point) && !strings.HasPrefix(point, "/proc/"):
			problems = append(problems, fmt.Sprintf("writable mount %s (%s)", point, typ))
		}
	}
	if !sawRoot {
		problems = append(problems, "no root mount in mountinfo")
	}
	if !sawTmp {
		problems = append(problems, "no /tmp mount")
	}
	return problems
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// checkDevices walks the container's /dev for device nodes that are neither runc's base set,
// pseudo-terminals nor granted NVIDIA nodes.
func checkDevices(host fs.FS, devDir string, p Profile) []string {
	var problems []string
	err := fs.WalkDir(host, devDir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			if name == devDir {
				return err
			}
			return nil
		}
		if d.Type()&fs.ModeDevice == 0 {
			return nil
		}
		inContainer := "/dev" + strings.TrimPrefix(name, devDir)
		if slices.Contains(baseDevices, inContainer) || strings.HasPrefix(inContainer, "/dev/pts/") || slices.Contains(p.Devices, inContainer) {
			return nil
		}
		problems = append(problems, "device node "+inContainer+" not granted")
		return nil
	})
	if err != nil {
		problems = append(problems, "walk /dev: "+err.Error())
	}
	return problems
}

// checkCgroup reads the unified hierarchy's pids.max and memory limits for the process.
func checkCgroup(host fs.FS, cgroup string, p Profile) []string {
	var dir string
	for _, line := range strings.Split(strings.TrimSpace(cgroup), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			dir = rest
		}
	}
	if dir == "" {
		return []string{"no cgroup v2 path"}
	}
	base := path.Join("sys/fs/cgroup", path.Clean("/"+dir))
	var problems []string
	for file, want := range map[string]int64{"pids.max": p.PIDs, "memory.max": p.MemoryBytes, "memory.swap.max": 0} {
		data, err := fs.ReadFile(host, base+"/"+file)
		if err != nil {
			if file == "memory.swap.max" && errors.Is(err, fs.ErrNotExist) {
				continue // swap accounting off: no swap to limit
			}
			problems = append(problems, fmt.Sprintf("read %s: %v", file, err))
			continue
		}
		got := strings.TrimSpace(string(data))
		if got != strconv.FormatInt(want, 10) {
			problems = append(problems, fmt.Sprintf("%s %s, want %d", file, got, want))
		}
	}
	return problems
}
