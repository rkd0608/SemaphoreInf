package agentrpc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
	"github.com/semaphoreinf/platform/pkg/runnerlink"
)

const maxMedia = 2 << 20

// MediaServer carries only already-running sessions. No media method may start a child.
type MediaServer struct {
	agentpb.UnimplementedAgentMediaServiceServer
	Runtime interface {
		Mesh(string) *runnerlink.ProcessMesh
		RelayFrame(context.Context, agent.ProcessSpec, *sessionpb.Envelope) error
		ConfirmEmission(context.Context, agent.ProcessSpec, *sessionpb.Envelope) error
		ClaimOutput(agent.ProcessSpec) error
	}
	Authority agentpb.LeaseAuthorityServiceClient
	AgentID   string
	mu        sync.Mutex
	watches   map[string]string
}

func (s *MediaServer) confirm(ctx context.Context, ref *agentpb.ExecutionRef) (*agentpb.ConfirmResponse, error) {
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := s.Authority.Confirm(bounded, &agentpb.ConfirmRequest{Operation: agentpb.Operation_OPERATION_STREAM, Execution: ref})
	if err != nil {
		return nil, status.Error(codes.Unavailable, "stream authority unavailable")
	}
	if c == nil || c.Execution == nil || c.AgentId != s.AgentID || c.Execution.SessionId != ref.SessionId || c.Execution.RunnerId != ref.RunnerId || c.Execution.ModelRevision != ref.ModelRevision || c.Execution.LeaseEpoch < ref.LeaseEpoch || !allowed(agentpb.Operation_OPERATION_STREAM, c.SessionStatus, !time.Now().Before(time.Unix(0, c.ExpiresAtUnixNano))) {
		return nil, status.Error(codes.FailedPrecondition, "stream authority rejected")
	}
	return c, nil
}

func (s *MediaServer) Relay(ctx context.Context, req *agentpb.RelayRequest) (*agentpb.RelayResponse, error) {
	return s.relay(ctx, req, false)
}

func (s *MediaServer) ConfirmEmission(ctx context.Context, req *agentpb.ConfirmEmissionRequest) (*agentpb.ConfirmEmissionResponse, error) {
	if req.GetEnvelope().GetSeq() == 0 {
		return nil, status.Error(codes.InvalidArgument, "stamped emission required")
	}
	reply, err := s.relay(ctx, &agentpb.RelayRequest{Execution: req.Execution, Envelope: req.Envelope, AttachmentId: req.AttachmentId}, true)
	if err != nil {
		return nil, err
	}
	return &agentpb.ConfirmEmissionResponse{Disposition: reply.Disposition}, nil
}

func (s *MediaServer) relay(ctx context.Context, req *agentpb.RelayRequest, receipt bool) (*agentpb.RelayResponse, error) {
	if req == nil || !valid(req.Execution, agentpb.Operation_OPERATION_STREAM) || req.Envelope == nil || req.Envelope.SessionId != req.Execution.SessionId || req.Envelope.LeaseEpoch != req.Execution.LeaseEpoch || len(req.AttachmentId) != 32 {
		return nil, status.Error(codes.InvalidArgument, "invalid relay")
	}
	s.mu.Lock()
	attached := s.watches[req.Execution.SessionId] == req.AttachmentId
	s.mu.Unlock()
	if !attached {
		return nil, status.Error(codes.FailedPrecondition, "stream attachment unavailable")
	}
	c, err := s.confirm(ctx, req.Execution)
	if err != nil {
		return nil, err
	}
	if c.Execution.LeaseEpoch != req.Envelope.LeaseEpoch || c.SessionStatus != "ACTIVE" {
		return &agentpb.RelayResponse{Disposition: agentpb.RelayDisposition_RELAY_DISPOSITION_FENCED}, nil
	}
	mesh := s.Runtime.Mesh(req.Execution.SessionId)
	if mesh == nil {
		return nil, status.Error(codes.FailedPrecondition, "runner unavailable")
	}
	spec := agent.ProcessSpec{SessionID: req.Execution.SessionId, RunnerID: req.Execution.RunnerId, ModelRevision: req.Execution.ModelRevision, LeaseEpoch: req.Execution.LeaseEpoch}
	if receipt {
		err = s.Runtime.ConfirmEmission(ctx, spec, req.Envelope)
	} else {
		err = s.Runtime.RelayFrame(ctx, spec, req.Envelope)
	}
	if errors.Is(err, directory.ErrNotOwner) {
		return &agentpb.RelayResponse{Disposition: agentpb.RelayDisposition_RELAY_DISPOSITION_FENCED}, nil
	}
	if err != nil {
		return nil, status.Error(codes.Aborted, "runner relay unconfirmed")
	}
	return &agentpb.RelayResponse{Disposition: agentpb.RelayDisposition_RELAY_DISPOSITION_ACCEPTED}, nil
}

