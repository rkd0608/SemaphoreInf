package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Runsc is gVisor's runtime for customer GPU containers on shared hosts (ADR-131) and for
// their snapshots (ADR-153 and ADR-127 Amended, 2026-12-18). It satisfies ContainerRuntime,
// so the Snapshotter drives it like runc, with GPUModeRunsc: gVisor itself finds the CUDA
// processes and runs cuda-checkpoint on them inside the sandbox before saving, and toggles
// them back on restore, so the host never runs cuda-checkpoint on a runsc container.
//
// Facts from gVisor's own source and docs at release-20261214.0 (read 2026-12-18, see
// docs/verification/coldstart-c1-userns-restore-options.md): `runsc checkpoint
// --cuda-checkpoint-path` names the binary inside the container; `runsc restore` needs no GPU
// flag and remaps devices by position (same GPU model, at least as many GPUs); restore
// reuses the driver ABI saved in the image; rootless restore is refused.
type Runsc struct {
	Bin    string // default "runsc"
	Root   string // runsc state directory, apart from Docker's runsc root
	Runner Runner
	// Platform is the sentry platform; default "systrap" (gVisor's docs warn that
	// cudaMallocManaged is flaky on the KVM platform).
	Platform string
	// NvproxyDriverVersion forces nvproxy's driver ABI (--nvproxy-driver-version). Empty uses
	// the host driver's ABI, which must be in nvproxy's supported list. Configure sets it from
	// Policy: on the fleet's 595.112.13 it is 595.112.07 (see nvproxy.go).
	NvproxyDriverVersion string
	// Policy decides NvproxyDriverVersion from the host driver and refuses unapproved drivers.
	Policy NvproxyPolicy
	// CUDACheckpointPath is cuda-checkpoint's path inside the container (bind-mounted
	// read-only by the bundle); a checkpoint without it is refused.
	CUDACheckpointPath string
	// OCISeccomp applies the spec's seccomp profile to the application inside the sandbox
	// (--oci-seccomp), so the option E profile holds under gVisor too.
	OCISeccomp bool
	// DebugLogDir, when set, receives runsc's per-command debug logs (a trailing slash makes
	// runsc write one file per command).
	DebugLogDir string
}

var (
	runscReleaseRE = regexp.MustCompile(`release-[0-9]{8}(\.[0-9]+)?`)
	driverABIRE    = regexp.MustCompile(`^([0-9]{3}\.[0-9]{2,3}\.[0-9]{2}|latest)$`)
)

func (r Runsc) bin() string {
	if r.Bin == "" {
		return "runsc"
	}
	return r.Bin
}

// globals are the flags every runsc command takes before its subcommand.
func (r Runsc) globals() ([]string, error) {
	if r.Root == "" || !filepath.IsAbs(r.Root) {
		return nil, errors.New("snapshot: runsc needs an absolute state root")
	}
	platform := r.Platform
	if platform == "" {
		platform = "systrap"
	}
	args := []string{"--root", r.Root, "--platform", platform, "--nvproxy=true", "--overlay2=none"}
	if r.NvproxyDriverVersion != "" {
		if !driverABIRE.MatchString(r.NvproxyDriverVersion) {
			return nil, fmt.Errorf("snapshot: nvproxy driver version %q is not x.y.z or latest", r.NvproxyDriverVersion)
		}
		args = append(args, "--nvproxy-driver-version="+r.NvproxyDriverVersion)
	}
	if r.OCISeccomp {
		args = append(args, "--oci-seccomp")
	}
	if r.DebugLogDir != "" {
		args = append(args, "--debug", "--debug-log="+strings.TrimSuffix(r.DebugLogDir, "/")+"/")
	}
	return args, nil
}

func (r Runsc) command(sub string, args ...string) ([]string, error) {
	g, err := r.globals()
	if err != nil {
		return nil, err
	}
	return append(append(g, sub), args...), nil
}

