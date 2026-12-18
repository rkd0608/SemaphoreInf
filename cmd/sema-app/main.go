// Command sema-app runs a black-box replica from an app spec.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func main() {
	if os.Getenv("SEMA_LOG_FORMAT") == "json" {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With(
			"environment", os.Getenv("SEMA_LOG_ENVIRONMENT"),
			"service", os.Getenv("SEMA_LOG_SERVICE"),
			"release_sha256", os.Getenv("SEMA_LOG_RELEASE_SHA256"),
		))
	}
	if err := validCLIProfile(cliProfile()); err != nil {
		fmt.Fprintln(os.Stderr, "sema-app:", err)
		os.Exit(2)
	}
	if err := trustCABundle(os.Getenv("SEMA_CA_BUNDLE")); err != nil {
		fmt.Fprintln(os.Stderr, "sema-app:", err)
		os.Exit(2)
	}
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, errInterrupted) {
			os.Exit(cliExitCode(err))
		}
		var shown shownError
		if !errors.As(err, &shown) {
			printCLIError(os.Stderr, term.Detect(os.Stderr, os.Getenv), err)
		}
		os.Exit(cliExitCode(err))
	}
}

func runCommand(args []string) error {
	if args[0] == "auth" || args[0] == "whoami" {
		return runCLIAuth(args)
	}
	if args[0] == "console" {
		return runConsole(args[1:], os.Stdout, openConsole)
	}
	if args[0] == "artifact-storage" {
		return runArtifactStorage(args[1:])
	}
	if args[0] == "gpu-device" {
		return runGPUDevice(args[1:], os.Stdout)
	}
	if args[0] == "catalog-intake" {
		return runCatalogIntake(args[1:], os.Stdout)
	}
	if args[0] == "prepare-artifacts" {
		return prepareArtifacts(args[1:])
	}
	if args[0] == "prepared-worker" {
		return runPreparedWorker(args[1:])
	}
	if args[0] == "retained-host-qualification" {
		return runRetainedHostQualification(args[1:])
	}
	if args[0] == "nebius-host-bootstrap" {
		return runNebiusHostBootstrap(args[1:])
	}
	if args[0] == "shared-worker" {
		return runSharedWorker(args[1:])
	}
	if args[0] == "worker-preflight" {
		return runWorkerPreflight(args[1:])
	}
	if args[0] == "ingress-ca" {
		return runIngressCA(args[1:])
	}
	if args[0] == "worker-relay" {
		return runWorkerRelay(args[1:])
	}
	if args[0] == "turn-relay" {
		return runTurnRelay(args[1:])
	}
	if args[0] == "acme-certificate" {
		return runACMECertificate(args[1:])
	}
	if durableCommands[args[0]] {
		return runDurable(args[0], args[1:])
	}
	if clientCommands[args[0]] {
		return runClient(args[0], args[1:])
	}
	if args[0] == "load" {
		return runLoad(args[1:])
	}
	flags := flag.NewFlagSet("sema-app "+args[0], flag.ContinueOnError)
	sessionAddress := flags.String("listen", "127.0.0.1:8080", "local admitted app gateway")
	receiptPath := flags.String("container-receipt", "", "outer-launcher receipt for contained-gateway")
	tenant := flags.String("tenant", "", "operator-owned tenant for the local app gateway")
	usagePath := flags.String("usage-log", "", "local session-minutes journal path")
	path := flags.String("spec", "", "app specification")
	port := flags.Int("host-port", 0, "loopback published port; defaults to spec port")
	control := flags.String("control", "127.0.0.1:8097", "loopback management address")
	gpus := flags.String("gpus", "", "operator-allocated GPU IDs, comma separated")
	scaleDown := flags.Duration("scale-down-after", time.Minute, "idle time before removing surplus pool replicas")
	dev := flags.Bool("dev-command", false, "execute a CPU spec command directly for local development")
	validateJSON := new(bool)
	if args[0] == "validate" {
		validateJSON = jsonOutputFlag(flags) // piped, validate always prints JSON
		scopeFlagHelp(flags, []string{"spec", "output"})
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if args[0] == "validate" {
		if m := writerMode(os.Stdout); m.Interactive && *receiptPath == "" && !*validateJSON {
			return validateAtTerminal(m, os.Stdout, *path)
		}
	}
	spec, err := loadAppSpec(*path)
	if err != nil {
		return err
	}
	if args[0] == "validate" {
		if *receiptPath != "" {
			receipt, err := agent.LoadContainerReceipt(*receiptPath)
			if err != nil {
				return err
			}
			if err := receipt.Validate(spec); err != nil {
				return err
			}
		}
		digest, err := spec.Digest()
		if err != nil {
			return err
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"valid": true, "spec_sha256": digest, "image": spec.Image})
		return nil
	}
	if *port == 0 {
		*port = spec.Port
	}
	var ids []string
	if *gpus != "" {
		ids = strings.Split(*gpus, ",")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "contained-gateway" {
		if *dev || *port != spec.Port {
			return errors.New("container entry cannot use development commands or remap the app port")
		}
		receipt, err := agent.LoadContainerReceipt(*receiptPath)
		if err != nil {
			return err
		}
		replica, err := agent.NewContainedAppReplica(spec, receipt, ids, nil)
		if err != nil {
			return err
		}
		if *usagePath == "" {
			*usagePath = filepath.Join(os.TempDir(), "semaphore-contained-"+spec.Name+"-usage.jsonl")
		}
		return serveGateway(ctx, replica, spec, *control, *sessionAddress, *tenant, os.Getenv("SEMA_APP_CONTROL_TOKEN"), os.Getenv("SEMA_APP_SESSION_TOKEN"), *usagePath)
	}
	if args[0] == "gateway" {
		if *usagePath == "" {
			*usagePath = filepath.Join(os.TempDir(), "semaphore-"+spec.Name+"-usage.jsonl")
		}
		if !*dev {
			factory, err := replicaFactory(spec, *port, ids, agent.AppReplicaOptions{})
			if err != nil {
				return err
			}
			return serveGateway(ctx, nil, spec, *control, *sessionAddress, *tenant, os.Getenv("SEMA_APP_CONTROL_TOKEN"), os.Getenv("SEMA_APP_SESSION_TOKEN"), *usagePath, gatewayPoolOptions{Factory: factory, IdleTimeout: *scaleDown})
		}
		if spec.Scaling.MaxReplicas != 1 {
			return errors.New("development command gateway requires max_replicas=1; use containers for port-mapped scaling")
		}
	}
	replica, err := agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: *port, GPUs: ids, DevCommand: *dev, BaselineWaitS: 60})
	if err != nil {
		return err
	}
	if args[0] == "gateway" {
		return serveGateway(ctx, replica, spec, *control, *sessionAddress, *tenant, os.Getenv("SEMA_APP_CONTROL_TOKEN"), os.Getenv("SEMA_APP_SESSION_TOKEN"), *usagePath)
	}
	return serve(ctx, replica, *control, os.Getenv("SEMA_APP_CONTROL_TOKEN"))
}

