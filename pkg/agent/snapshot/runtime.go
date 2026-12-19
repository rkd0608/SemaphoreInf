package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Runner runs host tools. Tests replace it with a fake that records argv.
type Runner interface {
	// Run runs a tool to completion and returns its combined output.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// RunLogged runs a tool whose children outlive it (runc --detach): their stdio goes to
	// logPath, never to a pipe the agent would wait on.
	RunLogged(ctx context.Context, logPath, name string, args ...string) error
}

// ExecRunner runs tools with os/exec.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, firstArg(args), err, tail(out))
	}
	return out, nil
}

// RunLogged implements Runner.
func (ExecRunner) RunLogged(ctx context.Context, logPath, name string, args ...string) error {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("snapshot: open log %s: %w", logPath, err)
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w (see %s)", name, firstArg(args), err, logPath)
	}
	return nil
}

func firstArg(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "/") {
			return a
		}
	}
	return ""
}

func tail(out []byte) string {
	const max = 2000
	s := strings.TrimSpace(string(out))
	if len(s) > max {
		s = "..." + s[len(s)-max:]
	}
	return s
}

// Runc drives runc directly (ADR-127 decision 5: Docker's checkpoint is experimental). Root is
// runc's state directory, kept apart from Docker's so the two never manage the same container.
type Runc struct {
	Bin    string // default "runc"
	Root   string // e.g. /run/semafore-snapshot/runc
	Runner Runner
}

// CheckpointOpts are the CRIU options runc passes through.
type CheckpointOpts struct {
	ImageDir string // CRIU image directory (inside the staging directory)
	WorkDir  string // CRIU logs and work files (outside the snapshot)
	// LeaveRunning keeps the container serving after the dump. Off for the spike: the source
	// is stopped and every measured start is a restore into a fresh container.
	LeaveRunning bool
	// TCPEstablished is off: a snapshot is taken before any session, with no client
	// connection; a listening socket is dumped either way.
	TCPEstablished bool
}

// RestoreOpts are the options of one restore into a fresh container.
type RestoreOpts struct {
	ImageDir string
	WorkDir  string
	Bundle   string
	LogPath  string
	PidFile  string
}

func (r Runc) bin() string {
	if r.Bin == "" {
		return "runc"
	}
	return r.Bin
}

func (r Runc) base(args ...string) []string {
	return append([]string{"--root", r.Root}, args...)
}

// CheckpointArgs is the runc argv for a checkpoint (exported for review and tests).
func (r Runc) CheckpointArgs(id string, o CheckpointOpts) []string {
	args := r.base("checkpoint", "--image-path", o.ImageDir, "--work-path", o.WorkDir, "--file-locks")
	if o.LeaveRunning {
		args = append(args, "--leave-running")
	}
	if o.TCPEstablished {
		args = append(args, "--tcp-established")
	}
	return append(args, id)
}

// RestoreArgs is the runc argv for a restore into a fresh container.
func (r Runc) RestoreArgs(id string, o RestoreOpts) []string {
	args := r.base("restore", "--detach", "--image-path", o.ImageDir, "--work-path", o.WorkDir,
		"--bundle", o.Bundle, "--file-locks")
	if o.PidFile != "" {
		args = append(args, "--pid-file", o.PidFile)
	}
	return append(args, id)
}

// Start runs a fresh container from a bundle, detached (the normal start).
func (r Runc) Start(ctx context.Context, id, bundle, logPath, pidFile string) error {
	if err := validID(id); err != nil {
		return err
	}
	args := r.base("run", "--detach", "--bundle", bundle)
	if pidFile != "" {
		args = append(args, "--pid-file", pidFile)
	}
	return r.Runner.RunLogged(ctx, logPath, r.bin(), append(args, id)...)
}

// Checkpoint dumps the container with CRIU. Without LeaveRunning the container is stopped.
func (r Runc) Checkpoint(ctx context.Context, id string, o CheckpointOpts) error {
	if err := validID(id); err != nil {
		return err
	}
	if o.ImageDir == "" || o.WorkDir == "" {
		return errors.New("snapshot: checkpoint needs an image and a work directory")
	}
	_, err := r.Runner.Run(ctx, r.bin(), r.CheckpointArgs(id, o)...)
	return err
}

// Restore creates a fresh container from a CRIU image.
func (r Runc) Restore(ctx context.Context, id string, o RestoreOpts) error {
	if err := validID(id); err != nil {
		return err
	}
	if o.ImageDir == "" || o.WorkDir == "" || o.Bundle == "" || o.LogPath == "" {
		return errors.New("snapshot: restore needs image, work, bundle and log paths")
	}
	return r.Runner.RunLogged(ctx, o.LogPath, r.bin(), r.RestoreArgs(id, o)...)
}

