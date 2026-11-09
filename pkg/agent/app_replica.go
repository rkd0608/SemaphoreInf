package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// AppReplicaOptions are operator-owned allocation details, never customer flags.
type AppReplicaOptions struct {
	HostPort int
	GPUs     []string
	Sample   GPUSampler
	Docker   string
	// DevCommand executes the spec command directly, for CPU development only.
	DevCommand bool
	// Labels mark container ownership so a restarted agent can reap its own orphans.
	Labels               map[string]string
	BaselineToleranceMiB int
	BaselineWaitS        int
}

// AppReplica owns exactly one container (or an explicit development process).
// Session admission must stop before Recycle; shared replicas must drain first.
type AppReplica struct {
	mu         sync.Mutex
	spec       appspec.Spec
	opts       AppReplicaOptions
	supervisor *EngineSupervisor
	name       string
	container  string
	closed     bool
	ready      bool
	contained  bool
}

func NewAppReplica(spec appspec.Spec, opts AppReplicaOptions) (*AppReplica, error) {
	return newAppReplica(spec, opts, false)
}

func newAppReplica(spec appspec.Spec, opts AppReplicaOptions, contained bool) (*AppReplica, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if opts.HostPort < 1 || opts.HostPort > 65535 {
		return nil, errors.New("app replica: host port required")
	}
	if len(opts.GPUs) != spec.GPU.Count || (opts.DevCommand && spec.GPU.Count != 0) {
		return nil, errors.New("app replica: GPU allocation must match spec; development commands are CPU only")
	}
	seen := map[string]bool{}
	for _, id := range opts.GPUs {
		if id == "" || strings.ContainsAny(id, ",=\r\n\x00") || strings.TrimSpace(id) != id || seen[id] {
			return nil, errors.New("app replica: invalid or duplicate allocated GPU identifier")
		}
		seen[id] = true
	}
	labels := make(map[string]string, len(opts.Labels))
	for key, value := range opts.Labels {
		if key == "" || strings.ContainsAny(key, "=\r\n\x00") || strings.ContainsAny(value, "\r\n\x00") {
			return nil, errors.New("app replica: invalid ownership label")
		}
		labels[key] = value
	}
	opts.Labels = labels
	if opts.BaselineToleranceMiB < 0 || opts.BaselineWaitS < 0 || opts.BaselineWaitS > 3600 {
		return nil, errors.New("app replica: invalid baseline bounds")
	}
	if spec.GPU.Count > 0 && opts.Sample == nil {
		opts.Sample = NvidiaSMISampler
	}
	if spec.GPU.Count == 0 {
		opts.Sample = func(context.Context, []string) (map[string]int, error) { return map[string]int{}, nil }
	}
	if opts.Docker == "" {
		opts.Docker = "docker"
	}
	if (opts.DevCommand || contained) && opts.HostPort != spec.Port {
		return nil, errors.New("app replica: development host port must equal spec port")
	}
	// Copy mutable slices so an external caller cannot change a validated launch.
	spec.Command = append([]string(nil), spec.Command...)
	spec.Env = append([]string(nil), spec.Env...)
	opts.GPUs = append([]string(nil), opts.GPUs...)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	r := &AppReplica{spec: spec, opts: opts, name: "sema-app-" + hex.EncodeToString(nonce[:]), contained: contained}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.HostPort)), Path: spec.Health.Path}
	r.supervisor = &EngineSupervisor{Launch: EngineLaunch{Argv: spec.Command, Env: spec.Env, HealthURL: u.String(), GPUs: opts.GPUs, CPUOnly: spec.GPU.Count == 0, StartupTimeoutS: spec.Health.StartupTimeoutS, BaselineToleranceMiB: opts.BaselineToleranceMiB, BaselineWaitS: opts.BaselineWaitS, ReleaseMode: "process_restart"}, Sample: opts.Sample, Poll: 50 * time.Millisecond}
	if !opts.DevCommand && !contained {
		r.supervisor.AfterStop = r.stopContainer
	}
	return r, nil
}