// CheckpointArgs is the runsc argv for a checkpoint (exported for review and tests). The
// image is uncompressed so restore can page it in from disk in the background.
func (r Runsc) CheckpointArgs(id string, o CheckpointOpts) ([]string, error) {
	if r.CUDACheckpointPath == "" || !filepath.IsAbs(r.CUDACheckpointPath) {
		return nil, errors.New("snapshot: runsc checkpoint needs cuda-checkpoint's absolute path inside the container")
	}
	args := []string{"--image-path", o.ImageDir, "--cuda-checkpoint-path", r.CUDACheckpointPath, "--compression=none"}
	if o.LeaveRunning {
		args = append(args, "--leave-running")
	}
	return r.command("checkpoint", append(args, id)...)
}

// RestoreArgs is the runsc argv for a restore into a fresh container.
func (r Runsc) RestoreArgs(id string, o RestoreOpts) ([]string, error) {
	args := []string{"--image-path", o.ImageDir, "--bundle", o.Bundle, "--detach", "--direct-io=auto"}
	if o.PidFile != "" {
		args = append(args, "--pid-file", o.PidFile)
	}
	return r.command("restore", append(args, id)...)
}

// Start runs a fresh container from a bundle, detached (the normal start).
func (r Runsc) Start(ctx context.Context, id, bundle, logPath, pidFile string) error {
	if err := validID(id); err != nil {
		return err
	}
	args, err := r.command("run", "--detach", "--bundle", bundle, "--pid-file", pidFile, id)
	if err != nil {
		return err
	}
	return r.Runner.RunLogged(ctx, logPath, r.bin(), args...)
}

// Checkpoint saves the sandbox, CUDA state included, and stops it unless LeaveRunning.
func (r Runsc) Checkpoint(ctx context.Context, id string, o CheckpointOpts) error {
	if err := validID(id); err != nil {
		return err
	}
	args, err := r.CheckpointArgs(id, o)
	if err != nil {
		return err
	}
	return r.Runner.RunLogged(ctx, filepath.Join(o.WorkDir, "runsc-checkpoint.log"), r.bin(), args...)
}

// Restore starts a fresh sandbox from a saved image.
func (r Runsc) Restore(ctx context.Context, id string, o RestoreOpts) error {
	if err := validID(id); err != nil {
		return err
	}
	args, err := r.RestoreArgs(id, o)
	if err != nil {
		return err
	}
	log := o.LogPath
	if log == "" {
		log = filepath.Join(o.WorkDir, "runsc-restore.log")
	}
	return r.Runner.RunLogged(ctx, log, r.bin(), args...)
}

// Pids lists the sandbox's processes by their PIDs inside the sandbox (runsc ps).
func (r Runsc) Pids(ctx context.Context, id string) ([]int, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	args, err := r.command("ps", "--format=json", id)
	if err != nil {
		return nil, err
	}
	out, err := r.Runner.Run(ctx, r.bin(), args...)
	if err != nil {
		return nil, err
	}
	var procs []struct {
		PID int `json:"PID"`
	}
	if err := json.Unmarshal(out, &procs); err != nil {
		return nil, fmt.Errorf("snapshot: runsc ps output: %w", err)
	}
	pids := make([]int, 0, len(procs))
	for _, p := range procs {
		pids = append(pids, p.PID)
	}
	return pids, nil
}

// Exec runs a command in the sandbox and returns its output.
func (r Runsc) Exec(ctx context.Context, id string, argv ...string) ([]byte, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	args, err := r.command("exec", append([]string{id}, argv...)...)
	if err != nil {
		return nil, err
	}
	return r.Runner.Run(ctx, r.bin(), args...)
}

// Delete removes the sandbox, stopping it if it still runs.
func (r Runsc) Delete(ctx context.Context, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	args, err := r.command("delete", "--force", id)
	if err != nil {
		return err
	}
	_, err = r.Runner.Run(ctx, r.bin(), args...)
	return err
}

// Version returns the release tag runsc reports, e.g. "release-20261214.0".
func (r Runsc) Version(ctx context.Context) (string, error) {
	out, err := r.Runner.Run(ctx, r.bin(), "--version")
	if err != nil {
		return "", err
	}
	v := runscReleaseRE.FindString(string(out))
	if v == "" {
		return "", fmt.Errorf("snapshot: runsc --version printed no release: %s", tail(out))
	}
	return v, nil
}
