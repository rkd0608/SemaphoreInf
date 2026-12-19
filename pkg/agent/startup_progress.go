package agent

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Startup progress (ADR-153 agent item 5, report §6.2 items 6-7). An app that declares
// startup.progress_timeout_s is watched for progress: a SEMAPHORE_PHASE line on stdout, or a
// 503 from its health path (the port is bound and the engine says "not yet"). Progress keeps
// the start alive past health.startup_timeout_s, up to a hard ceiling; silence for longer
// than progress_timeout_s fails it, which catches a wedged JIT early. Phase lines are also
// recorded as replica steps on the start timeline. Only the phase name and its event are
// read from the line; nothing else of the app's output is kept, so this is safe for
// secret-bearing replicas whose output is never captured.

const (
	maxPhaseLineBytes = 512
	maxPhaseEvents    = 256
)

// phaseLine is `SEMAPHORE_PHASE <name> start|end [k=v ...]`.
var phaseLine = regexp.MustCompile(`^SEMAPHORE_PHASE ([a-z][a-z0-9_]{0,31}) (start|end)(?: [^\r\n]*)?$`)

// PhaseEvent is one parsed phase line.
type PhaseEvent struct {
	Name  string
	Start bool
}

// StartupProgress tracks the last progress of one start and the phases it reported.
type StartupProgress struct {
	mu      sync.Mutex
	last    time.Time
	pending []PhaseEvent
	dropped int
	line    []byte
	long    bool
	now     func() time.Time
}

// NewStartupProgress starts the silence clock now.
func NewStartupProgress() *StartupProgress {
	p := &StartupProgress{now: time.Now}
	p.last = p.now()
	return p
}

// Reset restarts the silence clock and forgets unread phases, for a new process start.
func (p *StartupProgress) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last, p.pending, p.line, p.long, p.dropped = p.now(), nil, nil, false, 0
}

// Touch records progress now.
func (p *StartupProgress) Touch() {
	p.mu.Lock()
	p.last = p.now()
	p.mu.Unlock()
}

// Last is when progress was last seen.
func (p *StartupProgress) Last() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// Write reads output for phase lines. It never fails, so it cannot block the app's output.
func (p *StartupProgress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rest := b
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, '\n')
		chunk := rest
		if i >= 0 {
			chunk = rest[:i]
		}
		if !p.long {
			if len(p.line)+len(chunk) > maxPhaseLineBytes {
				p.long, p.line = true, p.line[:0]
			} else {
				p.line = append(p.line, chunk...)
			}
		}
		if i < 0 {
			break
		}
		if !p.long {
			p.parse(bytes.TrimSuffix(p.line, []byte("\r")))
		}
		p.line, p.long = p.line[:0], false
		rest = rest[i+1:]
	}
	return len(b), nil
}

func (p *StartupProgress) parse(line []byte) {
	m := phaseLine.FindSubmatch(line)
	if m == nil {
		return
	}
	p.last = p.now()
	if len(p.pending) >= maxPhaseEvents {
		p.dropped++
		return
	}
	p.pending = append(p.pending, PhaseEvent{Name: string(m[1]), Start: string(m[2]) == "start"})
}

// Drain returns the phases reported since the last call.
func (p *StartupProgress) Drain() []PhaseEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.pending
	p.pending = nil
	return out
}

// Expired reports whether a start that began at started has run out: past the hard limit,
// or silent for longer than silence. With silence 0 the start has the fixed budget alone.
func (p *StartupProgress) Expired(now, started time.Time, budget, limit, silence time.Duration) bool {
	if silence <= 0 || p == nil {
		return now.After(started.Add(budget))
	}
	return now.After(started.Add(limit)) || now.Sub(p.Last()) > silence
}

// EnginePhase is the timeline step of a reported engine phase.
func EnginePhase(name string) appcontrol.StartupPhase {
	return appcontrol.StartupPhase(appcontrol.EnginePhasePrefix + name)
}

// progressHealthy probes the health path: 200 is healthy, and a 503 counts as progress.
func progressHealthy(p *StartupProgress) func(context.Context, string) error {
	return func(ctx context.Context, target string) error {
		code, err := probeStatus(ctx, target)
		if err != nil {
			return err
		}
		switch code {
		case http.StatusOK:
			return nil
		case http.StatusServiceUnavailable:
			p.Touch()
		}
		return errors.New("engine not healthy: " + strconv.Itoa(code))
	}
}

func probeStatus(ctx context.Context, target string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}