// Start creates a stopped container, records the idle GPU baseline, then starts it.
func (r *AppReplica) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ready || r.container != "" {
		return errors.New("app replica: already started or closed")
	}
	if !r.opts.DevCommand && !r.contained {
		args := []string{"create", "--name", r.name, "--label", "semaphore.replica=" + r.name, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", r.opts.HostPort, r.spec.Port)}
		for key, value := range r.opts.Labels {
			args = append(args, "--label", key+"="+value)
		}
		if len(r.opts.GPUs) > 0 {
			args = append(args, "--gpus", `"device=`+strings.Join(r.opts.GPUs, ",")+`"`)
		}
		for _, env := range r.spec.Env {
			args = append(args, "--env", env)
		}
		args = append(args, "--entrypoint", r.spec.Command[0], r.spec.Image)
		args = append(args, r.spec.Command[1:]...)
		out, err := r.docker(ctx, args...)
		if err != nil {
			// Create can succeed at the daemon even if the client loses its reply.
			// Retain the unique name so Close can reconcile it; never retry creation.
			r.container = r.name
			return fmt.Errorf("app replica: create: %w", err)
		}
		r.container = strings.TrimSpace(out)
		if len(r.container) != 64 || strings.Trim(r.container, "0123456789abcdef") != "" {
			r.container = r.name
			return errors.New("app replica: invalid create receipt; cleanup required")
		}
		r.supervisor.Launch.Argv = []string{r.opts.Docker, "start", "--attach", r.container}
		// Env entries belong inside the container, not on the Docker client.
		r.supervisor.Launch.Env = nil
	}
	if err := r.supervisor.Start(ctx); err != nil {
		return err
	}
	r.ready = true
	return nil
}

func (r *AppReplica) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready && !r.closed && r.supervisor.Running()
}

func (r *AppReplica) Endpoint() string {
	u := url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(r.opts.HostPort)), Path: r.spec.Path}
	return u.String()
}

// ExecutionStatus is operator evidence for the process-restart release path.
// It reports an initial device baseline, not outer-container termination.
func (r *AppReplica) ExecutionStatus() map[string]any {
	if !r.mu.TryLock() {
		return nil
	}
	defer r.mu.Unlock()
	return map[string]any{"restarts": r.supervisor.Restarts(), "idle_baseline_mib": r.supervisor.Baseline(), "contained": r.contained}
}

func (r *AppReplica) Recycle(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.ready {
		return errors.New("app replica: not ready")
	}
	r.ready = false
	var err error
	if r.spec.RestartAfterSession() {
		err = r.supervisor.Restart(ctx)
	} else {
		if !r.supervisor.Running() {
			return errors.New("app replica: process exited")
		}
		err = httpHealthy(ctx, r.supervisor.Launch.HealthURL)
	}
	if err != nil {
		return err
	}
	r.ready = true
	return nil
}

// Close is idempotent after success. On uncertain cleanup, keep ownership and retry Close.
func (r *AppReplica) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.ready = false
	if r.container != "" {
		// Keep using the confirmed ID even if a container is renamed. Only an
		// ambiguous create is reconciled by unique name and ownership label.
		filters := []string{"--filter", "id=" + r.container}
		if r.container == r.name {
			filters = []string{"--filter", "name=^/" + r.name + "$", "--filter", "label=semaphore.replica=" + r.name}
		}
		args := append([]string{"ps", "--all", "--no-trunc"}, filters...)
		args = append(args, "--format", "{{.ID}}")
		out, err := r.docker(ctx, args...)
		if err != nil {
			return err
		}
		container := strings.TrimSpace(out)
		if container != "" && (len(container) != 64 || strings.Trim(container, "0123456789abcdef") != "") {
			return errors.New("app replica: ambiguous cleanup receipt")
		}
		r.container = container
	}
	if r.container != "" {
		if err := r.stopContainer(ctx); err != nil {
			return err
		}
	}
	if err := r.supervisor.StopAndVerify(ctx); err != nil {
		return err
	}
	if r.container != "" {
		if _, err := r.docker(ctx, "rm", r.container); err != nil {
			return fmt.Errorf("app replica: remove: %w", err)
		}
		r.container = ""
	}
	r.closed = true
	return nil
}

func (r *AppReplica) stopContainer(ctx context.Context) error {
	if r.container == "" {
		return nil
	}
	if _, err := r.docker(ctx, "stop", "--time", "5", r.container); err != nil {
		return err
	}
	out, err := r.docker(ctx, "inspect", "--format", "{{.State.Running}} {{.State.Pid}}", r.container)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "false 0" {
		return errors.New("app replica: container stop unconfirmed")
	}
	return nil
}

func (r *AppReplica) docker(ctx context.Context, args ...string) (string, error) {
	// Bound runtime RPCs even if the caller supplies an unbounded context.
	limit := 30 * time.Second
	if len(args) > 0 && args[0] == "create" {
		limit = time.Duration(r.spec.Health.StartupTimeoutS) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, r.opts.Docker, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("container runtime operation failed: %w", err)
	}
	return string(out), nil
}

// Logs returns the replica's recent container output for log shipping.
func (r *AppReplica) Logs(ctx context.Context) (string, error) {
	// Start and Recycle hold the lock for long periods; never block log shipping on them.
	if !r.mu.TryLock() {
		return "", errors.New("app replica: busy")
	}
	container := r.container
	r.mu.Unlock()
	if container == "" {
		return "", errors.New("app replica: no container")
	}
	return r.docker(ctx, "logs", "--tail", "200", container)
}
