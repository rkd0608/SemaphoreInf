// Package hardening is the option E container profile (ADR-153 and ADR-127 Amended,
// 2026-12-18): what a container without a user namespace must look like before a snapshot of
// it may be restored, usable as a baseline for any container.
//
//   - a non-root numeric UID and GID (65532 by default, or the image's own non-root user);
//   - no capabilities and no-new-privileges;
//   - seccomp derived from Docker's default profile, also blocking io_uring, kexec, bpf,
//     userfaultfd, perf_event_open, keyctl, add_key, request_key and mount;
//   - an AppArmor profile in Docker's docker-default style;
//   - a read-only root, a writable tmpfs /tmp and only the declared cache and scratch mounts
//     writable;
//   - only the NVIDIA device nodes the CDI spec grants, and pids and memory limits.
//
// An engine that needs root is refused with a reason; it never silently runs with less or
// more than this profile. Apply the profile to an OCI spec (runc and runsc bundles) with
// ApplyOCI, or to docker create with DockerArgs, and verify a running container with Check.
// Off unless SEMAFORE_HARDENED_PROFILE=1 for callers that are not the snapshot spike.
package hardening

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// FlagEnv turns the profile on for callers that gate on it.
const FlagEnv = "SEMAFORE_HARDENED_PROFILE"

// EnabledFromEnv reports whether the flag is set.
func EnabledFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(FlagEnv)))
	return v == "1" || v == "true"
}

// DefaultUID and DefaultGID are the non-root identity used when the image runs as root or
// names no user (ADR-069 strict mode uses the same).
const (
	DefaultUID uint32 = 65532
	DefaultGID uint32 = 65532
)

// DefaultAppArmorProfile is the profile name AppArmorProfile renders.
const DefaultAppArmorProfile = "semafore-hardened"

// DefaultTmpfsMB sizes /tmp when the caller sets nothing.
const DefaultTmpfsMB = 1024

// Refusal reasons, recorded on the start like snapshot fallback reasons.
const (
	ReasonRequiresRoot   = "hardening_requires_root"
	ReasonUnknownUser    = "hardening_unknown_user"
	ReasonInvalidProfile = "hardening_invalid_profile"
	ReasonDeviceNotGrant = "hardening_device_not_granted"
	ReasonViolation      = "hardening_violation"
)

// Refusal is why a container cannot run under the profile.
type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string { return "hardening: " + r.Reason + ": " + r.Detail }

func refuse(reason, format string, args ...any) *Refusal {
	return &Refusal{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// ReasonOf returns the refusal reason of err, or "" when err is not a Refusal.
func ReasonOf(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

// Profile is one container's option E settings.
type Profile struct {
	UID, GID uint32
	TmpfsMB  int
	// WritableMounts are the container paths that may be writable besides /tmp: the
	// declared startup cache and scratch mounts.
	WritableMounts []string
	// Devices are the device node paths the container may have: the CDI spec's NVIDIA nodes.
	Devices         []string
	PIDs            int64
	MemoryBytes     int64
	AppArmorProfile string
	// Arch is the seccomp target, "amd64" or "arm64".
	Arch string
	// HostNetwork allows the container to share the host's network namespace (the snapshot
	// spike only); otherwise it must have its own.
	HostNetwork bool
	// HookPaths are the OCI hook binaries the spec may run on the host: the CDI spec's hooks
	// (nvidia-cdi-hook). Any other hook is a violation.
	HookPaths []string
}

// Validate refuses a profile that would not hold option E.
func (p Profile) Validate() error {
	var problems []string
	if p.UID == 0 || p.GID == 0 {
		problems = append(problems, "uid and gid must be non-zero")
	}
	if p.PIDs <= 0 {
		problems = append(problems, "a pids limit is required")
	}
	if p.MemoryBytes <= 0 {
		problems = append(problems, "a memory limit is required")
	}
	if p.TmpfsMB < 0 {
		problems = append(problems, "tmpfs size is negative")
	}
	if p.Arch != "amd64" && p.Arch != "arm64" {
		problems = append(problems, fmt.Sprintf("arch %q is not amd64 or arm64", p.Arch))
	}
	if p.AppArmorProfile != "" && !validProfileName(p.AppArmorProfile) {
		problems = append(problems, fmt.Sprintf("apparmor profile name %q", p.AppArmorProfile))
	}
	for _, m := range p.WritableMounts {
		if !filepath.IsAbs(m) || filepath.Clean(m) != m || m == "/" {
			problems = append(problems, fmt.Sprintf("writable mount %q must be a clean absolute path other than /", m))
		}
	}
	for _, d := range p.Devices {
		if !strings.HasPrefix(d, "/dev/nvidia") || filepath.Clean(d) != d {
			problems = append(problems, fmt.Sprintf("device %q is not an NVIDIA device node", d))
		}
	}
	if len(problems) > 0 {
		return refuse(ReasonInvalidProfile, "%s", strings.Join(problems, "; "))
	}
	return nil
}

func validProfileName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func (p Profile) tmpfsMB() int {
	if p.TmpfsMB > 0 {
		return p.TmpfsMB
	}
	return DefaultTmpfsMB
}

func (p Profile) apparmor() string {
	if p.AppArmorProfile != "" {
		return p.AppArmorProfile
	}
	return DefaultAppArmorProfile
}

// maxUserDB bounds /etc/passwd and /etc/group read from an image.
const maxUserDB = 4 << 20

// ReadUserDB reads an unpacked image's /etc/passwd and /etc/group confined to rootfs: a
// symlink or ".." in the image cannot make it read a host file. A missing file reads as
// empty (ResolveUser then accepts only numeric users).
func ReadUserDB(rootfs string) (passwd, group []byte, err error) {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return nil, nil, fmt.Errorf("hardening: open image root: %w", err)
	}
	defer root.Close()
	read := func(name string) ([]byte, error) {
		f, err := root.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("hardening: read image %s: %w", name, err)
		}
		defer f.Close()
		buf := make([]byte, maxUserDB+1)
		n, err := io.ReadFull(f, buf)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("hardening: read image %s: %w", name, err)
		}
		if n > maxUserDB {
			return nil, fmt.Errorf("hardening: image %s is larger than %d bytes", name, maxUserDB)
		}
		return buf[:n], nil
	}
	if passwd, err = read("etc/passwd"); err != nil {
		return nil, nil, err
	}
	if group, err = read("etc/group"); err != nil {
		return nil, nil, err
	}
	return passwd, group, nil
}

