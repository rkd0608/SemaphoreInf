// Package runnerlink provides the bounded local protobuf process transport.
package runnerlink

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// ProcessMesh is an explicitly local protobuf-over-JSON-lines transport to the Python runner.
// It is bounded and serialized, and never substitutes for the production gRPC mesh.
type ProcessMesh struct {
	mu              sync.Mutex
	cmd             *exec.Cmd
	in              io.WriteCloser
	scan            *bufio.Scanner
	out             chan *sessionpb.Envelope
	done            chan struct{}
	cancel          context.CancelFunc
	lifetime        context.Context
	pollOnce        sync.Once
	expectedModel   string
	nativeSessionID string
}

type processReply struct {
	Frames          []string `json:"frames"`
	Ready           bool     `json:"ready"`
	SessionID       string   `json:"session_id"`
	RunnerID        string   `json:"runner_id"`
	Epoch           uint64   `json:"epoch"`
	Error           string   `json:"error"`
	Binding         string   `json:"binding"`
	ModelRevision   string   `json:"model_revision"`
	Checkpoint      string   `json:"checkpoint"`
	NativeSessionID string   `json:"native_session_id"`
	NativeStopped   bool     `json:"native_stopped"`
	StopEpoch       uint64   `json:"stop_epoch"`
}

// NewProcessMesh launches a local runner with explicit args/environment and reaps its process.
func NewProcessMesh(ctx context.Context, name string, args, env []string) (*ProcessMesh, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	m := &ProcessMesh{cmd: cmd, in: in, scan: bufio.NewScanner(out), out: make(chan *sessionpb.Envelope, 256), done: make(chan struct{}), cancel: cancel, lifetime: ctx}
	m.scan.Buffer(make([]byte, 4096), 4<<20)
	go func() { _ = cmd.Wait(); close(m.done) }()
	return m, nil
}

// NewEngineProcessMesh requires the real sidecar binding and exact configured model pin
// at readiness. An accidentally supplied test runner can never satisfy this handshake.
func NewEngineProcessMesh(ctx context.Context, name string, args, env []string, model string) (*ProcessMesh, error) {
	if model == "" {
		return nil, errors.New("runnerlink: model pin required")
	}
	m, err := NewProcessMesh(ctx, name, args, env)
	if err != nil {
		return nil, err
	}
	m.expectedModel = model
	return m, nil
}

func (m *ProcessMesh) exchange(ctx context.Context, request any) (processReply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case <-m.done:
		return processReply{}, ErrLinkClosed
	default:
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return processReply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, m.cancel)
	defer stop()

	if _, err := m.in.Write(append(raw, '\n')); err != nil {
		return processReply{}, err
	}
	if !m.scan.Scan() {
		if err := m.scan.Err(); err != nil {
			return processReply{}, err
		}
		return processReply{}, ErrLinkClosed
	}
	var reply processReply
	if err := json.Unmarshal(m.scan.Bytes(), &reply); err != nil {
		return processReply{}, err
	}
	if reply.Error != "" {
		return processReply{}, fmt.Errorf("runner: %s", reply.Error)
	}
	for _, encoded := range reply.Frames {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return processReply{}, err
		}
		frame := &sessionpb.Envelope{}
		if err := proto.Unmarshal(raw, frame); err != nil {
			return processReply{}, err
		}
		select {
		case m.out <- frame:
		default:
			return processReply{}, ErrMeshDropped
		}
	}
	return reply, nil
}

func (m *ProcessMesh) request(ctx context.Context, request any) error {
	_, err := m.exchange(ctx, request)
	return err
}

// Send transports a generated protobuf envelope to the child process.
func (m *ProcessMesh) Send(ctx context.Context, env *sessionpb.Envelope) error {
	raw, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	return m.request(ctx, map[string]any{"op": "frame", "data": base64.StdEncoding.EncodeToString(raw)})
}

// ConfirmEmission is an internal output-consumption command, not an input frame.
// Explicit dev harnesses retain their audio-only fixture contract.
func (m *ProcessMesh) ConfirmEmission(ctx context.Context, env *sessionpb.Envelope) error {
	if env == nil || env.Seq == 0 {
		return errors.New("runnerlink: stamped emission required")
	}
	if m.expectedModel == "" {
		if env.Kind == "response.output_audio.delta" {
			return m.Send(ctx, env)
		}
		return nil
	}
	raw, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	err = m.request(ctx, map[string]any{"op": "receipt", "data": base64.StdEncoding.EncodeToString(raw)})
	if err != nil {
		m.cancel()
	}
	return err
}

