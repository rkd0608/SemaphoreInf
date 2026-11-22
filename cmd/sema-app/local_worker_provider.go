package main

import (
	"context"
	"errors"
	"fmt"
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
// Docker as an EC2 worker would. Each worker enrolls itself by claiming its challenge from the
// API (ADR-091), as an EC2 worker does. Its proof is only its provider reference, so the API
// accepts it only with SEMA_WORKER_LOCAL_IDENTITY on a loopback stack.
//
// Each worker's process ID is recorded in its directory, so a restarted controller lists and
// terminates the workers an earlier one started, as a cloud provider lists its instances. A
// worker that had not finished enrolling cannot be enrolled again; it exits on its own enrollment
// timeout, and the listing then reports it gone.
type localWorkerProvider struct {
	cfg     localWorkerConfig
	mu      sync.Mutex
	workers map[string]*localWorker // by provider reference
	// booting holds created workers whose process waits out the boot-delay fault.
	booting map[string]*bootingWorker
	created map[string]time.Time
}

type bootingWorker struct {
	allocation string
	cancelled  bool
}

type localWorkerConfig struct {
	// Binary is the sema-app executable each worker runs.
	Binary string
	// APIURL is the numeric loopback API the workers enroll with.
	APIURL string
	// WorkDir holds one directory per worker: its artifact store and its log.
	WorkDir string
	// Docker lists the app containers a worker leaves.
	Docker string
	// Faults inject cloud timing and enrollment failures (fault workloads only).
	Faults localWorkerFaults
	// Name is the platform name reported for these workers; empty means "local". A catalog
	// placement standing in for a cloud sets "local-<name>".
	Name string
	// RefuseFile, when set and present, makes each create a definite capacity refusal.
	RefuseFile string
}

// Local workers declare no launch profile. A profiled allocation must enroll with a verified
// private, non-loopback route; an unprofiled one advertises its own loopback ingress, as the
// local real-worker tests do.

type localWorker struct {
	allocation string
	pid        int
	// cmd and done are set for workers this provider started; an adopted worker has neither.
	cmd  *exec.Cmd
	done chan struct{}
}

func newLocalWorkerProvider(cfg localWorkerConfig) (*localWorkerProvider, error) {
	if _, err := localOrganizationHTTPClient(cfg.APIURL); err != nil {
		return nil, errors.New("local provider requires a numeric loopback SEMA_API_URL")
	}
	if cfg.Binary == "" || cfg.WorkDir == "" {
		return nil, errors.New("local provider requires the sema-app binary and --work-dir")
	}
	if cfg.Docker == "" {
		cfg.Docker = "docker"
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return nil, err
	}
	p := &localWorkerProvider{
		cfg: cfg, workers: map[string]*localWorker{}, booting: map[string]*bootingWorker{}, created: map[string]time.Time{},
	}
	p.adopt()
	return p, nil
}

// adopt registers the live workers an earlier provider on this directory started.
func (p *localWorkerProvider) adopt() {
	entries, err := os.ReadDir(p.cfg.WorkDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		ref := entry.Name()
		allocation, ok := strings.CutPrefix(ref, "local-")
		if !ok || !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(p.cfg.WorkDir, ref, "pid"))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid < 2 || !workerAlive(pid, allocation) {
			continue
		}
		p.workers[ref] = &localWorker{allocation: allocation, pid: pid}
		slog.Info("adopted local worker", "allocation", allocation, "pid", pid)
	}
}

// workerAlive reports whether pid is still this allocation's prepared-worker process, so a
// reused process ID is never mistaken for the worker.
func workerAlive(pid int, allocation string) bool {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	return err == nil && strings.Contains(string(out), "prepared-worker --allocation "+allocation+" ")
}

// PreparedWorkerCapabilities declares the hosted placement contract so organization revisions
// place here. The local host does not provide VM isolation; it stands in for one that does.
// ProviderName is the platform's name for local workers (ADR-104).
func (p *localWorkerProvider) ProviderName() string {
	if p.cfg.Name != "" {
		return p.cfg.Name
	}
	return "local"
}

func (p *localWorkerProvider) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	// UDPIngress: each worker publishes a loopback UDP port for a WebRTC app's ICE.
	return appdir.PreparedWorkerCapabilities{
		VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true, UDPIngress: true,
	}
}

func (p *localWorkerProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, fmt.Errorf("local provider runs prepared organization revisions only: %w", appdir.ErrNotCreated)
}

// CreatePreparedRevision starts one worker process, which enrolls itself.
func (p *localWorkerProvider) CreatePreparedRevision(_ context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if req.AllocationID == "" || req.Revision == "" || req.ResolvedImage == nil || req.AgentToken != "" {
		return appdir.CreateResult{}, fmt.Errorf("create request is not an exact prepared release: %w", appdir.ErrNotCreated)
	}
	if p.cfg.RefuseFile != "" {
		if _, err := os.Stat(p.cfg.RefuseFile); err == nil {
			return appdir.CreateResult{}, fmt.Errorf("%w: local placement %s is refusing new workers", appdir.ProviderCapacityUnavailable, p.ProviderName())
		}
	}
	ref := "local-" + req.AllocationID
	p.mu.Lock()
	defer p.mu.Unlock()
	_, live := p.workers[ref]
	if _, booting := p.booting[ref]; live || booting {
		return appdir.CreateResult{}, fmt.Errorf("allocation %s already has a worker: %w", req.AllocationID, appdir.ErrNotCreated)
	}
	p.created[ref] = time.Now()
	if delay := p.cfg.Faults.BootDelay; delay > 0 {
		b := &bootingWorker{allocation: req.AllocationID}
		p.booting[ref] = b
		time.AfterFunc(delay, func() { p.finishBoot(ref, b) })
		return appdir.CreateResult{Ref: ref}, nil
	}
	w, err := p.start(req.AllocationID, ref)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("start local worker: %v: %w", err, appdir.ErrNotCreated)
	}
	p.workers[ref] = w
	return appdir.CreateResult{Ref: ref}, nil
}