// ResolveUser picks the numeric identity for an image's configured user (its OCI config
// User: "", "name", "uid", "name:group" or "uid:gid"). An image that runs as root or names
// no user runs as DefaultUID:DefaultGID. A name is looked up in the image's /etc/passwd and
// /etc/group. An engine that declares it needs root is refused, never downgraded.
func ResolveUser(imageUser string, passwd, group []byte, requiresRoot bool) (uid, gid uint32, err error) {
	if requiresRoot {
		return 0, 0, refuse(ReasonRequiresRoot, "the engine declares it must run as root; option E runs only non-root containers")
	}
	userPart, groupPart, hasGroup := strings.Cut(strings.TrimSpace(imageUser), ":")
	if userPart == "" || userPart == "root" || userPart == "0" {
		return DefaultUID, DefaultGID, nil
	}
	var primary uint32
	if n, convErr := strconv.ParseUint(userPart, 10, 32); convErr == nil {
		uid = uint32(n)
		primary = uid
		if e, ok := lookupByID(passwd, userPart); ok {
			primary = e.gid
		}
	} else {
		e, ok := lookupByName(passwd, userPart)
		if !ok {
			return 0, 0, refuse(ReasonUnknownUser, "user %q is not in the image's /etc/passwd", userPart)
		}
		uid, primary = e.uid, e.gid
	}
	if uid == 0 {
		return DefaultUID, DefaultGID, nil
	}
	gid = primary
	if hasGroup {
		if n, convErr := strconv.ParseUint(groupPart, 10, 32); convErr == nil {
			gid = uint32(n)
		} else if e, ok := lookupByName(group, groupPart); ok {
			gid = e.uid
		} else {
			return 0, 0, refuse(ReasonUnknownUser, "group %q is not in the image's /etc/group", groupPart)
		}
	}
	if gid == 0 {
		// The root group would give the process root-owned group files; use the uid.
		gid = uid
	}
	return uid, gid, nil
}

type idEntry struct{ uid, gid uint32 }

// lookupByName reads passwd ("name:x:uid:gid:...") or group ("name:x:gid:...") lines; for a
// group file the gid is returned in uid.
func lookupByName(file []byte, name string) (idEntry, bool) {
	for _, line := range strings.Split(string(file), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[0] == name {
			return parseEntry(f)
		}
	}
	return idEntry{}, false
}

func lookupByID(passwd []byte, id string) (idEntry, bool) {
	for _, line := range strings.Split(string(passwd), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 4 && f[2] == id {
			return parseEntry(f)
		}
	}
	return idEntry{}, false
}

func parseEntry(f []string) (idEntry, bool) {
	u, err := strconv.ParseUint(f[2], 10, 32)
	if err != nil {
		return idEntry{}, false
	}
	e := idEntry{uid: uint32(u), gid: uint32(u)}
	if len(f) >= 4 {
		if g, err := strconv.ParseUint(f[3], 10, 32); err == nil {
			e.gid = uint32(g)
		}
	}
	return e, true
}

// allowedRWMounts are the mount points that may be writable: /tmp, the kernel's own
// filesystems runc sets up, and the declared cache and scratch mounts.
func (p Profile) allowedRWMounts() []string {
	return slices.Concat([]string{"/tmp", "/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc"}, p.WritableMounts)
}
