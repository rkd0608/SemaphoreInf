package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/execprov"
)

// Durable platform processes (ADR-057, ADR-058). Secrets come from the environment only:
// SEMA_APP_DSN, SEMA_APP_ADMIN_TOKEN, SEMA_APP_SECRET_KEY.
var durableCommands = map[string]bool{"migrate": true, "api": true, "agent": true, "durable-gateway": true, "controller": true}

func runDurable(command string, args []string) error {
	flags := flag.NewFlagSet("sema-app "+command, flag.ContinueOnError)
	migrations := flags.String("migrations", "infra/migrations/0004_app_directory.sql,infra/migrations/0005_app_registry.sql,infra/migrations/0006_app_allocations.sql,infra/migrations/0007_agent_tokens.sql,infra/migrations/0008_app_waiters.sql,infra/migrations/0009_allocation_endpoint.sql", "directory schema files")
	id := flags.String("id", "", "stable member id for this agent or gateway")
	advertise := flags.String("advertise-host", "127.0.0.1", "host gateways use to reach this agent's replicas")
	basePort := flags.Int("base-port", 0, "first published replica port on this agent")
	slots := flags.Int("slots", 1, "CPU-only slots on this agent")
	slotGPUs := flags.String("slot-gpus", "", "GPU slots: per-slot GPU IDs, ';' between slots, ',' within a slot")
	gpuType := flags.String("gpu-type", "", "GPU type of this agent's slots, as apps request it (e.g. H100)")
	ttl := flags.Duration("ttl", 10*time.Second, "member lease")
	listen := flags.String("listen", "127.0.0.1:8080", "listen address")
	queue := flags.Duration("queue-timeout", 2*time.Second, "admission wait before refusing")
	receiptPath := flags.String("container-receipt", "", "contained mode: provider receipt binding this container to one image and spec")
	cluster := flags.String("cluster", "", "controller: cluster name tagged on every provider allocation")
	network := flags.String("network", "", "controller: Docker network for allocation containers")
	agentBinary := flags.String("agent-binary", "", "controller: linux sema-app mounted into allocation containers")
	workDir := flags.String("work-dir", "", "controller: per-allocation receipt directory")
	agentTTL := flags.Duration("agent-ttl", 10*time.Second, "controller: lease of allocated agents")
	idleAfter := flags.Duration("idle-after", time.Minute, "controller: ready-and-empty time before a replica may be scaled away")
	providerKind := flags.String("provider", "docker", "controller: docker | exec")
	providerCommand := flags.String("provider-command", "", "controller: exec provider program and args, space separated (no secrets)")
	maxAllocations := flags.Int("max-allocations", 4, "controller: cluster-wide allocation cap (budget bound)")
	controlURL := flags.String("control-url", "", "remote agent: control-plane API URL (token from SEMA_AGENT_TOKEN; no database access)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if command == "agent" && *controlURL != "" {
		// ADR-060: a remote agent holds only its own agent token, never a database credential.
		client, err := appapi.NewAgentClient(*controlURL, os.Getenv("SEMA_AGENT_TOKEN"))
		if err != nil {
			return err
		}
		return runAgentCommand(client, nil, *id, *advertise, *receiptPath, *basePort, *slots, *slotGPUs, *gpuType, *ttl)
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer store.Close()
	var secret []byte
	if raw := os.Getenv("SEMA_APP_SECRET_KEY"); raw != "" {
		if secret, err = appsecret.Key(raw); err != nil {
			return err
		}
	}
	switch command {
	case "migrate":
		return store.Migrate(ctx, strings.Split(*migrations, ",")...)
	case "api":
		return runAPI(ctx, store, *listen, secret)
	}
	if command == "agent" {
		return runAgentCommand(store, secret, *id, *advertise, *receiptPath, *basePort, *slots, *slotGPUs, *gpuType, *ttl)
	}
	if *id == "" || *ttl < time.Second {
		return errors.New("--id and a lease of at least 1s are required")
	}
	if command == "controller" {
		var provider appdir.Provider
		switch *providerKind {
		case "docker":
			provider, err = dockerprov.New(dockerprov.Config{Network: *network, ControlURL: *controlURL, AgentBinary: *agentBinary, WorkDir: *workDir, AgentTTL: *agentTTL})
		case "exec":
			provider, err = execprov.New(strings.Fields(*providerCommand))
		default:
			err = errors.New("--provider must be docker or exec")
		}
		if err != nil {
			return err
		}
		return runController(ctx, store, provider, *id, *cluster, *ttl, *idleAfter, *maxAllocations)
	}
	return runDurableGateway(ctx, store, *id, *listen, *ttl, *queue)
}

type slotPlan struct {
	slot appdir.Slot
	gpus []string
}

// slotLayout turns operator flags into slots: either N CPU slots, or one slot per GPU set.
func slotLayout(cpu int, gpus, gpuType string) ([]slotPlan, error) {
	if gpus == "" {
		if cpu < 1 || gpuType != "" {
			return nil, errors.New("agent: --slots must be at least 1; --gpu-type needs --slot-gpus")
		}
		return make([]slotPlan, cpu), nil
	}
	if gpuType == "" {
		return nil, errors.New("agent: --slot-gpus needs --gpu-type")
	}
	seen := map[string]bool{}
	var out []slotPlan
	for _, group := range strings.Split(gpus, ";") {
		ids := strings.Split(group, ",")
		for _, id := range ids {
			if id == "" || seen[id] || strings.ContainsAny(id, "=\r\n\x00 ") {
				return nil, errors.New("agent: invalid or shared GPU id in --slot-gpus")
			}
			seen[id] = true
		}
		out = append(out, slotPlan{slot: appdir.Slot{GPUType: gpuType, GPUCount: len(ids)}, gpus: ids})
	}
	return out, nil
}

// runAgentCommand runs a local (database) or remote (agent API) agent with the same loop.
func runAgentCommand(dir appdir.AgentDirectory, secret []byte, id, advertise, receiptPath string, basePort, slots int, slotGPUs, gpuType string, ttl time.Duration) error {
	if id == "" || ttl < time.Second {
		return errors.New("--id and a lease of at least 1s are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	layout, err := slotLayout(slots, slotGPUs, gpuType)
	if err != nil {
		return err
	}
	if receiptPath != "" {
		return runContainedAgent(ctx, dir, id, advertise, receiptPath, layout, ttl)
	}
	return runAgent(ctx, dir, secret, id, advertise, basePort, layout, ttl)
}

func runAgent(ctx context.Context, dir appdir.AgentDirectory, secret []byte, id, advertise string, basePort int, layout []slotPlan, ttl time.Duration) error {
	if basePort < 1 || basePort+len(layout)-1 > 65535 {
		return errors.New("agent: --base-port range out of bounds")
	}
	slots := make([]appdir.Slot, len(layout))
	for i, plan := range layout {
		slots[i] = plan.slot
	}
	labels := map[string]string{"semaphore.agent": id}
	cfg := appdir.AgentConfig{
		Directory: dir, ID: id, Address: advertise, TTL: ttl, Slots: slots,
		SlotPort: func(slot int) int { return basePort + slot },
		Pull: func(ctx context.Context, rec appdir.AppRecord, spec appspec.Spec) error {
			if len(rec.RegistryAuth) == 0 {
				return nil
			}
			if secret == nil {
				return errors.New("app needs private registry credentials but this agent has no operator key")
			}
			auth, err := appsecret.Open(secret, rec.RegistryAuth)
			if err != nil {
				return err
			}
			return agent.PullWithAuth(ctx, "docker", spec.Image, auth)
		},
		NewReplica: func(_ context.Context, slot int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
			return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: basePort + slot, GPUs: layout[slot].gpus, Labels: labels, BaselineWaitS: 60})
		},
		Reap: func(ctx context.Context) (int, error) {
			return agent.ReapLabelled(ctx, "docker", "semaphore.agent", id)
		},
		Logs: func(ctx context.Context, replica appcontrol.ManagedReplica) (string, error) {
			if r, ok := replica.(interface {
				Logs(context.Context) (string, error)
			}); ok {
				return r.Logs(ctx)
			}
			return "", errors.New("replica has no logs")
		},
	}
	for {
		err := appdir.RunAgent(ctx, cfg)
		if ctx.Err() != nil || (!errors.Is(err, appdir.ErrFenced) && !errors.Is(err, appdir.ErrUnavailable)) {
			return err
		}
		slog.Warn("agent fenced or directory unavailable; rejoining with a new epoch", "agent", id, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// runContainedAgent runs inside a container a provider allocated for one app version (no
// Docker access, e.g. a GPU sandbox). It claims only that exact version and supervises the
// model as a local process with the same restart and GPU-baseline release. The provider's
// container lifetime is the reap boundary, so there is nothing to reap from inside.
func runContainedAgent(ctx context.Context, dir appdir.AgentDirectory, id, advertise, receiptPath string, layout []slotPlan, ttl time.Duration) error {
	receipt, err := agent.LoadContainerReceipt(receiptPath)
	if err != nil {
		return err
	}
	if len(layout) != 1 || receipt.SpecSHA256 == "" {
		return errors.New("contained agent: exactly one slot and a receipt with spec_sha256")
	}
	slot := layout[0].slot
	slot.SpecSHA256 = receipt.SpecSHA256
	cfg := appdir.AgentConfig{
		Directory: dir, ID: id, Address: advertise, TTL: ttl, Slots: []appdir.Slot{slot},
		SlotPort: func(int) int { return 0 }, // the spec's own port inside this container
		NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
			return agent.NewContainedFleetReplica(spec, receipt, layout[0].gpus, nil)
		},
		Reap: func(context.Context) (int, error) { return 0, nil },
	}
	for {
		err := appdir.RunAgent(ctx, cfg)
		if ctx.Err() != nil || (!errors.Is(err, appdir.ErrFenced) && !errors.Is(err, appdir.ErrUnavailable)) {
			return err
		}
		slog.Warn("contained agent fenced or directory unavailable; rejoining", "agent", id, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

// runController owns provider allocations for one cluster and scales them to session demand
// (ADR-059, ADR-061). A lost lease rejoins as a new controller epoch, resuming from the ledger.
func runController(ctx context.Context, store *appdir.Store, provider appdir.Provider, id, cluster string, ttl, idleAfter time.Duration, maxAllocations int) error {
	for {
		alloc, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: store, Provider: provider, Cluster: cluster, ID: id, TTL: ttl, CallTimeout: time.Minute, AbsentGrace: 30 * time.Second})
		if err == nil {
			slog.Info("controller joined", "cluster", cluster, "epoch", alloc.Member().Epoch)
			err = appdir.RunScaler(ctx, appdir.ScalerConfig{Allocator: alloc, Tick: time.Second, IdleAfter: idleAfter, MaxAllocations: maxAllocations})
		}
		if ctx.Err() != nil {
			return nil
		}
		slog.Warn("controller lease lost or directory unavailable; rejoining", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func runAPI(ctx context.Context, store *appdir.Store, listen string, secret []byte) error {
	server, err := appapi.New(store, os.Getenv("SEMA_APP_ADMIN_TOKEN"), secret, slog.Default())
	if err != nil {
		return err
	}
	go server.RunSweeper(ctx, 2*time.Second)
	return serveHTTP(ctx, listen, server.Handler(), "deploy api ready")
}

func runDurableGateway(ctx context.Context, store *appdir.Store, id, listen string, ttl, queue time.Duration) (result error) {
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: id, Address: listen, TTL: ttl, QueueTimeout: queue})
	if err != nil {
		return err
	}
	cleanupTimeout := 30 * time.Second
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, CleanupTimeout: cleanupTimeout, Logger: slog.Default()})
	if err != nil {
		return err
	}
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- authority.Run(lifetime) }()
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), cleanupTimeout)
		defer done()
		result = errors.Join(result, proxy.Close(cleanup))
		cancel()
		result = errors.Join(result, <-runDone)
		result = errors.Join(result, authority.Leave(cleanup))
	}()
	return serveHTTP(ctx, listen, proxy, "durable app gateway ready")
}

// serveHTTP serves until ctx ends. TLS terminates in front of these processes.
func serveHTTP(ctx context.Context, listen string, handler http.Handler, ready string) error {
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	slog.Info("server ready", "role", ready, "listen", listener.Addr().String())
	select {
	case <-ctx.Done():
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		return server.Shutdown(shutdown)
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("server: %w", err)
	}
}
