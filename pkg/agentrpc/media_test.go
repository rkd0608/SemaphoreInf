package agentrpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/internal/testpki"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func TestAuthenticatedMediaAndResidentEpoch(t *testing.T) {
	python := os.Getenv("SEMA_TEST_PYTHON")
	if python == "" {
		t.Skip("Python required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ca := testpki.New(t)
	cp, worker := ca.Leaf(t, cpURI), ca.Leaf(t, agentURI)
	e := directory.Epoch{SessionID: "s", OwnerAgent: "a", OwnerRunner: "r", Epoch: 1, LeasedAt: time.Now(), ExpiresAt: time.Now().Add(20 * time.Second)}
	authority := &fakeAuthority{agent: "a", state: "ACTIVE", epoch: e}
	addr, _ := startServer(t, cp.Config, agentURI, func(s *grpc.Server) {
		agentpb.RegisterLeaseAuthorityServiceServer(s, &LeaseServer{Authority: authority, AgentID: "a"})
	})
	back, err := Client(addr, worker.Config, cpURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Close() }()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	snapshots := t.TempDir()
	runtime := &agent.PythonRuntime{Lifetime: ctx, Absent: func(context.Context, agent.ProcessSpec, directory.Epoch) error { return nil }, Command: func(s agent.ProcessSpec) (string, []string, []string) {
		return python, []string{"-m", "semaphore_runner.testing", "--fake", "--session", s.SessionID, "--runner", s.RunnerID, "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", snapshots}, append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	}}
	defer runtime.Close()
	spec := agent.ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: "fake@1", LeaseEpoch: 1}
	if err = runtime.EnsureReady(ctx, spec, e); err != nil {
		t.Fatal(err)
	}
	mediaServer := &MediaServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(back), AgentID: "a"}
	address, agentServer := startServer(t, worker.Config, cpURI, func(s *grpc.Server) { agentpb.RegisterAgentMediaServiceServer(s, mediaServer) })
	connection, err := Client(address, cp.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	client := &RuntimeClient{Media: agentpb.NewAgentMediaServiceClient(connection)}
	defer client.Close()
	mesh, err := client.OpenMesh(ctx, ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	again, err := client.OpenMesh(ctx, ctx, spec)
	if err != nil || again != mesh {
		t.Fatal("duplicate attachment", err)
	}
	duplicate := &RuntimeClient{Media: client.Media}
	defer duplicate.Close()
	if _, err = duplicate.OpenMesh(ctx, ctx, spec); err == nil {
		t.Fatal("second subscription stole output")
	}
	if err = mesh.Send(ctx, nil); err == nil {
		t.Fatal("nil frame")
	}
	if err = mesh.Send(ctx, &sessionpb.Envelope{SessionId: "other", LeaseEpoch: 1}); err == nil {
		t.Fatal("wrong session")
	}
	if err = mesh.ConfirmEmission(ctx, nil); err == nil {
		t.Fatal("nil receipt")
	}
	if err = mesh.ConfirmEmission(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1}); err == nil {
		t.Fatal("unstamped receipt")
	}
	if err = mesh.ConfirmEmission(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Seq: 1, Kind: "response.listen"}); err != nil {
		t.Fatal("authenticated control receipt failed", err)
	}
	for _, kind := range []string{"input_audio_buffer.append", "input_audio_buffer.commit"} {
		if err = mesh.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: kind, PayloadJson: []byte(`{"audio":"AA=="}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		frame, err := mesh.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if frame.Kind == "response.output_audio.delta" {
			break
		}
	}
	// An authoritative newer epoch fences queued old input without breaking the resident stream.
	authority.mu.Lock()
	authority.epoch.Epoch = 2
	authority.state = "RECOVERING"
	e = authority.epoch
	authority.mu.Unlock()
	spec.LeaseEpoch = 2
	if err = runtime.Rebind(ctx, spec, e); err != nil {
		t.Fatal(err)
	}
	if err = mesh.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "input_audio_buffer.commit"}); !errors.Is(err, ErrFrameFenced) {
		t.Fatal(err)
	}
	if err = mesh.ConfirmEmission(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Seq: 2, Kind: "response.done"}); !errors.Is(err, ErrFrameFenced) {
		t.Fatal("stale receipt was not fenced", err)
	}
	if err = mesh.Err(); err != nil {
		t.Fatal("fenced old input destroyed stream", err)
	}
	authority.mu.Lock()
	authority.state = "ACTIVE"
	authority.mu.Unlock()
	for _, kind := range []string{"input_audio_buffer.append", "input_audio_buffer.commit"} {
		if err = mesh.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 2, Kind: kind, PayloadJson: []byte(`{"audio":"AA=="}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		frame, err := mesh.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if frame.Kind == "response.output_audio.delta" {
			if frame.LeaseEpoch != 2 {
				t.Fatal("stale output", frame)
			}
			break
		}
	}
	_, err = client.Media.Relay(ctx, &agentpb.RelayRequest{Execution: reference()})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal("invalid relay", err)
	}
	_, err = client.Media.Relay(ctx, &agentpb.RelayRequest{Execution: reference(), Envelope: &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1}, AttachmentId: "00000000000000000000000000000000"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatal("wrong attachment", err)
	}
	badRole, err := Client(address, worker.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badRole.Close() }()
	rejected, err := agentpb.NewAgentMediaServiceClient(badRole).Watch(ctx, &agentpb.WatchRequest{Execution: reference()})
	if err == nil {
		_, err = rejected.Recv()
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Fatal("stream bypassed role auth", err)
	}
	agentServer.Stop()
	for mesh.Err() == nil {
		select {
		case <-ctx.Done():
			t.Fatal("disconnect not observed")
		case <-time.After(time.Millisecond):
		}
	}
	// Recreating the RPC server/client cannot erase consumption history owned by the process.
	freshAddr, _ := startServer(t, worker.Config, cpURI, func(server *grpc.Server) {
		agentpb.RegisterAgentMediaServiceServer(server, &MediaServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(back), AgentID: "a"})
	})
	freshConn, err := Client(freshAddr, cp.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = freshConn.Close() }()
	freshClient := &RuntimeClient{Media: agentpb.NewAgentMediaServiceClient(freshConn)}
	defer freshClient.Close()
	if _, err = freshClient.OpenMesh(ctx, ctx, spec); err == nil {
		t.Fatal("new gateway silently attached to consumed output history")
	}
	if !errors.Is(mesh.Err(), ErrStreamGap) {
		t.Fatal(mesh.Err())
	}
	if _, err = client.OpenMesh(ctx, ctx, spec); !errors.Is(err, ErrStreamGap) {
		t.Fatal("gap silently reattached", err)
	}
	if err = client.AdoptOnly(ctx, spec, e); !errors.Is(err, ErrStreamGap) {
		t.Fatal("gapped stream appeared healthy", err)
	}
	if err = client.Rebind(ctx, spec, e); !errors.Is(err, ErrStreamGap) {
		t.Fatal("gapped stream resumed", err)
	}
}

