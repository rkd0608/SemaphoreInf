package agentrpc

import (
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

var (
	ErrStreamGap    = errors.New("agentrpc: media stream gap; recovery required")
	ErrStreamClosed = errors.New("agentrpc: media attachment closed")
	ErrFrameFenced  = errors.New("agentrpc: media frame fenced")
)

type RemoteMesh struct {
	client     agentpb.AgentMediaServiceClient
	spec       agent.ProcessSpec
	attachment string
	ctx        context.Context
	cancel     context.CancelFunc
	out        chan *sessionpb.Envelope
	done       chan struct{}
	sendMu     sync.Mutex
	mu         sync.Mutex
	err        error
}

func (m *RemoteMesh) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == nil {
		m.err = err
		close(m.done)
		m.cancel()
		for {
			select {
			case <-m.out:
			default:
				return
			}
		}
	}
}
func (m *RemoteMesh) Err() error { m.mu.Lock(); defer m.mu.Unlock(); return m.err }
func (m *RemoteMesh) Close()     { m.fail(ErrStreamClosed) }
func (m *RemoteMesh) read(stream grpc.ServerStreamingClient[agentpb.WatchResponse]) {
	var expected uint64 = 1
	for {
		reply, err := stream.Recv()
		if err != nil {
			if m.ctx.Err() != nil {
				m.Close()
			} else {
				m.fail(ErrStreamGap)
			}
			return
		}
		if reply == nil || reply.StreamSeq != expected || reply.Envelope == nil || reply.Envelope.SessionId != m.spec.SessionID || reply.Envelope.LeaseEpoch == 0 || reply.Envelope.Seq != 0 || proto.Size(reply) > maxMedia {
			m.fail(ErrStreamGap)
			return
		}
		expected++
		overflow := false
		m.mu.Lock()
		if m.err == nil {
			select {
			case m.out <- reply.Envelope:
			default:
				overflow = true
			}
		}
		terminal := m.err != nil
		m.mu.Unlock()
		if terminal {
			return
		}
		if overflow {
			m.fail(ErrStreamGap)
			return
		}
	}
}

func (m *RemoteMesh) Next(ctx context.Context) (*sessionpb.Envelope, error) {
	if err := m.Err(); err != nil {
		return nil, err
	}
	select {
	case <-m.done:
		return nil, m.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	case frame := <-m.out:
		if err := m.Err(); err != nil {
			return nil, err
		}
		return frame, nil
	}
}

func (m *RemoteMesh) Send(ctx context.Context, frame *sessionpb.Envelope) error {
	return m.relay(ctx, frame, false)
}

func (m *RemoteMesh) ConfirmEmission(ctx context.Context, frame *sessionpb.Envelope) error {
	if frame == nil || frame.Seq == 0 {
		return errors.New("agentrpc: stamped emission required")
	}
	return m.relay(ctx, frame, true)
}

func (m *RemoteMesh) relay(ctx context.Context, frame *sessionpb.Envelope, receipt bool) error {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	if err := m.Err(); err != nil {
		return err
	}
	if frame == nil || frame.SessionId != m.spec.SessionID || frame.LeaseEpoch == 0 || proto.Size(frame) > maxMedia-1024 {
		return errors.New("agentrpc: invalid outgoing envelope")
	}
	bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req := &agentpb.RelayRequest{Execution: &agentpb.ExecutionRef{SessionId: m.spec.SessionID, RunnerId: m.spec.RunnerID, ModelRevision: m.spec.ModelRevision, LeaseEpoch: frame.LeaseEpoch}, Envelope: frame, AttachmentId: m.attachment}
	var reply *agentpb.RelayResponse
	var err error
	if receipt {
		confirmed, confirmationErr := m.client.ConfirmEmission(bounded, &agentpb.ConfirmEmissionRequest{Execution: req.Execution, Envelope: req.Envelope, AttachmentId: req.AttachmentId}, grpc.MaxCallSendMsgSize(maxMedia))
		err = confirmationErr
		if confirmed != nil {
			reply = &agentpb.RelayResponse{Disposition: confirmed.Disposition}
		}
	} else {
		reply, err = m.client.Relay(bounded, req, grpc.MaxCallSendMsgSize(maxMedia))
	}
	if err != nil {
		m.fail(ErrStreamGap)
		return ErrStreamGap
	}
	if err = m.Err(); err != nil {
		return err
	}
	if reply == nil {
		m.fail(ErrStreamGap)
		return ErrStreamGap
	}
	switch reply.Disposition {
	case agentpb.RelayDisposition_RELAY_DISPOSITION_ACCEPTED:
		return nil
	case agentpb.RelayDisposition_RELAY_DISPOSITION_FENCED:
		return ErrFrameFenced
	default:
		m.fail(ErrStreamGap)
		return ErrStreamGap
	}
}

