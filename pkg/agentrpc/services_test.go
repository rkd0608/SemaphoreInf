package agentrpc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

type confirmationFake struct {
	response *agentpb.ConfirmResponse
	err      error
}

func (c *confirmationFake) Confirm(context.Context, *agentpb.ConfirmRequest, ...grpc.CallOption) (*agentpb.ConfirmResponse, error) {
	return c.response, c.err
}

func TestAgentRejectsUnconfirmedOperations(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	for _, name := range []string{"nil_request", "invalid_operation", "nil_confirmation", "confirmation_error", "wrong_ref", "wrong_agent", "expired", "wrong_state", "runtime_error"} {
		t.Run(name, func(t *testing.T) {
			runtime := &runtimeFake{}
			response := &agentpb.ConfirmResponse{Execution: reference(), AgentId: "a", SessionStatus: "ACTIVE", LeasedAtUnixNano: now.UnixNano(), ExpiresAtUnixNano: now.Add(time.Second).UnixNano()}
			confirm := &confirmationFake{response: response}
			req := &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()}
			switch name {
			case "nil_request":
				req = nil
			case "invalid_operation":
				req.Operation = agentpb.Operation_OPERATION_UNSPECIFIED
			case "nil_confirmation":
				confirm.response = nil
			case "confirmation_error":
				confirm.err = errors.New("sensitive authority error")
			case "wrong_ref":
				response.Execution.RunnerId = "different"
			case "wrong_agent":
				response.AgentId = "other"
			case "expired":
				response.ExpiresAtUnixNano = now.Add(-time.Second).UnixNano()
			case "wrong_state":
				response.SessionStatus = "DRAINING"
			case "runtime_error":
				runtime.err = errors.New("sensitive process path")
			}
			server := &AgentServer{Runtime: runtime, Authority: confirm, AgentID: "a"}
			if _, err := server.Execute(ctx, req); err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("invalid confirmation executed", err)
			}
			if name != "runtime_error" && runtime.calls.Load() != 0 {
				t.Fatal("unconfirmed operation reached runtime")
			}
		})
	}
}

func TestLeasePolicyDoesNotTrustRequest(t *testing.T) {
	now := time.Now()
	a := &fakeAuthority{state: "ACTIVE", agent: "a", epoch: directory.Epoch{SessionID: "s", OwnerAgent: "a", OwnerRunner: "r", Epoch: 1, LeasedAt: now, ExpiresAt: now.Add(time.Second)}}
	server := &LeaseServer{Authority: a, AgentID: "a", Now: func() time.Time { return now }}
	if _, err := server.Confirm(context.Background(), nil); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	for _, change := range []func(*agentpb.ExecutionRef){func(r *agentpb.ExecutionRef) { r.RunnerId = "wrong" }, func(r *agentpb.ExecutionRef) { r.ModelRevision = "wrong" }, func(r *agentpb.ExecutionRef) { r.LeaseEpoch = 2 }, func(r *agentpb.ExecutionRef) { r.SessionId = strings.Repeat("x", 97) }} {
		ref := reference()
		change(ref)
		_, err := server.Confirm(context.Background(), &agentpb.ConfirmRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: ref})
		if err == nil {
			t.Fatal("forged ref accepted")
		}
	}
	for _, op := range []agentpb.Operation{agentpb.Operation_OPERATION_READY, agentpb.Operation_OPERATION_ADOPT, agentpb.Operation_OPERATION_PUBLISH_LEASE, agentpb.Operation_OPERATION_REBIND} {
		if allowed(op, "ACTIVE", true) {
			t.Fatal("expired execution authorized")
		}
	}
	if !allowed(agentpb.Operation_OPERATION_STOP, "ACTIVE", true) || allowed(agentpb.Operation_OPERATION_STOP, "CLOSED", true) || allowed(agentpb.Operation_OPERATION_STOP, "UNKNOWN", true) {
		t.Fatal("stop policy")
	}
	if allowed(agentpb.Operation_OPERATION_UNSPECIFIED, "ACTIVE", false) {
		t.Fatal("unspecified operation allowed")
	}
	a.err = errors.New("private state")
	if _, err := server.Confirm(context.Background(), &agentpb.ConfirmRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()}); err == nil {
		t.Fatal("authority failure")
	}
}
