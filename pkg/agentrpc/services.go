package agentrpc

import (
	"context"
	"math"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

type Authority interface {
	AgentSession(context.Context, string, string) (directory.ManagedSession, error)
	Current(context.Context, string) (directory.Epoch, error)
}
type LeaseServer struct {
	agentpb.UnimplementedLeaseAuthorityServiceServer
	Authority Authority
	AgentID   string // bound to the only agent certificate URI admitted by this server
	Now       func() time.Time
}

func valid(ref *agentpb.ExecutionRef, op agentpb.Operation) bool {
	return ref != nil && ref.SessionId != "" && len(ref.SessionId) <= 96 && ref.RunnerId != "" && len(ref.RunnerId) <= 128 && ref.ModelRevision != "" && len(ref.ModelRevision) <= 256 && ref.LeaseEpoch > 0 && ref.LeaseEpoch <= math.MaxInt64 && op >= agentpb.Operation_OPERATION_READY && op <= agentpb.Operation_OPERATION_STREAM
}

func allowed(op agentpb.Operation, state string, expired bool) bool {
	if state == "CLOSED" {
		return false
	}
	if op == agentpb.Operation_OPERATION_STOP {
		return state == "DRAINING" || (expired && (state == "RESERVED" || state == "ACTIVE" || state == "RECOVERING"))
	}
	if expired {
		return false
	}
	switch op {
	case agentpb.Operation_OPERATION_STREAM:
		return state == "ACTIVE" || state == "RECOVERING"
	case agentpb.Operation_OPERATION_READY:
		return state == "RESERVED"
	case agentpb.Operation_OPERATION_ADOPT, agentpb.Operation_OPERATION_PUBLISH_LEASE:
		return state == "ACTIVE" || state == "RESERVED"
	case agentpb.Operation_OPERATION_REBIND:
		return state == "RECOVERING" || state == "ACTIVE"
	default:
		return false
	}
}

func (s *LeaseServer) Confirm(ctx context.Context, req *agentpb.ConfirmRequest) (*agentpb.ConfirmResponse, error) {
	if !valid(req.GetExecution(), req.GetOperation()) {
		return nil, status.Error(codes.InvalidArgument, "invalid execution reference")
	}
	ref := req.Execution
	session, err := s.Authority.AgentSession(ctx, s.AgentID, ref.SessionId)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "authority unavailable or owner rejected")
	}
	e, err := s.Authority.Current(ctx, ref.SessionId)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "authority unavailable or owner rejected")
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	epochOK := e.Epoch == ref.LeaseEpoch || (req.Operation == agentpb.Operation_OPERATION_STREAM && ref.LeaseEpoch <= e.Epoch)
	if !epochOK || e.OwnerAgent != s.AgentID || e.OwnerRunner != ref.RunnerId || session.Intent.Request.ModelRevision != ref.ModelRevision || !allowed(req.Operation, session.Status, e.ExpiredAt(now)) {
		return nil, status.Error(codes.FailedPrecondition, "execution not authorized")
	}
	granted := proto.Clone(ref).(*agentpb.ExecutionRef)
	granted.LeaseEpoch = e.Epoch
	return &agentpb.ConfirmResponse{Execution: granted, AgentId: s.AgentID, LeasedAtUnixNano: e.LeasedAt.UnixNano(), ExpiresAtUnixNano: e.ExpiresAt.UnixNano(), SessionStatus: session.Status}, nil
}

type residentRuntime interface {
	agent.ManagedRuntime
	agent.ActiveAdopter
	agent.LeasePublisher
	Rebind(context.Context, agent.ProcessSpec, directory.Epoch) error
}
type AgentServer struct {
	agentpb.UnimplementedAgentControlServiceServer
	Runtime   residentRuntime
	Authority agentpb.LeaseAuthorityServiceClient
	AgentID   string
}

