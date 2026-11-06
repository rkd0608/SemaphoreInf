// Command sema-cp exposes the explicitly local fake execution lifecycle service.
// Production auth, agent RPC, model streaming and deployment remain separate qualification.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/agentrpc"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/placement"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
	"github.com/semaphoreinf/platform/pkg/sessions"
)

// fakeUnits is in-memory simulated execution: ACTIVE means fake-ready, not model inference.
// Registry survival is only within this process. No real execution can be orphaned by it.
type fakeUnits struct {
	mu    sync.Mutex
	units map[string]agent.ProcessSpec
}

func (f *fakeUnits) EnsureReady(_ context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, ok := f.units[s.SessionID]; ok && old != s {
		return directory.ErrNotOwner
	}
	f.units[s.SessionID] = s
	return nil
}

func (f *fakeUnits) AdoptOnly(_ context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.units[s.SessionID] != s {
		return errors.New("fake runtime: active state absent")
	}
	return nil
}

func (f *fakeUnits) Stop(_ context.Context, s agent.ProcessSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, ok := f.units[s.SessionID]; ok && old != s {
		return directory.ErrNotOwner
	}
	delete(f.units, s.SessionID)
	return nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("control plane stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	agentMode := flag.Bool("dev-agent", false, "lifecycle and streaming via a separate mTLS-authenticated local agent")
	authorityListen := flag.String("authority-listen", "127.0.0.1:8091", "local mTLS lease confirmation RPC")
	agentAddress := flag.String("agent-address", "127.0.0.1:8092", "local mTLS agent lifecycle RPC")
	pythonMode := flag.Bool("dev-python", false, "local lifecycle and streaming with the Python FakeEngine; no GPU")
	dev := flag.Bool("dev-fake", false, "local lifecycle service with simulated execution; no model/GPU")
	listen := flag.String("listen", "127.0.0.1:8090", "loopback listen address")
	initSchema := flag.Bool("init-db", false, "initialize simple schema in a disposable database")
	flag.Parse()
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	modes := 0
	for _, enabled := range []bool{*dev, *pythonMode, *agentMode} {
		if enabled {
			modes++
		}
	}
	if modes != 1 || ip == nil || !ip.IsLoopback() {
		return errors.New("choose exactly one of --dev-fake, --dev-python or --dev-agent on loopback")
	}
	token, dsn := os.Getenv("SEMA_DEV_API_TOKEN"), os.Getenv("SEMA_DEV_PG")
	if len(token) < 32 || dsn == "" {
		return errors.New("SEMA_DEV_API_TOKEN (32+ characters) and SEMA_DEV_PG required")
	}
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(root, 5*time.Second)
	db, err := directory.NewPgLedger(ctx, dsn, directory.DefaultLeaseTTL)
	cancel()
	if err != nil {
		return errors.New("cannot open local Postgres authority")
	}
	defer db.Close()
	if *initSchema {
		if err = db.ApplyDevelopmentSchema(root, "infra/migrations"); err != nil {
			return err
		}
	}
	if _, err = db.Fleet(root); err != nil {
		if err = db.SeedFleet(root, placement.FleetSnapshot{Hosts: []placement.Host{{ID: "local-fake-host", Pool: "local", Zone: "local", GPUClass: "fake", MemoryBytes: 1000, Healthy: true}}}); err != nil {
			return err
		}
	}
	var controller *agent.ActivationController
	var runtime agent.ManagedRuntime = &fakeUnits{units: map[string]agent.ProcessSpec{}}
	var realtime http.Handler
	var mediaFactory gateway.MeshFactory
	var sourceFailure func(error) bool
	if *agentMode {
		if err := agentrpc.RequireLoopback(*authorityListen); err != nil {
			return err
		}
		if err := agentrpc.RequireLoopback(*agentAddress); err != nil {
			return err
		}
		cpURI, agentURI := os.Getenv("SEMA_CP_URI"), os.Getenv("SEMA_AGENT_URI")
		if cpURI == agentURI {
			return errors.New("distinct CP and agent identities required")
		}
		identity, err := agentrpc.LoadTLS(os.Getenv("SEMA_RPC_CERT"), os.Getenv("SEMA_RPC_KEY"), os.Getenv("SEMA_RPC_CA"))
		if err != nil {
			return err
		}
		rpcServer, err := agentrpc.Server(identity, agentURI)
		if err != nil {
			return err
		}
		defer rpcServer.Stop()
		agentpb.RegisterLeaseAuthorityServiceServer(rpcServer, &agentrpc.LeaseServer{Authority: db, AgentID: "local-fake-agent"})
		listener, err := net.Listen("tcp", *authorityListen)
		if err != nil {
			return err
		}
		defer func() { _ = listener.Close() }()
		go func() {
			if err := rpcServer.Serve(listener); err != nil {
				slog.Warn("authority RPC stopped")
				stop()
			}
		}()
		conn, err := agentrpc.Client(*agentAddress, identity, agentURI)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		remote := &agentrpc.RuntimeClient{Client: agentpb.NewAgentControlServiceClient(conn), Media: agentpb.NewAgentMediaServiceClient(conn)}
		defer remote.Close()
		runtime = remote
		sourceFailure = func(err error) bool { return errors.Is(err, agentrpc.ErrStreamGap) }
		mediaFactory = func(id string) (gateway.RunnerLink, gateway.RunnerSource) {
			bounded, cancel := context.WithTimeout(root, 5*time.Second)
			defer cancel()
			state, err := db.ManagedSession(bounded, "local-dev", id)
			if err != nil {
				return nil, nil
			}
			e, err := db.Current(bounded, id)
			if err != nil {
				return nil, nil
			}
			m, err := remote.OpenMesh(root, bounded, agent.ProcessSpec{SessionID: id, RunnerID: e.OwnerRunner, ModelRevision: state.Intent.Request.ModelRevision, LeaseEpoch: e.Epoch})
			if err != nil {
				return nil, nil
			}
			return m, m
		}
	}
	if *pythonMode {
		abs, err := filepath.Abs(".")
		if err != nil {
			return err
		}
		started := time.Now()
		processes := &agent.PythonRuntime{Lifetime: root, Absent: func(_ context.Context, _ agent.ProcessSpec, e directory.Epoch) error {
			if e.LeasedAt.Before(started) {
				return errors.New("preexisting execution requires reconciliation")
			}
			return nil
		}, Command: func(spec agent.ProcessSpec) (string, []string, []string) {
			return filepath.Join(abs, "runner/.venv/bin/python"), []string{"-m", "semaphore_runner.testing", "--fake", "--session", spec.SessionID, "--runner", spec.RunnerID, "--epoch", fmt.Sprint(spec.LeaseEpoch), "--profile", filepath.Join(abs, "adapters/profiles/fake_duplex.yaml"), "--snapshots", filepath.Join(os.TempDir(), "semaphore-managed-snapshots")}, os.Environ()
		}}
		defer processes.Close()
		runtime = processes
		mediaFactory = func(id string) (gateway.RunnerLink, gateway.RunnerSource) {
			m := processes.Mesh(id)
			if m == nil {
				return nil, nil
			}
			return m, m
		}
	}

	controller = &agent.ActivationController{Authority: db, Runtime: runtime, AgentID: "local-fake-agent", Clk: agent.ClockFunc(time.Now)}
	if mediaFactory != nil {
		hub := gateway.NewHub(gateway.Config{
			SourceFailure: sourceFailure,
			AuthorizeResume: func(_ context.Context, _ string, supplied string) error {
				if subtle.ConstantTimeCompare([]byte(token), []byte(supplied)) != 1 {
					return errors.New("unauthorized resume")
				}
				return nil
			},
			TenantForSession: func(ctx context.Context, id string) (string, error) {
				_, err := db.ManagedSession(ctx, "local-dev", id)
				return "local-dev", err
			},
			ManagedResume: func(ctx context.Context, id string, cur directory.Epoch) (directory.Epoch, error) {
				return controller.Resume(ctx, "local-dev", id, cur.Epoch)
			},
			ResumeOnly: func(ctx context.Context, id string) (bool, error) {
				s, err := db.ManagedSession(ctx, "local-dev", id)
				return s.Status == "RECOVERING", err
			},
		}, db, mediaFactory, nil, slog.Default())
		defer hub.Close()
		realtime = gateway.NewTerminus(hub, slog.Default())
	}
	profile := admission.Profile{Key: "local-fake-v1", GPUClass: "fake", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10, PauseCapable: true}
	handler, err := sessions.NewHandler(sessions.Config{Authority: db, Launcher: controller, AgentID: "local-fake-agent", HostID: "local-fake-host", Realtime: realtime, Policies: []sessions.Policy{{TenantID: "local-dev", Token: token, Models: map[string]sessions.Model{"fake": {Revision: "fake@1", SLO: "local", Memory: "bounded", Pool: "local", Zone: "local", Transport: "ws", Profile: profile, PriceVersion: 1}}}}})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-root.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(root, 3*time.Second)
				err := controller.Reconcile(ctx)
				cancel()
				if err != nil {
					slog.Warn("local fake reconciliation incomplete")
				}
			}
		}
	}()
	go func() {
		<-root.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	slog.Info("local lifecycle service", "address", *listen, "python_process", *pythonMode, "engine", "fake; no real model inference")
	err = server.ListenAndServe()
	stop()
	<-done
	// Fake units have no external execution; durable cancellation/release is still exercised.
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if pending, e := db.ManagedSessions(ctx, "local-fake-agent"); e == nil {
		for _, s := range pending {
			req := s.Intent.Request
			_ = db.RequestClose(ctx, req.TenantID, req.Placement.SessionID)
		}
		_ = controller.Reconcile(ctx)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