// finishBoot starts a booting worker's process unless it was terminated while booting.
func (p *localWorkerProvider) finishBoot(ref string, b *bootingWorker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b.cancelled {
		return
	}
	delete(p.booting, ref)
	w, err := p.start(b.allocation, ref)
	if err != nil {
		slog.Warn("local worker failed to start after its boot delay", "allocation", b.allocation, "error", err)
		return
	}
	p.workers[ref] = w
}

func (p *localWorkerProvider) start(allocation, ref string) (*localWorker, error) {
	dir := filepath.Join(p.cfg.WorkDir, ref)
	store := filepath.Join(dir, "store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		return nil, err
	}
	ports, err := freeLoopbackPorts(2)
	if err != nil {
		return nil, err
	}
	icePort, err := freeLoopbackUDPPort()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(p.cfg.Binary, "prepared-worker", "--allocation", allocation, "--artifact-root", store,
		"--base-port", strconv.Itoa(ports[0]), "--ingress-port", strconv.Itoa(ports[1]),
		"--ice-udp-port", strconv.Itoa(icePort), "--ttl", "10s",
		"--enroll-self", "--identity", "local-test", "--provider-ref", claimedRef(ref, p.cfg.Faults.NoEnroll))
	cmd.Env = append(workerEnvironment(os.Environ()), "SEMA_API_URL="+p.cfg.APIURL)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return nil, err
	}
	w := &localWorker{allocation: allocation, pid: cmd.Process.Pid, cmd: cmd, done: make(chan struct{})}
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(w.pid)), 0o600); err != nil {
		slog.Warn("record local worker pid", "allocation", allocation, "error", err)
	}
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(w.done)
	}()
	return w, nil
}

// claimedRef is the provider reference a worker claims to run as. With the no-enroll fault it
// claims another, so the API refuses each claim as it refuses a machine whose identity does
// not match its allocation, and the worker never becomes ready.
func claimedRef(ref string, refused bool) string {
	if refused {
		return "unverified-" + ref
	}
	return ref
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

// List reports each worker as running until its process and its labelled containers are gone.
// With the list-lag fault, a new worker is left out for a while, as a cloud listing lags.
func (p *localWorkerProvider) List(ctx context.Context, _ string) ([]appdir.ProviderResource, error) {
	return p.describe(ctx, "", true)
}

// InspectRef looks one worker up directly. Like EC2's inspection, it is not subject to the
// listing lag, so the controller can tell a lagging listing from a lost worker.
func (p *localWorkerProvider) InspectRef(ctx context.Context, ref string) (appdir.ProviderResource, bool, error) {
	found, err := p.describe(ctx, ref, false)
	if err != nil || len(found) == 0 {
		return appdir.ProviderResource{}, false, err
	}
	return found[0], true, nil
}

// InspectAllocation returns the worker for one allocation, looked up directly.
func (p *localWorkerProvider) InspectAllocation(ctx context.Context, _, allocation string) ([]appdir.ProviderResource, error) {
	return p.describe(ctx, "local-"+allocation, false)
}

// describe reports workers (one when only is set), leaving lagging ones out when lag applies.
func (p *localWorkerProvider) describe(ctx context.Context, only string, lag bool) ([]appdir.ProviderResource, error) {
	p.mu.Lock()
	hidden := func(ref string) bool {
		return (only != "" && ref != only) ||
			(lag && p.cfg.Faults.ListLag > 0 && time.Since(p.created[ref]) < p.cfg.Faults.ListLag)
	}
	workers := make(map[string]*localWorker, len(p.workers))
	for ref, w := range p.workers {
		if !hidden(ref) {
			workers[ref] = w
		}
	}
	out := make([]appdir.ProviderResource, 0, len(workers)+len(p.booting))
	for ref, b := range p.booting {
		if !hidden(ref) {
			phase := appdir.PhasePending
			if b.cancelled {
				phase = appdir.PhaseTerminal
			}
			out = append(out, appdir.ProviderResource{AllocationID: b.allocation, Ref: ref, Running: !b.cancelled, Phase: phase})
		}
	}
	p.mu.Unlock()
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
	if b, booting := p.booting[ref]; booting {
		b.cancelled = true
		p.mu.Unlock()
		return nil
	}
	w, ok := p.workers[ref]
	p.mu.Unlock()
	if !ok || exited(w) {
		return nil
	}
	if err := syscall.Kill(w.pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func exited(w *localWorker) bool {
	if w.done == nil {
		return !workerAlive(w.pid, w.allocation)
	}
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
	defer func() { _ = conn.Close() }()
	return conn.LocalAddr().(*net.UDPAddr).Port, nil
}