// ConfirmLease propagates only a parent-directory-confirmed lease, with bounded validity.
func (m *ProcessMesh) ConfirmLease(ctx context.Context, e directory.Epoch) error {
	if e.ExpiredAt(time.Now()) || e.SessionID == "" || e.OwnerRunner == "" || e.Epoch == 0 {
		return errors.New("runnerlink: invalid or expired lease")
	}
	reply, err := m.exchange(ctx, map[string]any{"op": "lease", "session_id": e.SessionID, "runner_id": e.OwnerRunner, "epoch": e.Epoch, "expires_at_unix_ns": e.ExpiresAt.UnixNano(), "model_revision": m.expectedModel})
	if err != nil {
		return err
	}
	if !reply.Ready || reply.SessionID != e.SessionID || reply.RunnerID != e.OwnerRunner || reply.Epoch != e.Epoch || e.ExpiredAt(time.Now()) ||
		(m.expectedModel != "" && (reply.Binding != "sidecar" || reply.ModelRevision != m.expectedModel || reply.NativeSessionID == "")) {
		m.cancel()
		return errors.New("runnerlink: mismatched or expired readiness acknowledgement")
	}
	if m.expectedModel != "" {
		m.mu.Lock()
		changed := m.nativeSessionID != "" && m.nativeSessionID != reply.NativeSessionID
		if !changed {
			m.nativeSessionID = reply.NativeSessionID
		}
		m.mu.Unlock()
		if changed {
			m.cancel()
			return errors.New("runnerlink: native session changed during adoption")
		}
	}
	if reply.Binding == "sidecar" {
		m.pollOnce.Do(func() { go m.poll() })
	}
	return nil
}

// StopNative requires a matching engine-release acknowledgement. Only an independently
// authorized supervisor may call it; this operation grants no lease and emits no media.
func (m *ProcessMesh) StopNative(ctx context.Context, session, runner string, epoch uint64) error {
	if m.expectedModel == "" || epoch == 0 {
		return errors.New("runnerlink: real resident identity required")
	}
	reply, err := m.exchange(ctx, map[string]any{"op": "stop", "session_id": session, "runner_id": runner, "epoch": epoch, "model_revision": m.expectedModel})
	if err != nil {
		return err
	}
	m.mu.Lock()
	native := m.nativeSessionID
	m.mu.Unlock()
	if !reply.NativeStopped || reply.StopEpoch != epoch || reply.SessionID != session || reply.RunnerID != runner ||
		reply.ModelRevision != m.expectedModel || reply.Binding != "sidecar" || native == "" || reply.NativeSessionID != native {
		return errors.New("runnerlink: native stop acknowledgement unconfirmed")
	}
	return nil
}

func (m *ProcessMesh) poll() {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-m.lifetime.Done():
			return
		case <-m.done:
			return
		case <-ticker.C:
			if err := m.request(m.lifetime, map[string]any{"op": "poll"}); err != nil {
				m.cancel()
				return
			}
		}
	}
}

// Checkpoint asks the engine binding for actual export. The current pinned real
// binding refuses it. No transcript/fake state can be substituted on failure.
func (m *ProcessMesh) Checkpoint(ctx context.Context) ([]byte, error) {
	reply, err := m.exchange(ctx, map[string]any{"op": "checkpoint"})
	if err != nil {
		return nil, err
	}
	if reply.Checkpoint == "" || len(reply.Checkpoint) > 2<<20 {
		return nil, errors.New("runnerlink: engine did not export checkpoint state")
	}
	state, err := base64.StdEncoding.DecodeString(reply.Checkpoint)
	if err != nil {
		return nil, err
	}
	if len(state) == 0 || len(state) > 1<<20 {
		return nil, errors.New("runnerlink: checkpoint state size rejected")
	}
	return state, nil
}

// Tick requests a fenced usage record, consumed through the normal gateway ingest seam.
func (m *ProcessMesh) Tick(ctx context.Context) error {
	return m.request(ctx, map[string]any{"op": "tick"})
}

// Next returns child output without interpreting model payloads.
func (m *ProcessMesh) Next(ctx context.Context) (*sessionpb.Envelope, error) {
	select {
	case frame := <-m.out:
		return frame, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.done:
		return nil, ErrLinkClosed
	}
}

// Close stops and reaps the process.
func (m *ProcessMesh) Close() { m.cancel(); <-m.done; _ = m.in.Close() }

// Done closes after process exit and reap, allowing probes to reject dead execution.
func (m *ProcessMesh) Done() <-chan struct{} { return m.done }

var (
	ErrLinkClosed  = errors.New("gateway: mesh link closed")
	ErrMeshDropped = errors.New("gateway: mesh send dropped (saturated)")
)