func (s *MediaServer) Watch(req *agentpb.WatchRequest, stream grpc.ServerStreamingServer[agentpb.WatchResponse]) error {
	if req == nil || !valid(req.Execution, agentpb.Operation_OPERATION_STREAM) || proto.Size(req) > 64<<10 {
		return status.Error(codes.InvalidArgument, "invalid subscription")
	}
	ref := req.Execution
	c, err := s.confirm(stream.Context(), ref)
	if err != nil {
		return err
	}
	if c.Execution.LeaseEpoch != ref.LeaseEpoch || c.SessionStatus != "ACTIVE" {
		return status.Error(codes.FailedPrecondition, "subscription requires current active owner")
	}
	mesh := s.Runtime.Mesh(ref.SessionId)
	if mesh == nil {
		return status.Error(codes.FailedPrecondition, "runner unavailable")
	}
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		return status.Error(codes.Internal, "attachment unavailable")
	}
	attachment := hex.EncodeToString(nonce)
	s.mu.Lock()
	if s.watches == nil {
		s.watches = map[string]string{}
	}
	if s.watches[ref.SessionId] != "" || len(s.watches) >= 16 {
		s.mu.Unlock()
		return status.Error(codes.ResourceExhausted, "subscription capacity unavailable")
	}
	spec := agent.ProcessSpec{SessionID: ref.SessionId, RunnerID: ref.RunnerId, ModelRevision: ref.ModelRevision, LeaseEpoch: ref.LeaseEpoch}
	if err = s.Runtime.ClaimOutput(spec); err != nil {
		s.mu.Unlock()
		return status.Error(codes.DataLoss, "resident output history unavailable; recovery required")
	}
	s.watches[ref.SessionId] = attachment
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.watches, ref.SessionId); s.mu.Unlock() }()
	if err = stream.SendHeader(metadata.Pairs("sema-stream", "1", "sema-attachment", attachment)); err != nil {
		return err
	}
	var sequence uint64
	for {
		poll, cancel := context.WithTimeout(stream.Context(), time.Second)
		frame, readErr := mesh.Next(poll)
		cancel()
		if readErr != nil {
			if stream.Context().Err() != nil {
				return stream.Context().Err()
			}
			if readErr == context.DeadlineExceeded {
				if _, err = s.confirm(stream.Context(), ref); err != nil {
					return err
				}
				continue
			}
			return status.Error(codes.Unavailable, "runner output unavailable")
		}
		if frame == nil || frame.SessionId != ref.SessionId || frame.LeaseEpoch == 0 || frame.Seq != 0 || frame.SessionClockNs != 0 || proto.Size(frame) > maxMedia-1024 {
			return status.Error(codes.DataLoss, "invalid runner envelope")
		}
		currentRef := proto.Clone(ref).(*agentpb.ExecutionRef)
		currentRef.LeaseEpoch = frame.LeaseEpoch
		c, err = s.confirm(stream.Context(), currentRef)
		if err != nil {
			return err
		}
		if frame.LeaseEpoch < c.Execution.LeaseEpoch {
			continue
		} // authoritatively fenced, never delivered
		// Same-epoch output cannot pass a handoff until its ready ACK is committed.
		deadline := time.Now().Add(4 * time.Second)
		for c.SessionStatus == "RECOVERING" {
			if !time.Now().Before(deadline) {
				return status.Error(codes.DeadlineExceeded, "resident handoff incomplete")
			}
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-stream.Context().Done():
				timer.Stop()
				return stream.Context().Err()
			case <-timer.C:
			}
			c, err = s.confirm(stream.Context(), currentRef)
			if err != nil {
				return err
			}
		}
		if frame.LeaseEpoch != c.Execution.LeaseEpoch {
			continue
		}
		sequence++
		result := make(chan error, 1)
		go func(reply *agentpb.WatchResponse) { result <- stream.Send(reply) }(&agentpb.WatchResponse{StreamSeq: sequence, Envelope: frame})
		timer := time.NewTimer(4 * time.Second)
		select {
		case err = <-result:
			timer.Stop()
			if err != nil {
				return err
			}
		case <-stream.Context().Done():
			timer.Stop()
			return stream.Context().Err()
		case <-timer.C:
			return status.Error(codes.DeadlineExceeded, "output consumer stalled")
		}
	}
}
