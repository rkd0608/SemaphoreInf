package agentrpc

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/internal/testpki"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

const (
	cpURI    = "spiffe://semaphore.local/control-plane/cp"
	agentURI = "spiffe://semaphore.local/agent/a"
)

type fakeAuthority struct {
	mu    sync.RWMutex
	state string
	epoch directory.Epoch
	err   error
	agent string
	wait  bool
}

func (a *fakeAuthority) AgentSession(ctx context.Context, who, _ string) (directory.ManagedSession, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.wait {
		<-ctx.Done()
		return directory.ManagedSession{}, ctx.Err()
	}
	if who != a.agent {
		return directory.ManagedSession{}, directory.ErrNotOwner
	}
	return directory.ManagedSession{Status: a.state, Intent: directory.ActivationIntent{Request: directory.ActivationRequest{ModelRevision: "fake@1"}}}, a.err
}

func (a *fakeAuthority) Current(context.Context, string) (directory.Epoch, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.epoch, a.err
}

type runtimeFake struct {
	calls atomic.Int32
	err   error
}

func (r *runtimeFake) EnsureReady(context.Context, agent.ProcessSpec, directory.Epoch) error {
	r.calls.Add(1)
	return r.err
}

func (r *runtimeFake) AdoptOnly(ctx context.Context, s agent.ProcessSpec, e directory.Epoch) error {
	return r.EnsureReady(ctx, s, e)
}

func (r *runtimeFake) PublishLease(ctx context.Context, s agent.ProcessSpec, e directory.Epoch) error {
	return r.EnsureReady(ctx, s, e)
}

func (r *runtimeFake) Rebind(ctx context.Context, s agent.ProcessSpec, e directory.Epoch) error {
	return r.EnsureReady(ctx, s, e)
}

func (r *runtimeFake) Stop(ctx context.Context, s agent.ProcessSpec) error {
	return r.EnsureReady(ctx, s, directory.Epoch{})
}

func startServer(t *testing.T, cfg *tls.Config, uri string, register func(*grpc.Server)) (string, *grpc.Server) {
	t.Helper()
	s, err := Server(cfg, uri)
	if err != nil {
		t.Fatal(err)
	}
	register(s)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { s.Stop(); _ = l.Close() })
	return l.Addr().String(), s
}

func reference() *agentpb.ExecutionRef {
	return &agentpb.ExecutionRef{SessionId: "s", RunnerId: "r", ModelRevision: "fake@1", LeaseEpoch: 1}
}