func (s *AgentServer) Execute(ctx context.Context, req *agentpb.ExecuteRequest) (*agentpb.ExecuteResponse, error) {
	if !valid(req.GetExecution(), req.GetOperation()) || req.GetOperation() == agentpb.Operation_OPERATION_STREAM {
		return nil, status.Error(codes.InvalidArgument, "invalid execution reference")
	}
	confirmed, err := s.Authority.Confirm(ctx, &agentpb.ConfirmRequest{Operation: req.Operation, Execution: req.Execution})
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "lease confirmation failed")
	}
	if confirmed == nil || !proto.Equal(confirmed.Execution, req.Execution) || confirmed.AgentId != s.AgentID || !allowed(req.Operation, confirmed.SessionStatus, !time.Now().Before(time.Unix(0, confirmed.ExpiresAtUnixNano))) {
		return nil, status.Error(codes.FailedPrecondition, "lease confirmation rejected")
	}
	ref := req.Execution
	spec := agent.ProcessSpec{SessionID: ref.SessionId, RunnerID: ref.RunnerId, ModelRevision: ref.ModelRevision, LeaseEpoch: ref.LeaseEpoch}
	e := directory.Epoch{SessionID: ref.SessionId, OwnerRunner: ref.RunnerId, OwnerAgent: s.AgentID, Epoch: ref.LeaseEpoch, LeasedAt: time.Unix(0, confirmed.LeasedAtUnixNano), ExpiresAt: time.Unix(0, confirmed.ExpiresAtUnixNano)}
	switch req.Operation {
	case agentpb.Operation_OPERATION_READY:
		err = s.Runtime.EnsureReady(ctx, spec, e)
	case agentpb.Operation_OPERATION_ADOPT:
		err = s.Runtime.AdoptOnly(ctx, spec, e)
	case agentpb.Operation_OPERATION_PUBLISH_LEASE:
		err = s.Runtime.PublishLease(ctx, spec, e)
	case agentpb.Operation_OPERATION_REBIND:
		err = s.Runtime.Rebind(ctx, spec, e)
	case agentpb.Operation_OPERATION_STOP:
		err = s.Runtime.Stop(ctx, spec)
	}
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "agent operation incomplete")
	}
	return &agentpb.ExecuteResponse{}, nil
}

// RuntimeClient implements only lifecycle seams; it does not pretend to expose a local Mesh.
type RuntimeClient struct {
	Client  agentpb.AgentControlServiceClient
	Media   agentpb.AgentMediaServiceClient
	mediaMu sync.Mutex
	media   map[string]*RemoteMesh
}

func (r *RuntimeClient) call(ctx context.Context, op agentpb.Operation, spec agent.ProcessSpec) error {
	bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err := r.Client.Execute(bounded, &agentpb.ExecuteRequest{Operation: op, Execution: &agentpb.ExecutionRef{SessionId: spec.SessionID, RunnerId: spec.RunnerID, ModelRevision: spec.ModelRevision, LeaseEpoch: spec.LeaseEpoch}}, grpc.MaxCallSendMsgSize(64<<10), grpc.MaxCallRecvMsgSize(64<<10))
	return err
}

func (r *RuntimeClient) EnsureReady(ctx context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	return r.call(ctx, agentpb.Operation_OPERATION_READY, s)
}

func (r *RuntimeClient) AdoptOnly(ctx context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	if err := r.mediaHealth(s.SessionID); err != nil {
		return err
	}
	return r.call(ctx, agentpb.Operation_OPERATION_ADOPT, s)
}

func (r *RuntimeClient) PublishLease(ctx context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	return r.call(ctx, agentpb.Operation_OPERATION_PUBLISH_LEASE, s)
}

func (r *RuntimeClient) Rebind(ctx context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	if err := r.mediaHealth(s.SessionID); err != nil {
		return err
	}
	if err := r.call(ctx, agentpb.Operation_OPERATION_REBIND, s); err != nil {
		return err
	}
	return r.mediaHealth(s.SessionID)
}

func (r *RuntimeClient) Stop(ctx context.Context, s agent.ProcessSpec) error {
	r.closeMedia(s.SessionID)
	if err := r.call(ctx, agentpb.Operation_OPERATION_STOP, s); err != nil {
		return err
	}
	r.forgetMedia(s.SessionID)
	return nil
}