type replicaControl interface {
	Start(context.Context) error
	Recycle(context.Context) error
	Ready() bool
	Endpoint() string
	Close(context.Context) error
}

func serve(ctx context.Context, replica replicaControl, address, token string) (result error) {
	if len(token) < 32 {
		return errors.New("SEMA_APP_CONTROL_TOKEN of at least 32 characters required")
	}
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("control address must be loopback")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		result = errors.Join(result, replica.Close(cleanup))
	}()
	if err := replica.Start(ctx); err != nil {
		return err
	}
	server := &http.Server{Handler: controlHandler(replica, token), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("app replica ready", "endpoint", replica.Endpoint(), "control", listener.Addr().String())
	select {
	case <-ctx.Done():
		_ = server.Close()
		err = <-done
	case err = <-done:
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func controlHandler(replica replicaControl, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{"ready": replica.Ready(), "endpoint": replica.Endpoint()}
		if source, ok := replica.(interface{ ExecutionStatus() map[string]any }); ok {
			body["execution"] = source.ExecutionStatus()
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("POST /recycle", func(w http.ResponseWriter, r *http.Request) {
		if err := replica.Recycle(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// managedReplica routes operator recycling through the admission authority too.
type managedReplica struct {
	replicaControl
	controller *appcontrol.Controller
}

func (r managedReplica) Recycle(ctx context.Context) error { return r.controller.RecycleIdle(ctx) }
func (r managedReplica) ExecutionStatus() map[string]any {
	if source, ok := r.replicaControl.(interface{ ExecutionStatus() map[string]any }); ok {
		return source.ExecutionStatus()
	}
	return nil
}

func (r managedReplica) Ready() bool {
	state := r.controller.Snapshot()
	return state.Draining == 0 && state.Failed == 0 && r.replicaControl.Ready()
}

func serveGateway(ctx context.Context, replica appcontrol.ManagedReplica, spec appspec.Spec, controlAddress, sessionAddress, tenant, controlToken, sessionToken, usagePath string, poolOptions ...gatewayPoolOptions) (result error) {
	if tenant == "" || len(controlToken) < 32 || len(sessionToken) < 32 || controlToken == sessionToken {
		return errors.New("gateway requires a tenant and distinct control/session tokens of at least 32 characters")
	}
	if !localGatewayProtocol(spec.Protocol) {
		return errors.New("this gateway implements websocket and http_stream apps; webrtc apps need the hosted gateway")
	}
	for _, address := range []string{controlAddress, sessionAddress} {
		host, _, err := net.SplitHostPort(address)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			return errors.New("local app gateway and control must bind loopback")
		}
	}
	usage, err := appcontrol.OpenUsageLog(usagePath)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, usage.Close()) }()
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	cfg := appcontrol.Config{Lifetime: lifetime, Spec: spec, Usage: usage.Record}
	if len(poolOptions) > 0 {
		cfg.Factory = poolOptions[0].Factory
		cfg.IdleTimeout = poolOptions[0].IdleTimeout
	} else {
		cfg.Replicas = []appcontrol.Replica{replica}
	}
	controller, err := appcontrol.New(cfg)
	if err != nil {
		return err
	}
	var controlReplica replicaControl = replica
	if len(poolOptions) > 0 {
		controlReplica = poolControl{controller: controller, endpoint: localSessionURL(spec, sessionAddress)}
	}
	cleanupTimeout := time.Duration(spec.Health.StartupTimeoutS+90) * time.Second
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: controller, Policies: []gateway.AppPolicy{{TenantID: tenant, Token: sessionToken, Apps: []string{spec.Name}}}, CleanupTimeout: cleanupTimeout, Logger: slog.Default()})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), cleanupTimeout)
		defer done()
		cancel()
		result = errors.Join(result, proxy.Close(cleanup))
		result = errors.Join(result, controlReplica.Close(cleanup))
	}()
	sessionListener, err := net.Listen("tcp", sessionAddress)
	if err != nil {
		return err
	}
	defer func() { _ = sessionListener.Close() }()
	controlListener, err := net.Listen("tcp", controlAddress)
	if err != nil {
		return err
	}
	defer func() { _ = controlListener.Close() }()

	if err := controlReplica.Start(ctx); err != nil {
		return err
	}
	managed := managedReplica{replicaControl: controlReplica, controller: controller}
	controlMux := http.NewServeMux()
	controlMux.Handle("/", controlHandler(managed, controlToken))
	controlMux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+controlToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"usage": usage.Totals(), "admission": controller.Snapshot()})
	})
	sessionServer := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	controlServer := &http.Server{Handler: controlMux, ReadHeaderTimeout: 5 * time.Second}
	defer func() { _ = sessionServer.Close() }()
	defer func() { _ = controlServer.Close() }()
	done := make(chan error, 2)
	go func() { done <- sessionServer.Serve(sessionListener) }()
	go func() { done <- controlServer.Serve(controlListener) }()
	slog.Info("admitted app gateway ready", "app", spec.Name, "listen", sessionListener.Addr().String(), "control", controlListener.Addr().String())
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// localGatewayProtocol reports whether the local gateway serves an app's transport: WebSocket
// sessions and streaming HTTP requests. WebRTC needs the hosted signaling and relay path.
func localGatewayProtocol(protocol string) bool {
	return protocol == "websocket" || protocol == "http_stream"
}

