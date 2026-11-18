package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// localWorkerProvider is the local stack's stand-in for a GPU cloud (Plan 20). Each prepared
// allocation is one real `sema-app prepared-worker` process on this host, running the app in
// Docker as an EC2 worker would. The provider also performs the operator's enrollment relay,
// which Systems Manager carries on EC2. Its workers prove only their provider reference, so
// the API accepts them only with SEMA_WORKER_LOCAL_IDENTITY on a loopback stack.
//
// Workers are children of the controller. One that outlives a controller restart cannot be
// enrolled or listed again, and the dead-start rules release its allocation.
type localWorkerProvider struct {
	cfg     localWorkerConfig
	mu      sync.Mutex
	workers map[string]*localWorker // by provider reference
}

type localWorkerConfig struct {
	// Binary is the sema-app executable each worker runs.
	Binary string
	// APIURL is the numeric loopback API the workers and the relay use.
	APIURL, AdminToken string
	// WorkDir holds one directory per worker: its artifact store and its log.
	WorkDir string
	// Docker lists the app containers a worker leaves; RelayRetry spaces enrollment attempts.
	Docker     string
	RelayRetry time.Duration
}

// Local workers declare no launch profile. A profiled allocation must enroll with a verified
// private, non-loopback route; an unprofiled one advertises its own loopback ingress, as the
// local real-worker tests do.
const localRelayWindow = 2 * time.Minute

type localWorker struct {
	allocation string
	cmd        *exec.Cmd
	done       chan struct{}
}

func newLocalWorkerProvider(cfg localWorkerConfig) (*localWorkerProvider, error) {
	if _, err := localOrganizationHTTPClient(cfg.APIURL); err != nil {
		return nil, errors.New("local provider requires a numeric loopback SEMA_API_URL")
	}
	if len(cfg.AdminToken) < 32 || cfg.Binary == "" || cfg.WorkDir == "" {
		return nil, errors.New("local provider requires SEMA_APP_ADMIN_TOKEN, the sema-app binary and --work-dir")
	}
	if cfg.Docker == "" {
		cfg.Docker = "docker"
	}
	if cfg.RelayRetry <= 0 {
		cfg.RelayRetry = time.Second
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return nil, err
	}
	return &localWorkerProvider{cfg: cfg, workers: map[string]*localWorker{}}, nil
}

// PreparedWorkerCapabilities declares the hosted placement contract so organization revisions
// place here. The local host does not provide VM isolation; it stands in for one that does.
func (p *localWorkerProvider) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	// UDPIngress: each worker publishes a loopback UDP port for a WebRTC app's ICE.
	return appdir.PreparedWorkerCapabilities{
		VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true, UDPIngress: true,
	}
}

func (p *localWorkerProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, fmt.Errorf("local provider runs prepared organization revisions only: %w", appdir.ErrNotCreated)
}

// CreatePreparedRevision starts one worker process and relays its enrollment in the background.
func (p *localWorkerProvider) CreatePreparedRevision(_ context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if req.AllocationID == "" || req.Revision == "" || req.ResolvedImage == nil || req.AgentToken != "" {
		return appdir.CreateResult{}, fmt.Errorf("create request is not an exact prepared release: %w", appdir.ErrNotCreated)
	}
	ref := "local-" + req.AllocationID
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.workers[ref]; ok {
		return appdir.CreateResult{}, fmt.Errorf("allocation %s already has a worker: %w", req.AllocationID, appdir.ErrNotCreated)
	}
	w, stdin, stdout, err := p.start(req.AllocationID, ref)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("start local worker: %v: %w", err, appdir.ErrNotCreated)
	}
	p.workers[ref] = w
	go p.enroll(w, stdin, stdout)
	return appdir.CreateResult{Ref: ref}, nil
}