type scriptedMedia struct {
	agentpb.UnimplementedAgentMediaServiceServer
	mode string
}

func (s *scriptedMedia) Relay(context.Context, *agentpb.RelayRequest) (*agentpb.RelayResponse, error) {
	switch s.mode {
	case "relay_failure":
		return nil, status.Error(codes.Unavailable, "unknown relay outcome")
	case "fenced":
		return &agentpb.RelayResponse{Disposition: agentpb.RelayDisposition_RELAY_DISPOSITION_FENCED}, nil
	default:
		return &agentpb.RelayResponse{}, nil
	}
}

func (s *scriptedMedia) Watch(_ *agentpb.WatchRequest, stream grpc.ServerStreamingServer[agentpb.WatchResponse]) error {
	if s.mode == "no_header" {
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	md := metadata.Pairs("sema-stream", "1", "sema-attachment", "00000000000000000000000000000000")
	if s.mode == "bad_header" {
		md = metadata.Pairs("sema-stream", "1")
	}
	if err := stream.SendHeader(md); err != nil {
		return err
	}
	switch s.mode {
	case "gap":
		if err := stream.Send(&agentpb.WatchResponse{StreamSeq: 2, Envelope: &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1}}); err != nil {
			return err
		}
	case "overflow":
		for i := 1; i <= 40; i++ {
			if err := stream.Send(&agentpb.WatchResponse{StreamSeq: uint64(i), Envelope: &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1}}); err != nil {
				return err
			}
		}
	case "wrong_session":
		if err := stream.Send(&agentpb.WatchResponse{StreamSeq: 1, Envelope: &sessionpb.Envelope{SessionId: "other", LeaseEpoch: 1}}); err != nil {
			return err
		}
	case "eof":
		return nil
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func TestMediaClientFailsClosedOnGapAndAmbiguity(t *testing.T) {
	ca := testpki.New(t)
	cp, worker := ca.Leaf(t, cpURI), ca.Leaf(t, agentURI)
	for _, mode := range []string{"gap", "overflow", "wrong_session", "eof", "bad_header", "no_header", "relay_failure", "unspecified_reply", "fenced", "receipt_unimplemented"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			addr, _ := startServer(t, worker.Config, cpURI, func(server *grpc.Server) { agentpb.RegisterAgentMediaServiceServer(server, &scriptedMedia{mode: mode}) })
			conn, err := Client(addr, cp.Config, agentURI)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			client := &RuntimeClient{Media: agentpb.NewAgentMediaServiceClient(conn)}
			defer client.Close()
			openCtx := ctx
			var c context.CancelFunc
			if mode == "no_header" {
				openCtx, c = context.WithTimeout(ctx, 30*time.Millisecond)
				defer c()
			}
			spec := agent.ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: "fake@1", LeaseEpoch: 1}
			mesh, err := client.OpenMesh(ctx, openCtx, spec)
			if mode == "bad_header" || mode == "no_header" {
				if err == nil {
					t.Fatal("unverified subscription opened")
				}
				if _, err = client.OpenMesh(ctx, ctx, spec); err == nil {
					t.Fatal("uncertain header silently retried")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "receipt_unimplemented" {
				err = mesh.ConfirmEmission(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Seq: 1, Kind: "response.listen"})
				if !errors.Is(err, ErrStreamGap) || !errors.Is(mesh.Err(), ErrStreamGap) {
					t.Fatal("old agent silently consumed receipt as input", err)
				}
				return
			}
			if mode == "relay_failure" || mode == "unspecified_reply" || mode == "fenced" {
				err = mesh.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "input_audio_buffer.commit"})
				if mode == "fenced" {
					if !errors.Is(err, ErrFrameFenced) || mesh.Err() != nil {
						t.Fatal(err)
					}
					mesh.Close()
					if _, err = mesh.Next(ctx); !errors.Is(err, ErrStreamClosed) {
						t.Fatal(err)
					}
					return
				}
				if !errors.Is(err, ErrStreamGap) {
					t.Fatal("ambiguous relay continued", err)
				}
			} else {
				for mesh.Err() == nil {
					select {
					case <-ctx.Done():
						t.Fatal("gap not observed")
					case <-time.After(time.Millisecond):
					}
				}
				if _, err = mesh.Next(ctx); !errors.Is(err, ErrStreamGap) {
					t.Fatal("queued output delivered after gap", err)
				}
			}
		})
	}
}