func TestMutualTLSAndIndependentLeaseConfirmation(t *testing.T) {
	ca := testpki.New(t)
	cp, worker := ca.Leaf(t, cpURI), ca.Leaf(t, agentURI)
	authority := &fakeAuthority{state: "RESERVED", agent: "a", epoch: directory.Epoch{SessionID: "s", OwnerAgent: "a", OwnerRunner: "r", Epoch: 1, LeasedAt: time.Now(), ExpiresAt: time.Now().Add(20 * time.Second)}}
	authorityAddr, authorityServer := startServer(t, cp.Config, agentURI, func(s *grpc.Server) {
		agentpb.RegisterLeaseAuthorityServiceServer(s, &LeaseServer{Authority: authority, AgentID: "a"})
	})
	back, err := Client(authorityAddr, worker.Config, cpURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Close() }()
	runtime := &runtimeFake{}
	addr, agentServer := startServer(t, worker.Config, cpURI, func(s *grpc.Server) {
		agentpb.RegisterAgentControlServiceServer(s, &AgentServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(back), AgentID: "a"})
	})
	forward, err := Client(addr, cp.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = forward.Close() }()
	client := &RuntimeClient{Client: agentpb.NewAgentControlServiceClient(forward)}
	spec := agent.ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: "fake@1", LeaseEpoch: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = client.EnsureReady(ctx, spec, directory.Epoch{}); err != nil {
		t.Fatal(err)
	}
	// A supplied expiry/ownership is ignored; every operation is independently confirmed.
	if runtime.calls.Load() != 1 {
		t.Fatal("missing operation")
	}
	for _, tc := range []struct {
		state string
		call  func(context.Context, agent.ProcessSpec, directory.Epoch) error
	}{{"ACTIVE", client.AdoptOnly}, {"ACTIVE", client.PublishLease}, {"RECOVERING", client.Rebind}, {"DRAINING", func(ctx context.Context, s agent.ProcessSpec, _ directory.Epoch) error { return client.Stop(ctx, s) }}} {
		authority.mu.Lock()
		authority.state = tc.state
		authority.mu.Unlock()
		if err = tc.call(ctx, spec, authority.epoch); err != nil {
			t.Fatal(err)
		}
	}
	calls := runtime.calls.Load()
	authority.mu.Lock()
	authority.state = "ACTIVE"
	authority.mu.Unlock()
	wrong := spec
	wrong.LeaseEpoch = 2
	if err = client.AdoptOnly(ctx, wrong, authority.epoch); err == nil {
		t.Fatal("forged epoch accepted")
	}
	wrong = spec
	wrong.ModelRevision = "other"
	if err = client.AdoptOnly(ctx, wrong, authority.epoch); err == nil {
		t.Fatal("forged model accepted")
	}
	if runtime.calls.Load() != calls {
		t.Fatal("unauthorized command reached runtime")
	}
	authority.mu.Lock()
	authority.err = errors.New("sensitive database detail")
	authority.mu.Unlock()
	if err = client.AdoptOnly(ctx, spec, authority.epoch); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	authority.mu.Lock()
	authority.err = nil
	authority.mu.Unlock()
	// A valid CA-signed certificate in the wrong role must fail before execution.
	wrongRole, err := Client(addr, worker.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wrongRole.Close() }()
	_, err = agentpb.NewAgentControlServiceClient(wrongRole).Execute(ctx, &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatal("wrong role accepted", err)
	}
	wrongServer, err := Client(addr, cp.Config, cpURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wrongServer.Close() }()
	_, err = agentpb.NewAgentControlServiceClient(wrongServer).Execute(ctx, &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()})
	if err == nil {
		t.Fatal("wrong server identity")
	}
	noCert := cp.Config.Clone()
	noCert.Certificates = nil
	raw, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(noCert)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	_, err = agentpb.NewAgentControlServiceClient(raw).Execute(ctx, &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()})
	if err == nil {
		t.Fatal("missing certificate accepted")
	}
	otherCA := testpki.New(t)
	untrusted := otherCA.Leaf(t, cpURI)
	untrusted.Config.RootCAs = cp.Config.RootCAs
	untrustedConn, err := Client(addr, untrusted.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = untrustedConn.Close() }()
	_, err = agentpb.NewAgentControlServiceClient(untrustedConn).Execute(ctx, &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: reference()})
	if err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	if runtime.calls.Load() != calls {
		t.Fatal("invalid peer reached execution")
	}
	authority.mu.Lock()
	authority.wait = true
	authority.mu.Unlock()
	short, cancelShort := context.WithTimeout(ctx, 30*time.Millisecond)
	if err = client.AdoptOnly(short, spec, authority.epoch); err == nil {
		t.Fatal("authority ignored deadline")
	}
	cancelShort()
	authority.mu.Lock()
	authority.wait = false
	authority.mu.Unlock()
	if runtime.calls.Load() != calls {
		t.Fatal("timed-out confirmation reached execution")
	}
	huge := reference()
	huge.ModelRevision = strings.Repeat("x", 128<<10)
	_, err = agentpb.NewAgentControlServiceClient(forward).Execute(ctx, &agentpb.ExecuteRequest{Operation: agentpb.Operation_OPERATION_ADOPT, Execution: huge})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatal("RPC size bound not enforced", err)
	}
	authorityServer.Stop()
	if err = client.AdoptOnly(ctx, spec, authority.epoch); err == nil {
		t.Fatal("authority disconnect confirmed lease")
	}
	agentServer.Stop()
	if err = client.Stop(ctx, spec); err == nil {
		t.Fatal("agent disconnect confirmed stop")
	}
}

func TestLocalTLSConfiguration(t *testing.T) {
	ca := testpki.New(t)
	identity := ca.Leaf(t, cpURI)
	dir := t.TempDir()
	cert, key, root := identity.Write(t, dir)
	if _, err := LoadTLS(cert, key, root); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTLS("missing", key, root); err == nil {
		t.Fatal("bad identity")
	}
	if _, err := LoadTLS(cert, key, "missing"); err == nil {
		t.Fatal("missing CA")
	}
	bad := filepath.Join(dir, "bad-ca")
	if err := os.WriteFile(bad, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTLS(cert, key, bad); err == nil {
		t.Fatal("bad CA")
	}
	if _, err := Server(nil, cpURI); err == nil {
		t.Fatal("nil TLS")
	}
	if _, err := Client("127.0.0.1:1", nil, cpURI); err == nil {
		t.Fatal("nil client TLS")
	}
	insecure := identity.Config.Clone()
	insecure.InsecureSkipVerify = true
	if _, err := Server(insecure, cpURI); err == nil {
		t.Fatal("insecure server")
	}
	if _, err := Client("127.0.0.1:1", insecure, cpURI); err == nil {
		t.Fatal("insecure client")
	}
	if _, err := Server(identity.Config, "not-uri"); err == nil {
		t.Fatal("invalid role")
	}
	for _, addr := range []string{"0.0.0.0:1", "localhost:1", "bad"} {
		if RequireLoopback(addr) == nil {
			t.Fatal("unqualified listener accepted", addr)
		}
	}
	if err := RequireLoopback("127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
}
