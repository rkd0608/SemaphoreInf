package appapi

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

const preparedAgentTokenPrefix = "ae_"

// The remote prepared worker records startup phases and confirms stops like a local worker.
var (
	_ appdir.StartupReporter     = (*PreparedWorkerClient)(nil)
	_ appdir.RetirementDirectory = (*PreparedWorkerClient)(nil)
	_ appdir.StartupReporter     = appdir.PreparedWorkerDirectory{}
	_ appdir.RetirementDirectory = appdir.PreparedWorkerDirectory{}
)

// preparedWorkerStore backs the agent API for prepared allocations. Their epoch credential
// names one allocation incarnation and dispatches only to that allocation's directory.
type preparedWorkerStore interface {
	PreparedWorkerForToken(context.Context, string) (appdir.Member, error)
	PreparedWorkers() appdir.PreparedWorkerDirectory
}

func (s *Server) preparedAgentCall(w http.ResponseWriter, r *http.Request, store preparedWorkerStore, path string) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	m, err := store.PreparedWorkerForToken(ctx, bearer(r))
	if err != nil {
		reply(w, http.StatusUnauthorized, nil, "valid prepared worker credential required")
		return
	}
	if path == "join" {
		reply(w, http.StatusForbidden, nil, "prepared workers join through worker enrollment")
		return
	}
	var req agentRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		reply(w, http.StatusBadRequest, nil, "invalid agent request")
		return
	}
	// The credential speaks only for its own allocation and only at the epoch that received it.
	if req.Member.ID != m.ID || req.Member.Kind != appdir.KindAgent || req.Member.Epoch != m.Epoch {
		reply(w, http.StatusForbidden, nil, "credential does not authorize this agent epoch")
		return
	}
	if req.Member.TTL < time.Second || req.Member.TTL > 5*time.Minute {
		reply(w, http.StatusBadRequest, nil, "agent lease must be between 1s and 5m")
		return
	}
	m.TTL = req.Member.TTL
	d := store.PreparedWorkers()
	var data any
	switch path {
	case "renew":
		if len(req.IngressCSR) != 0 {
			if s.workerIngress == nil {
				reply(w, http.StatusServiceUnavailable, nil, "worker ingress authority is not configured")
				return
			}
			csr, parseErr := x509.ParseCertificateRequest(req.IngressCSR)
			if parseErr != nil || csr.CheckSignature() != nil {
				reply(w, http.StatusBadRequest, nil, "valid worker ingress key request required")
				return
			}
		}
		err = d.Renew(ctx, m)
		if err == nil && len(req.IngressCSR) != 0 {
			var cert []byte
			cert, err = d.RenewIngress(ctx, m, s.workerIngress, req.IngressCSR, workerIngressLifetime)
			data = workerIngressRenewal{Certificate: cert, CA: s.workerIngress.CA()}
		}
	case "leave":
		err = d.Leave(ctx, m)
	case "replicas":
		data, err = d.Replicas(ctx, m)
	case "claim":
		rec, rep, ok, claimErr := d.ClaimSlot(ctx, m, req.Claim)
		data, err = claimResponse{Record: rec, Replica: rep, Claimed: ok}, claimErr
	case "transition":
		err = d.Transition(ctx, m, req.ReplicaID, req.From, req.To)
	case "logs":
		err = d.PutLogs(ctx, m, req.ReplicaID, req.Tail)
	case "log_batch":
		data, err = putLogBatch(ctx, d, req)
	case "gpu_sample":
		data, err = putGPUSample(ctx, d, req)
	case "agent_log":
		err = s.putAgentLog(ctx, d, m, req.AgentLog)
	case "startup_phase":
		err = d.RecordStartupPhase(ctx, m, req.ReplicaID, req.Phase)
	case "image_identity":
		err = d.RecordRunningImage(ctx, m, req.ReplicaID, req.Image)
	case "recycle_phase":
		err = d.RecordRecyclePhase(ctx, m, req.ReplicaID, req.Phase)
	case "release_evidence":
		if req.ReleaseEvidence == nil {
			reply(w, http.StatusBadRequest, nil, "release evidence required")
			return
		}
		err = d.RecordReleaseEvidence(ctx, m, req.ReplicaID, req.Generation, *req.ReleaseEvidence)
	case "startup_failure":
		if req.Report == nil {
			reply(w, http.StatusBadRequest, nil, "startup report required")
			return
		}
		err = d.RecordStartupFailure(ctx, m, req.ReplicaID, *req.Report)
	case "recycle_failure":
		if req.RecycleReport == nil {
			reply(w, http.StatusBadRequest, nil, "recycle report required")
			return
		}
		err = d.RecordRecycleFailure(ctx, m, req.ReplicaID, *req.RecycleReport)
	case "retire":
		err = d.BeginRetirement(ctx, m, req.ReplicaID)
	case "stopped":
		if len(req.IDs) == 0 || len(req.IDs) > 16 {
			reply(w, http.StatusBadRequest, nil, "between 1 and 16 stopped replica IDs required")
			return
		}
		err = d.ConfirmStopped(ctx, m, req.IDs)
	case "reaped":
		err = d.ConfirmReaped(ctx, m)
	case startupCacheOpLookup, startupCacheOpUpload, startupCacheOpRegister, startupCacheOpOutcome:
		data, err = serveStartupCache(ctx, s.startupCacheObjects(), d, m, path, req)
		if errors.Is(err, errStartupCacheUnavailable) {
			reply(w, http.StatusServiceUnavailable, nil, startupCacheUnconfigured)
			return
		}
	case "secrets":
		// Opened with the organization secret sealer: KMS when configured (CORE-02e).
		if s.orgSealer == nil {
			reply(w, http.StatusServiceUnavailable, nil, "runtime secret delivery is not configured")
			return
		}
		values, secretErr := d.ReplicaRuntimeSecrets(ctx, m, req.ReplicaID, s.orgSealer)
		defer appsecret.ClearRuntimeSecrets(values)
		if errors.Is(secretErr, appdir.ErrRevisionSecretsUnavailable) {
			secretErr = appdir.ErrStateConflict
		}
		data, err = values, secretErr
	default:
		reply(w, http.StatusNotFound, nil, "unknown agent operation")
		return
	}
	if errors.Is(err, appdir.ErrNotFound) {
		err = appdir.ErrFenced // the allocation stopped running under this incarnation
	}
	s.agentReply(w, data, err)
}

