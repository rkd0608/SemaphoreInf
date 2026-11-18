package gateway

import (
	"context"
	"sync"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
	"github.com/semaphoreinf/platform/pkg/runnerlink"
)

// Link seams of ADR-013 §2: each Wave-2 lane codes ONLY against these narrow interfaces +
// generated `sessionpb.Envelope` — no lane imports the other. Production shape is gRPC
// streaming; dev and tests use the sealed in-memory link below with the exact same contract.
type (
	// RunnerLink is the gateway→runner half of the mesh wall.
	RunnerLink interface {
		// Send relays one envelope to the runner. NEVER blocks the perimeter: callers get
		// ErrMeshDropped when the link is saturated (bounded degradation, plan 06 §1.6).
		Send(ctx context.Context, env *sessionpb.Envelope) error
	}
	// RunnerSource is the runner→gateway half of the mesh wall.
	RunnerSource interface {
		// Next blocks for the next envelope; ErrLinkClosed when the link closes, ctx.Err() on cancel.
		Next(ctx context.Context) (*sessionpb.Envelope, error)
	}
	// EmissionReceipter acknowledges gateway acceptance of native output. It never
	// asserts that a client heard it or that cross-gateway replay is durable.
	EmissionReceipter interface {
		ConfirmEmission(context.Context, *sessionpb.Envelope) error
	}
)

// Sentinel link errors (contract surface — RunnerAgent lane codes against these semantics).
var (
	ErrLinkClosed  = runnerlink.ErrLinkClosed
	ErrMeshDropped = runnerlink.ErrMeshDropped
)

// MeshFactory provides the per-session mesh pair. The wall is the Envelope contract; the
// transport allocator is wiring (cmd/sema-gateway), never hub logic.
type MeshFactory func(sessionID string) (RunnerLink, RunnerSource)

// InMemMesh is the sealed in-memory gateway↔runner link (ADR-013 §2): bounded queues both
// directions, blocking Next with ctx cancellation, non-blocking Send with drop-to-sentinel.
// Sealed = nothing escapes the local process; it is a dev/test substitute for the gRPC mesh.
type InMemMesh struct {
	done       chan struct{}
	closeOnce  sync.Once
	mu         sync.RWMutex
	closed     bool
	toRunner   chan *sessionpb.Envelope // gateway Send → runner reads (RunNext)
	fromRunner chan *sessionpb.Envelope // runner RunSend → gateway reads (Next)
}

// NewInMemMesh builds a closed mesh pair with depth-bounded queues.
func NewInMemMesh(depth int) *InMemMesh {
	if depth < 1 {
		depth = 1
	}
	return &InMemMesh{
		done:       make(chan struct{}),
		toRunner:   make(chan *sessionpb.Envelope, depth),
		fromRunner: make(chan *sessionpb.Envelope, depth),
	}
}

// Close tears the link down; blocked Next calls wake with ErrLinkClosed.
func (m *InMemMesh) Close() {
	m.closeOnce.Do(func() { m.mu.Lock(); defer m.mu.Unlock(); m.closed = true; close(m.done) })
}

// Send implements RunnerLink (gateway→runner): non-blocking, ErrMeshDropped when full.
func (m *InMemMesh) Send(_ context.Context, env *sessionpb.Envelope) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return ErrLinkClosed
	}
	select {
	case m.toRunner <- env:
		return nil
	case <-m.done:
		return ErrLinkClosed
	default:
		return ErrMeshDropped
	}
}

// Next implements RunnerSource (runner→gateway into the gateway): blocks under ctx.
func (m *InMemMesh) Next(ctx context.Context) (*sessionpb.Envelope, error) {
	select {
	case env := <-m.fromRunner:
		return env, nil
	case <-m.done:
		return nil, ErrLinkClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RunNext is the runner side of RunSend's queue (fake-runner closure in tests).
func (m *InMemMesh) RunNext(ctx context.Context) (*sessionpb.Envelope, error) {
	select {
	case env := <-m.toRunner:
		return env, nil
	case <-m.done:
		return nil, ErrLinkClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RunSend is the runner side of Next's queue: inject a runner frame under test. Never blocks
// (drop racy-counting stays with the gateway pump on ErrMeshDropped).
func (m *InMemMesh) RunSend(_ context.Context, env *sessionpb.Envelope) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return ErrLinkClosed
	}
	select {
	case m.fromRunner <- env:
		return nil
	case <-m.done:
		return ErrLinkClosed
	default:
		return ErrMeshDropped
	}
}