// Pids lists the host PIDs of every process in the container.
func (r Runc) Pids(ctx context.Context, id string) ([]int, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	out, err := r.Runner.Run(ctx, r.bin(), r.base("ps", "--format", "json", id)...)
	if err != nil {
		return nil, err
	}
	var pids []int
	if err := json.Unmarshal(bytes.TrimSpace(out), &pids); err != nil {
		return nil, fmt.Errorf("snapshot: runc ps output: %w", err)
	}
	return pids, nil
}

// Exec runs a command in the container and returns its output (isolation probes).
func (r Runc) Exec(ctx context.Context, id string, argv ...string) ([]byte, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	return r.Runner.Run(ctx, r.bin(), r.base(append([]string{"exec", id}, argv...)...)...)
}

// Delete force-removes the container and its state.
func (r Runc) Delete(ctx context.Context, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	_, err := r.Runner.Run(ctx, r.bin(), r.base("delete", "--force", id)...)
	return err
}

// Version reports runc's version line.
func (r Runc) Version(ctx context.Context) (string, error) {
	out, err := r.Runner.Run(ctx, r.bin(), "--version")
	if err != nil {
		return "", err
	}
	return firstLine(out), nil
}

func validID(id string) error {
	if !nameRE.MatchString(id) {
		return fmt.Errorf("snapshot: container id %q is not a plain name", id)
	}
	return nil
}

func firstLine(out []byte) string {
	s := strings.TrimSpace(string(out))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// CudaCheckpoint drives NVIDIA's cuda-checkpoint utility for one process at a time
// (GPUModeManual). Lock waits for submitted work and blocks new CUDA calls; checkpoint copies
// device memory to host memory and releases the GPU; restore copies it back to the original
// virtual addresses; unlock lets CUDA calls proceed.
type CudaCheckpoint struct {
	Bin    string // default "cuda-checkpoint"
	Runner Runner
	// LockTimeoutMs bounds the lock wait (cuda-checkpoint's default is 10 s).
	LockTimeoutMs int
}

func (c CudaCheckpoint) bin() string {
	if c.Bin == "" {
		return "cuda-checkpoint"
	}
	return c.Bin
}

func (c CudaCheckpoint) action(ctx context.Context, action string, pid int, extra ...string) error {
	if pid <= 1 {
		return fmt.Errorf("snapshot: refusing cuda-checkpoint on pid %d", pid)
	}
	args := append([]string{"--action", action, "--pid", strconv.Itoa(pid)}, extra...)
	_, err := c.Runner.Run(ctx, c.bin(), args...)
	return err
}

// Lock implements GPUCheckpointer.
func (c CudaCheckpoint) Lock(ctx context.Context, pid int) error {
	var extra []string
	if c.LockTimeoutMs > 0 {
		extra = []string{"--timeout", strconv.Itoa(c.LockTimeoutMs)}
	}
	return c.action(ctx, "lock", pid, extra...)
}

// Checkpoint implements GPUCheckpointer.
func (c CudaCheckpoint) Checkpoint(ctx context.Context, pid int) error {
	return c.action(ctx, "checkpoint", pid)
}

// Restore implements GPUCheckpointer.
func (c CudaCheckpoint) Restore(ctx context.Context, pid int) error {
	return c.action(ctx, "restore", pid)
}

// Unlock implements GPUCheckpointer.
func (c CudaCheckpoint) Unlock(ctx context.Context, pid int) error {
	return c.action(ctx, "unlock", pid)
}

// State reports a process's CUDA state: running, locked, checkpointed or failed.
func (c CudaCheckpoint) State(ctx context.Context, pid int) (string, error) {
	if pid <= 1 {
		return "", fmt.Errorf("snapshot: refusing cuda-checkpoint on pid %d", pid)
	}
	out, err := c.Runner.Run(ctx, c.bin(), "--get-state", "--pid", strconv.Itoa(pid))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CRIUConfig is the CRIU configuration file runc passes to CRIU (through the bundle's
// org.criu.config annotation). Manual mode points CRIU's plugin directory at an empty
// directory so the CUDA plugin does not act on processes the agent already checkpointed.
func CRIUConfig(mode GPUMode, emptyPluginDir string) (string, error) {
	lines := []string{"# written by the Semafore snapshot spike", "tcp-close", "ghost-limit 64M"}
	switch mode {
	case GPUModePlugin:
	case GPUModeManual:
		if emptyPluginDir == "" {
			return "", errors.New("snapshot: manual GPU mode needs an empty plugin directory")
		}
		lines = append(lines, "libdir "+emptyPluginDir)
	default:
		return "", fmt.Errorf("snapshot: unknown GPU mode %q", mode)
	}
	return strings.Join(lines, "\n") + "\n", nil
}
