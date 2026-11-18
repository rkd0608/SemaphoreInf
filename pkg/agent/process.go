package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// ExecRuntime is a host child-process runtime. Command construction is explicit/injected.
// Container isolation is a deployment concern; this runtime is for trusted local processes.
type ExecRuntime struct {
	Command func(ProcessSpec) (string, []string)
	Stdout  io.Writer
	Stderr  io.Writer
	mu      sync.Mutex
	live    map[string]*execProc
}

type execProc struct {
	spec ProcessSpec
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *execProc) Spec() ProcessSpec { return p.spec }
func (p *execProc) Kill(ctx context.Context) error {
	select {
	case <-p.done:
		return nil
	default:
	}
	err := p.cmd.Process.Kill()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Spawn starts a process under a validated lease and reaps it on exit.
func (r *ExecRuntime) Spawn(ctx context.Context, spec ProcessSpec, lease directory.Epoch) (RunnerProc, error) {
	if r.Command == nil {
		return nil, errors.New("agent: command builder missing")
	}
	if spec.SessionID != lease.SessionID || spec.RunnerID != lease.OwnerRunner || spec.LeaseEpoch != lease.Epoch {
		return nil, errors.New("agent: process lease mismatch")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live == nil {
		r.live = make(map[string]*execProc)
	}
	if existing := r.live[spec.SessionID]; existing != nil {
		select {
		case <-existing.done:
		default:
			return nil, errors.New("agent: session process already running")
		}
	}
	name, args := r.Command(spec)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = r.Stdout, r.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	proc := &execProc{spec: spec, cmd: cmd, done: make(chan struct{})}
	r.live[spec.SessionID] = proc
	go func() { _ = cmd.Wait(); close(proc.done) }()
	return proc, nil
}

// LiveProc returns the current process handle, including completed handles (Kill is idempotent).
func (r *ExecRuntime) LiveProc(id string) RunnerProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.live[id]
	if p == nil {
		return nil
	}
	return p
}
