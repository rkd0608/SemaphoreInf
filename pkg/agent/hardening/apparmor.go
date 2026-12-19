package hardening

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AppArmorProfile renders an AppArmor profile in the style of Docker's docker-default
// (moby/profiles apparmor/template.go, main branch as read on 2026-12-18, Apache-2.0,
// Copyright The Moby Authors), tightened for option E: no capability rule (every capability
// is dropped, and AppArmor denies what it does not allow), mount, umount, remount and
// pivot_root denied, and no ptrace or signals to anything outside the profile except from
// the host and the runtime.
func AppArmorProfile(name string) (string, error) {
	if !validProfileName(name) {
		return "", refuse(ReasonInvalidProfile, "apparmor profile name %q", name)
	}
	return strings.ReplaceAll(appArmorTemplate, "{{NAME}}", name), nil
}

const appArmorTemplate = `# Semafore option E profile, after moby/profiles apparmor/template.go (Apache-2.0).
#include <tunables/global>

profile {{NAME}} flags=(attach_disconnected,mediate_deleted) {
  #include <abstractions/base>

  network,
  deny network ax25,
  deny network ipx,
  deny network appletalk,
  deny network netrom,
  deny network rose,
  deny network econet,
  deny network atmsvc,
  deny network irda,
  deny network wanpipe,
  deny network isdn,
  deny network caif,
  deny network alg,
  deny network vsock,
  file,

  deny mount,
  deny umount,
  deny remount,
  deny pivot_root,

  deny @{PROC}/* w,
  deny @{PROC}/{[^1-9/],[^1-9/][^0-9/],[^1-9s/][^0-9y/][^0-9s/],[^1-9/][^0-9/][^0-9/][^0-9/]*}/** w,
  deny @{PROC}/sys/[^k]** w,
  deny @{PROC}/sys/kernel/{?,??,[^s][^h][^m]**} w,
  deny @{PROC}/sysrq-trigger rwklx,
  deny @{PROC}/kcore rwklx,

  deny /sys/[^f]*/** wklx,
  deny /sys/f[^s]*/** wklx,
  deny /sys/fs/[^c]*/** wklx,
  deny /sys/fs/c[^g]*/** wklx,
  deny /sys/fs/cg[^r]*/** wklx,
  deny /sys/firmware/** rwklx,
  deny /sys/devices/virtual/powercap/** rwklx,
  deny /sys/kernel/security/** rwklx,

  signal (receive) peer=unconfined,
  signal (receive) peer=runc,
  signal (receive) peer=crun,
  signal (send,receive) peer={{NAME}},
  ptrace (trace,tracedby,read,readby) peer={{NAME}},
}
`

// Runner runs a host command; snapshot.ExecRunner satisfies it.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// LoadAppArmor writes the profile under dir and loads (or replaces) it in the kernel with
// apparmor_parser. It needs root on the host.
func LoadAppArmor(ctx context.Context, r Runner, dir, name string) (string, error) {
	text, err := AppArmorProfile(name)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("hardening: apparmor dir %q is not absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("hardening: apparmor dir: %w", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return "", fmt.Errorf("hardening: write apparmor profile: %w", err)
	}
	if out, err := r.Run(ctx, "apparmor_parser", "-r", "-W", path); err != nil {
		return "", fmt.Errorf("hardening: load apparmor profile %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return path, nil
}