func (p *localWorkerProvider) start(allocation, ref string) (*localWorker, io.WriteCloser, *bufio.Reader, error) {
	dir := filepath.Join(p.cfg.WorkDir, ref)
	store := filepath.Join(dir, "store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		return nil, nil, nil, err
	}
	ports, err := freeLoopbackPorts(2)
	if err != nil {
		return nil, nil, nil, err
	}
	icePort, err := freeLoopbackUDPPort()
	if err != nil {
		return nil, nil, nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, nil, err
	}
	cmd := exec.Command(p.cfg.Binary, "prepared-worker", "--allocation", allocation, "--artifact-root", store,
		"--base-port", strconv.Itoa(ports[0]), "--ingress-port", strconv.Itoa(ports[1]),
		"--ice-udp-port", strconv.Itoa(icePort), "--ttl", "10s",
		"--enroll-stdio", "--identity", "local-test", "--provider-ref", ref)
	cmd.Env = append(workerEnvironment(os.Environ()), "SEMA_API_URL="+p.cfg.APIURL)
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = log.Close()
		return nil, nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = log.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return nil, nil, nil, err
	}
	w := &localWorker{allocation: allocation, cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(w.done)
	}()
	return w, stdin, bufio.NewReader(out), nil
}

// workerEnvironment keeps the controller's own credentials out of the worker process.
func workerEnvironment(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if name == "SEMA_APP_ADMIN_TOKEN" || name == "SEMA_API_URL" || name == "SEMA_WORKER_ARTIFACT_TOKEN" ||
			strings.HasPrefix(name, "SEMA_APP_") && strings.HasSuffix(name, "_KEY") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// enroll relays the worker's key to the API until a challenge is issued. The API refuses
// until the allocator has recorded this worker's provider reference, so early refusals retry.
func (p *localWorkerProvider) enroll(w *localWorker, stdin io.WriteCloser, stdout *bufio.Reader) {
	defer func() { _ = stdin.Close() }()
	logger := slog.With("allocation", w.allocation)
	line, err := stdout.ReadBytes('\n')
	if err != nil {
		logger.Warn("local worker exited before enrollment", "error", err)
		return
	}
	client, err := preparedWorkerHTTPClient(p.cfg.APIURL)
	if err != nil {
		logger.Warn("local worker relay client", "error", err)
		return
	}
	deadline := time.Now().Add(localRelayWindow)
	for {
		var challenge bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err = relayWorkerChallenge(ctx, client, p.cfg.APIURL, p.cfg.AdminToken, w.allocation, bytes.NewReader(line), &challenge)
		cancel()
		if err == nil {
			if _, err := stdin.Write(challenge.Bytes()); err != nil {
				logger.Warn("local worker challenge delivery", "error", err)
			}
			go func() { _, _ = io.Copy(io.Discard, stdout) }()
			return
		}
		select {
		case <-w.done:
			return
		case <-time.After(p.cfg.RelayRetry):
		}
		if time.Now().After(deadline) {
			logger.Warn("local worker enrollment gave up", "error", err)
			return
		}
	}
}

// List reports each worker as running until its process and its labelled containers are gone.
func (p *localWorkerProvider) List(ctx context.Context, _ string) ([]appdir.ProviderResource, error) {
	p.mu.Lock()
	workers := make(map[string]*localWorker, len(p.workers))
	for ref, w := range p.workers {
		workers[ref] = w
	}
	p.mu.Unlock()
	out := make([]appdir.ProviderResource, 0, len(workers))
	for ref, w := range workers {
		running := !exited(w)
		if !running {
			left, err := p.containers(ctx, w.allocation)
			if err != nil {
				return nil, err
			}
			running = left
		}
		out = append(out, appdir.ProviderResource{AllocationID: w.allocation, Ref: ref, Running: running})
	}
	return out, nil
}

func (p *localWorkerProvider) containers(ctx context.Context, allocation string) (bool, error) {
	out, err := exec.CommandContext(ctx, p.cfg.Docker, "ps", "-aq", "--filter", "label=semaphore.agent="+allocation).Output()
	if err != nil {
		return false, fmt.Errorf("list local worker containers: %w", err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// Terminate asks the worker to stop. It drains and removes its own containers; the listing
// confirms termination once they are gone.
func (p *localWorkerProvider) Terminate(_ context.Context, ref string) error {
	p.mu.Lock()
	w, ok := p.workers[ref]
	p.mu.Unlock()
	if !ok || exited(w) {
		return nil
	}
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func exited(w *localWorker) bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func freeLoopbackPorts(n int) ([]int, error) {
	listeners := make([]net.Listener, 0, n)
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	ports := make([]int, 0, n)
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

// freeLoopbackUDPPort picks a free loopback UDP port for a worker's WebRTC ICE, as an EC2
// worker publishes one on its private address.
func freeLoopbackUDPPort() (int, error) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).Port, nil
}
