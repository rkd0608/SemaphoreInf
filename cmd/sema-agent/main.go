// Command sema-agent supervises pinned engine runners behind authenticated agent RPC.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/agentrpc"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

func main() {
	if err := run(); err != nil {
		slog.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	dev := flag.Bool("dev-python", false, "local FakeEngine child processes only; no GPU")
	engineConfig := flag.String("engine-config", "", "operator-owned pinned real-engine configuration")
	engineLaunch := flag.String("engine-launch", "", "package-derived launch plan; the agent supervises the engine and releases by restart")
	listen := flag.String("listen", "127.0.0.1:8092", "local mTLS lifecycle RPC")
	authority := flag.String("authority", "127.0.0.1:8091", "local mTLS lease authority")
	rootDir := flag.String("root", ".", "repository root")
	flag.Parse()
	if *dev == (*engineConfig != "") {
		return errors.New("choose exactly one: pinned --engine-config or explicit --dev-python test mode")
	}
	if *dev && *engineLaunch != "" {
		return errors.New("--engine-launch requires real execution (--engine-config)")
	}
	if *dev {
		if err := agentrpc.RequireLoopback(*listen); err != nil {
			return err
		}
		if err := agentrpc.RequireLoopback(*authority); err != nil {
			return err
		}
	}
	cpURI, agentURI := os.Getenv("SEMA_CP_URI"), os.Getenv("SEMA_AGENT_URI")
	if cpURI == agentURI {
		return errors.New("distinct CP and agent identities required")
	}
	identity, err := agentrpc.LoadTLS(os.Getenv("SEMA_RPC_CERT"), os.Getenv("SEMA_RPC_KEY"), os.Getenv("SEMA_RPC_CA"))
	if err != nil {
		return err
	}
	conn, err := agentrpc.Client(*authority, identity, cpURI)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	server, err := agentrpc.Server(identity, cpURI)
	if err != nil {
		return err
	}
	defer server.Stop()
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	abs, err := filepath.Abs(*rootDir)
	if err != nil {
		return err
	}
	started := time.Now()
	agentID := "local-fake-agent"
	modelRevision := ""
	if !*dev {
		agentID = os.Getenv("SEMA_AGENT_ID")
		if agentID == "" {
			return errors.New("SEMA_AGENT_ID required for real engine execution")
		}
		*engineConfig, err = filepath.Abs(*engineConfig)
		if err != nil {
			return err
		}
		file, err := os.Open(*engineConfig)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(file, 65537))
		_ = file.Close()
		if readErr != nil {
			return readErr
		}
		var config struct {
			ModelRevision string `json:"model_revision"`
		}
		if len(data) > 65536 || json.Unmarshal(data, &config) != nil || config.ModelRevision == "" {
			return errors.New("bounded engine config and explicit model revision required")
		}
		modelRevision = config.ModelRevision
	}
	runtime := &agent.PythonRuntime{Lifetime: root, Absent: func(_ context.Context, _ agent.ProcessSpec, e directory.Epoch) error {
		if e.LeasedAt.Before(started) {
			return errors.New("unknown preexisting execution requires reconciliation")
		}
		return nil
	}, Command: func(spec agent.ProcessSpec) (string, []string, []string) {
		if !*dev {
			env := []string{}
			for _, key := range []string{"PATH", "LANG", "LC_ALL", "SSL_CERT_FILE", "SSL_CERT_DIR", "SEMA_ENGINE_AUTHORIZATION"} {
				if value, ok := os.LookupEnv(key); ok {
					env = append(env, key+"="+value)
				}
			}
			return filepath.Join(abs, "runner/.venv/bin/python"), []string{"-m", "semaphore_runner", "--session", spec.SessionID, "--runner", spec.RunnerID, "--epoch", fmt.Sprint(spec.LeaseEpoch), "--engine-config", *engineConfig}, env
		}
		return filepath.Join(abs, "runner/.venv/bin/python"), []string{"-m", "semaphore_runner.testing", "--fake", "--session", spec.SessionID, "--runner", spec.RunnerID, "--epoch", fmt.Sprint(spec.LeaseEpoch), "--profile", filepath.Join(abs, "adapters/profiles/fake_duplex.yaml"), "--snapshots", filepath.Join(os.TempDir(), "semaphore-agent-snapshots")}, os.Environ()
	}}
	runtime.RealEngine, runtime.ModelRevision = !*dev, modelRevision
	defer runtime.Close()
	if *engineLaunch != "" {
		launch, err := agent.LoadEngineLaunch(*engineLaunch)
		if err != nil {
			return err
		}
		supervisor := &agent.EngineSupervisor{Launch: launch, Sample: agent.NvidiaSMISampler}
		// Record the idle device baseline and start the engine before accepting sessions.
		if err := supervisor.Start(root); err != nil {
			return err
		}
		defer supervisor.Close()
		runtime.RestartRelease = supervisor
	}
	agentpb.RegisterAgentControlServiceServer(server, &agentrpc.AgentServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(conn), AgentID: agentID})
	agentpb.RegisterAgentMediaServiceServer(server, &agentrpc.MediaServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(conn), AgentID: agentID})
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	go func() { <-root.Done(); server.Stop() }()
	slog.Info("agent RPC ready", "address", *listen, "development_test_mode", *dev, "model_revision", modelRevision, "restart_release", *engineLaunch != "")
	return server.Serve(listener)
}