type workerIngressRenewal struct {
	Certificate []byte `json:"ingress_certificate"`
	CA          []byte `json:"ingress_ca"`
}

// PreparedWorkerClient is a prepared allocation's directory over the control-plane API. Join
// redeems the enrollment credential for an epoch credential, which every later call uses.
type PreparedWorkerClient struct {
	lifecycle                sync.Mutex // serialize Join/renewal CSR generation and certificate installation
	renewAt                  time.Time
	base, allocation, worker string
	http                     *http.Client
	afterJoin                func(context.Context, appdir.Member) error
	beforeLeave              func(context.Context)
	setLinkGateways          func(identity string, addresses []string) error
	ingress                  WorkerIngress
	mu                       sync.Mutex
	agent                    *AgentClient
	member                   appdir.Member
	expectedHostAssignment   *appdir.HostAssignment
}

// WorkerIngress is the worker's mutual TLS ingress identity. Each join sends a new key request
// and installs the certificate the control plane issued for the new epoch.
type WorkerIngress interface {
	NewCSR() ([]byte, error)
	Install(identity string, certDER, caDER []byte) error
}

// PreparedWorkerOptions configures the trusted bootstrap. AfterJoin runs inside every Join,
// before the agent loop can claim, so each new epoch verifies its bundle before it serves.
type PreparedWorkerOptions struct {
	HTTP      *http.Client
	AfterJoin func(context.Context, appdir.Member) error
	// Ingress is required: the control plane issues each epoch's ingress certificate at join.
	Ingress WorkerIngress
	// SetLinkGateways applies the join's gateway list after installing its epoch certificate.
	// It is set by workers in link mode that use control-plane discovery.
	SetLinkGateways        func(identity string, addresses []string) error
	ExpectedHostAssignment *appdir.HostAssignment
	// BeforeLeave runs before a clean leave ends the epoch, while its credential still writes:
	// the worker sends its last log lines here.
	BeforeLeave func(context.Context)
}