func (r *RuntimeClient) OpenMesh(lifetime, ctx context.Context, spec agent.ProcessSpec) (*RemoteMesh, error) {
	r.mediaMu.Lock()
	defer r.mediaMu.Unlock()
	if old := r.media[spec.SessionID]; old != nil {
		if old.spec.RunnerID != spec.RunnerID || old.spec.ModelRevision != spec.ModelRevision {
			return nil, errors.New("agentrpc: resident identity changed")
		}
		if err := old.Err(); err != nil {
			return nil, err
		}
		return old, nil
	}
	if r.Media == nil {
		return nil, errors.New("agentrpc: media client unavailable")
	}
	streamCtx, cancel := context.WithCancel(lifetime)
	// Even an uncertain initial subscription is terminal for this attachment: the server
	// may have consumed output before its header/reply was lost.
	mesh := &RemoteMesh{client: r.Media, spec: spec, ctx: streamCtx, cancel: cancel, out: make(chan *sessionpb.Envelope, 32), done: make(chan struct{})}
	if r.media == nil {
		r.media = map[string]*RemoteMesh{}
	}
	r.media[spec.SessionID] = mesh

	stream, err := r.Media.Watch(streamCtx, &agentpb.WatchRequest{Execution: &agentpb.ExecutionRef{SessionId: spec.SessionID, RunnerId: spec.RunnerID, ModelRevision: spec.ModelRevision, LeaseEpoch: spec.LeaseEpoch}})
	if err != nil {
		mesh.fail(ErrStreamGap)
		return nil, err
	}
	type headerResult struct {
		md  metadata.MD
		err error
	}
	header := make(chan headerResult, 1)
	go func() { md, err := stream.Header(); header <- headerResult{md: md, err: err} }()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	var result headerResult
	select {
	case result = <-header:
	case <-ctx.Done():
		mesh.fail(ErrStreamGap)
		return nil, ctx.Err()
	case <-timer.C:
		mesh.fail(ErrStreamGap)
		return nil, ErrStreamGap
	}
	attachments := result.md.Get("sema-attachment")
	if result.err != nil || len(result.md.Get("sema-stream")) != 1 || result.md.Get("sema-stream")[0] != "1" || len(attachments) != 1 || len(attachments[0]) != 32 {
		mesh.fail(ErrStreamGap)
		return nil, ErrStreamGap
	}
	mesh.attachment = attachments[0]
	go mesh.read(stream)
	return mesh, nil
}

func (r *RuntimeClient) mediaHealth(id string) error {
	r.mediaMu.Lock()
	defer r.mediaMu.Unlock()
	if m := r.media[id]; m != nil {
		return m.Err()
	}
	return nil
}

func (r *RuntimeClient) closeMedia(id string) {
	r.mediaMu.Lock()
	defer r.mediaMu.Unlock()
	if m := r.media[id]; m != nil {
		m.Close()
	}
}

func (r *RuntimeClient) Close() {
	r.mediaMu.Lock()
	defer r.mediaMu.Unlock()
	for _, m := range r.media {
		m.Close()
	}
}

func (r *RuntimeClient) forgetMedia(id string) {
	r.mediaMu.Lock()
	defer r.mediaMu.Unlock()
	delete(r.media, id)
}