// localSessionURL is where a client reaches the app through the local gateway: the WebSocket
// session route, or the streaming route followed by the app's own path.
func localSessionURL(spec appspec.Spec, address string) string {
	if spec.Protocol == "http_stream" {
		return "http://" + address + "/v1/apps/" + spec.Name + "/stream" + spec.Path
	}
	return "ws://" + address + "/v1/apps/" + spec.Name + "/sessions"
}

type gatewayPoolOptions struct {
	Factory     appcontrol.ReplicaFactory
	IdleTimeout time.Duration
}
type poolControl struct {
	controller *appcontrol.Controller
	endpoint   string
}

func (p poolControl) Start(ctx context.Context) error   { return p.controller.Start(ctx) }
func (p poolControl) Close(ctx context.Context) error   { return p.controller.Close(ctx) }
func (p poolControl) Ready() bool                       { return p.controller.Ready() }
func (p poolControl) Endpoint() string                  { return p.endpoint }
func (p poolControl) Recycle(ctx context.Context) error { return p.controller.RecycleIdle(ctx) }

// Resources are preallocated by the operator; scaling never invents GPUs or overlaps them.
func replicaFactory(spec appspec.Spec, basePort int, gpus []string, opts agent.AppReplicaOptions) (appcontrol.ReplicaFactory, error) {
	if basePort < 1 || basePort > 65535 || basePort+spec.Scaling.MaxReplicas-1 > 65535 {
		return nil, errors.New("app pool: published port range exceeds bounds")
	}
	if len(gpus) != spec.GPU.Count*spec.Scaling.MaxReplicas {
		return nil, errors.New("app pool: allocate distinct GPUs for max_replicas times gpu.count")
	}
	seen := map[string]bool{}
	for _, id := range gpus {
		if id == "" || strings.ContainsAny(id, ",=\r\n\x00") || strings.TrimSpace(id) != id || seen[id] {
			return nil, errors.New("app pool: invalid or shared GPU allocation")
		}
		seen[id] = true
	}
	gpus = append([]string(nil), gpus...)
	return func(_ context.Context, index int) (appcontrol.ManagedReplica, error) {
		if index < 0 || index >= spec.Scaling.MaxReplicas {
			return nil, errors.New("app pool: invalid allocation index")
		}
		allocation := opts
		allocation.HostPort = basePort + index
		allocation.GPUs = gpus[index*spec.GPU.Count : (index+1)*spec.GPU.Count]
		allocation.BaselineWaitS = 60
		return agent.NewAppReplica(spec, allocation)
	}, nil
}