func NewPreparedWorkerClientWith(base, allocation, workerToken string, opts PreparedWorkerOptions) (*PreparedWorkerClient, error) {
	if base == "" || allocation == "" || !strings.HasPrefix(workerToken, "aw_") || opts.Ingress == nil {
		return nil, errors.New("prepared worker client: control URL, allocation, enrollment credential and ingress identity required")
	}
	client := opts.HTTP
	if client == nil {
		client = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	var assigned *appdir.HostAssignment
	if opts.ExpectedHostAssignment != nil {
		a := *opts.ExpectedHostAssignment
		a.Devices = slices.Clone(a.Devices)
		assigned = &a
	}
	return &PreparedWorkerClient{
		base: strings.TrimRight(base, "/"), allocation: allocation, worker: workerToken,
		http: client, afterJoin: opts.AfterJoin, beforeLeave: opts.BeforeLeave, ingress: opts.Ingress, setLinkGateways: opts.SetLinkGateways, expectedHostAssignment: assigned,
	}, nil
}

func (c *PreparedWorkerClient) Join(ctx context.Context, kind, id, address string, ttl time.Duration) (appdir.Member, error) {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	if kind != appdir.KindAgent || id != c.allocation {
		return appdir.Member{}, errors.New("prepared worker client: joins only as its allocation's agent")
	}
	csr, err := c.ingress.NewCSR()
	if err != nil {
		return appdir.Member{}, err
	}
	body, err := json.Marshal(map[string]any{"address": address, "ttl_ms": ttl.Milliseconds(), "ingress_csr": csr})
	if err != nil {
		return appdir.Member{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.base+"/v1/worker-enrollment/"+url.PathEscape(c.allocation)+"/join", bytes.NewReader(body))
	if err != nil {
		return appdir.Member{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.worker)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return appdir.Member{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		OK   bool               `json:"ok"`
		Data PreparedWorkerJoin `json:"data"`
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound {
		// An expired enrollment credential or a released allocation needs a fresh enrollment.
		return appdir.Member{}, fmt.Errorf("prepared worker join: %s: %w", resp.Status, appdir.ErrUnauthorized)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil || !env.OK {
		return appdir.Member{}, fmt.Errorf("prepared worker join: %s", resp.Status)
	}
	if (env.Data.HostAssignment == nil) != (c.expectedHostAssignment == nil) || (env.Data.HostAssignment != nil && !env.Data.HostAssignment.SameReservation(*c.expectedHostAssignment)) {
		return appdir.Member{}, errors.New("prepared worker host assignment differs from delegated reservation")
	}
	agent, err := NewAgentClient(c.base, env.Data.AgentToken)
	if err != nil {
		return appdir.Member{}, err
	}
	agent.http = c.http
	member := env.Data.Member
	identity := ingress.WorkerIdentity(c.allocation, member.Epoch)
	if err := c.ingress.Install(identity, env.Data.IngressCertificate, env.Data.IngressCA); err != nil {
		return appdir.Member{}, fmt.Errorf("prepared worker epoch %d ingress: %w", member.Epoch, err)
	}
	if c.setLinkGateways != nil {
		if err := c.setLinkGateways(identity, env.Data.LinkGateways); err != nil {
			return appdir.Member{}, fmt.Errorf("prepared worker epoch %d links: %w", member.Epoch, err)
		}
	}
	c.mu.Lock()
	c.agent, c.member = agent, member
	c.renewAt = ingressRenewAt(env.Data.IngressCertificate, time.Now())
	c.mu.Unlock()
	if c.afterJoin != nil {
		// Checking or downloading weights can outlast the lease, and the verification it ends
		// with needs a live epoch, so the lease is renewed while the hook runs.
		stop := keepLeaseDuring(ctx, agent, member, ttl)
		err := c.afterJoin(ctx, member)
		stop()
		if err != nil {
			return appdir.Member{}, fmt.Errorf("prepared worker epoch %d: %w", member.Epoch, err)
		}
	}
	return member, nil
}

// leaseRenewer is the one call keepLeaseDuring needs.
type leaseRenewer interface {
	Renew(context.Context, appdir.Member) error
}

// keepLeaseDuring renews m's lease every third of ttl until stop is called. A failed renewal is
// retried at the next tick; if the lease is lost anyway, the work's verification is refused
// and the worker rejoins as before.
func keepLeaseDuring(ctx context.Context, agent leaseRenewer, m appdir.Member, ttl time.Duration) (stop func()) {
	every := max(ttl/3, 100*time.Millisecond)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := agent.Renew(ctx, m); err != nil && ctx.Err() == nil {
					slog.Warn("worker lease renewal during weight preparation failed", "epoch", m.Epoch, "error", err)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// Serving confirms that the current epoch has this replica ready at this generation. The
// worker's ingress calls it for every gateway connection before forwarding.
func (c *PreparedWorkerClient) Serving(ctx context.Context, replica string, generation int64) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	c.mu.Lock()
	member := c.member
	c.mu.Unlock()
	rows, err := a.Replicas(ctx, member)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.ID == replica && row.State == appdir.StateReady && row.Generation == generation {
			return nil
		}
	}
	return errors.New("prepared worker: replica generation is not serving")
}

// RecordStartupPhase and RecordStartupFailure make the client an appdir.StartupReporter, so
// the agent loop persists each startup phase and a safe terminal reason.
func (c *PreparedWorkerClient) RecordStartupPhase(ctx context.Context, m appdir.Member, replica string, phase appcontrol.StartupPhase) error {
	return c.call(ctx, "startup_phase", agentRequest{Member: m, ReplicaID: replica, Phase: phase})
}

// RecordRecyclePhase makes the client an appdir.RecyclePhaseReporter.
func (c *PreparedWorkerClient) RecordRecyclePhase(ctx context.Context, m appdir.Member, replica string, phase appcontrol.StartupPhase) error {
	return c.call(ctx, "recycle_phase", agentRequest{Member: m, ReplicaID: replica, Phase: phase})
}

func (c *PreparedWorkerClient) RecordReleaseEvidence(ctx context.Context, m appdir.Member, replica string, generation int64, evidence appcontrol.ReleaseEvidence) error {
	return c.call(ctx, "release_evidence", agentRequest{Member: m, ReplicaID: replica, Generation: generation, ReleaseEvidence: &evidence})
}

// RecordRecycleFailure makes the client an appdir.RecycleFailureReporter (OPS-03).
func (c *PreparedWorkerClient) RecordRecycleFailure(ctx context.Context, m appdir.Member, replica string, report appdir.RecycleFailureWrite) error {
	return c.call(ctx, "recycle_failure", agentRequest{Member: m, ReplicaID: replica, RecycleReport: &report})
}

var _ appdir.RecycleFailureReporter = (*PreparedWorkerClient)(nil)

// RecordRunningImage makes the client an appdir.RunningImageReporter (ADR-112).
func (c *PreparedWorkerClient) RecordRunningImage(ctx context.Context, m appdir.Member, replica, image string) error {
	return c.call(ctx, "image_identity", agentRequest{Member: m, ReplicaID: replica, Image: image})
}

var _ appdir.RunningImageReporter = (*PreparedWorkerClient)(nil)

func (c *PreparedWorkerClient) RecordStartupFailure(ctx context.Context, m appdir.Member, replica string, report appdir.StartupFailureWrite) error {
	return c.call(ctx, "startup_failure", agentRequest{Member: m, ReplicaID: replica, Report: &report})
}

// BeginRetirement, ConfirmStopped and ConfirmReaped make the client an
// appdir.RetirementDirectory: a replica is removed only after its stop is confirmed.
func (c *PreparedWorkerClient) BeginRetirement(ctx context.Context, m appdir.Member, replica string) error {
	return c.call(ctx, "retire", agentRequest{Member: m, ReplicaID: replica})
}

func (c *PreparedWorkerClient) ConfirmStopped(ctx context.Context, m appdir.Member, ids []string) error {
	return c.call(ctx, "stopped", agentRequest{Member: m, IDs: ids})
}

func (c *PreparedWorkerClient) ConfirmReaped(ctx context.Context, m appdir.Member) error {
	return c.call(ctx, "reaped", agentRequest{Member: m})
}

func (c *PreparedWorkerClient) call(ctx context.Context, path string, req agentRequest) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	return a.do(ctx, path, req, nil)
}

// RuntimeSecrets loads the pinned secret versions for this epoch's starting or recycling
// replica. The values stay in memory; the caller clears them after materialization.
func (c *PreparedWorkerClient) RuntimeSecrets(ctx context.Context, m appdir.Member, replica string) ([]appsecret.RuntimeSecret, error) {
	a, err := c.current()
	if err != nil {
		return nil, err
	}
	var values []appsecret.RuntimeSecret
	if err := a.do(ctx, "secrets", agentRequest{Member: m, ReplicaID: replica}, &values); err != nil {
		return nil, err
	}
	return values, nil
}

func (c *PreparedWorkerClient) current() (*AgentClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agent == nil {
		return nil, appdir.ErrFenced
	}
	return c.agent, nil
}

// ingressRenewAt leaves an hour (or a third of a short CA-clipped lifetime) for retries.
func ingressRenewAt(der []byte, now time.Time) time.Time {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return now
	}
	return leaf.NotAfter.Add(-min(time.Hour, leaf.NotAfter.Sub(now)/3))
}

func (c *PreparedWorkerClient) Renew(ctx context.Context, m appdir.Member) error {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	a, err := c.current()
	if err != nil {
		return err
	}
	if m.ID != c.member.ID || m.Kind != c.member.Kind || m.Epoch != c.member.Epoch {
		return appdir.ErrFenced
	}
	if time.Now().Before(c.renewAt) {
		return a.Renew(ctx, m)
	}
	csr, err := c.ingress.NewCSR()
	if err != nil {
		return err
	}
	var renewed workerIngressRenewal
	if err := a.do(ctx, "renew", agentRequest{Member: m, IngressCSR: csr}, &renewed); err != nil {
		return err
	}
	identity := ingress.WorkerIdentity(c.allocation, m.Epoch)
	if err := c.ingress.Install(identity, renewed.Certificate, renewed.CA); err != nil {
		return fmt.Errorf("worker ingress renewal: %w", err)
	}
	c.renewAt = ingressRenewAt(renewed.Certificate, time.Now())
	return nil
}

func (c *PreparedWorkerClient) Leave(ctx context.Context, m appdir.Member) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	if c.beforeLeave != nil {
		c.beforeLeave(ctx)
	}
	return a.Leave(ctx, m)
}

func (c *PreparedWorkerClient) Replicas(ctx context.Context, m appdir.Member) ([]appdir.Replica, error) {
	a, err := c.current()
	if err != nil {
		return nil, err
	}
	return a.Replicas(ctx, m)
}

func (c *PreparedWorkerClient) ClaimSlot(ctx context.Context, m appdir.Member, claim appdir.SlotClaim) (appdir.AppRecord, appdir.Replica, bool, error) {
	a, err := c.current()
	if err != nil {
		return appdir.AppRecord{}, appdir.Replica{}, false, err
	}
	return a.ClaimSlot(ctx, m, claim)
}

func (c *PreparedWorkerClient) Transition(ctx context.Context, m appdir.Member, replicaID, from, to string) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	return a.Transition(ctx, m, replicaID, from, to)
}

// PutGPUSample sends the worker's GPU reading through the current epoch credential.
func (c *PreparedWorkerClient) PutGPUSample(ctx context.Context, m appdir.Member, gpus []appdir.GPUReading) (appdir.GPUSampleResult, error) {
	a, err := c.current()
	if err != nil {
		return appdir.GPUSampleResult{}, err
	}
	return a.PutGPUSample(ctx, m, gpus)
}

// ShipAgentLog sends the agent's own WARN and ERROR lines for the current epoch. Before the
// first join it returns appdir.ErrFenced, and the caller keeps the lines for later.
func (c *PreparedWorkerClient) ShipAgentLog(ctx context.Context, b appdir.AgentLogBatch) error {
	c.mu.Lock()
	a, m := c.agent, c.member
	c.mu.Unlock()
	if a == nil {
		return appdir.ErrFenced
	}
	return a.do(ctx, "agent_log", agentRequest{Member: m, AgentLog: &b}, nil)
}

// PutLogBatch sends followed output through the current epoch credential.
func (c *PreparedWorkerClient) PutLogBatch(ctx context.Context, m appdir.Member, b appdir.LogBatch) (appdir.LogBatchResult, error) {
	a, err := c.current()
	if err != nil {
		return appdir.LogBatchResult{}, err
	}
	return a.PutLogBatch(ctx, m, b)
}

func (c *PreparedWorkerClient) PutLogs(ctx context.Context, m appdir.Member, replicaID, tail string) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	return a.PutLogs(ctx, m, replicaID, tail)
}
