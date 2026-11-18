package gateway

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/meteringpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// Config defines bounded transport policy. Resume and runner rebinding fail closed without hooks.
type Config struct {
	GatewayID        string
	LaneCap          int
	MeshDepth        int
	ReplayCap        int
	TenantForSession func(context.Context, string) (string, error)
	AuthorizeResume  func(context.Context, string, string) error
	RebindRunner     func(context.Context, directory.Epoch) error
	ManagedResume    func(context.Context, string, directory.Epoch) (directory.Epoch, error)
	MeteringSink     func(context.Context, *meteringpb.SessionProgress) error
	ResumeOnly       func(context.Context, string) (bool, error)
	SourceFailure    func(error) bool
}

type resumeWindow struct {
	start time.Time
	count int
}

// Hub relays sessions against directory authority. It owns no authoritative epochs.
type Hub struct {
	cfg           Config
	ledger        directory.Ledger
	mesh          MeshFactory
	metrics       *Metrics
	log           *slog.Logger
	mu            sync.Mutex
	sessions      map[string]*sessionState
	tenantResumes map[string]resumeWindow
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	closed        bool
}

type sessionState struct {
	mu           sync.Mutex
	id           string
	epoch        uint64
	stamp        *streamStamp
	sink         ClientSink
	link         RunnerLink
	source       RunnerSource
	buf          *sessionBuffer
	replay       []*sessionpb.Envelope
	replayFloor  uint64
	resumeTimes  []time.Time
	cancel       context.CancelFunc
	sourceFailed bool
}

// ClientSink is the bounded client delivery seam.
type ClientSink interface {
	Send(context.Context, *sessionpb.Envelope) error
}

var (
	errUnarmed   = errors.New("gateway: session not armed")
	errDisplaced = errors.New("gateway: client displaced; resume required")
	errSaturated = errors.New("gateway: protected control queue saturated")
)

// NewHub wires transport dependencies; all lifetime state belongs to this instance.
func NewHub(cfg Config, ledger directory.Ledger, mesh MeshFactory, metrics *Metrics, log *slog.Logger) *Hub {
	if cfg.GatewayID == "" {
		cfg.GatewayID = "gw-dev-0"
	}
	if cfg.LaneCap < 1 {
		cfg.LaneCap = 256
	}
	if cfg.ReplayCap < 1 {
		cfg.ReplayCap = 1024
	}
	if metrics == nil {
		metrics = &Metrics{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{cfg: cfg, ledger: ledger, mesh: mesh, metrics: metrics, log: log, sessions: map[string]*sessionState{}, ctx: ctx, cancel: cancel}
}

// Metrics returns the session-label-free counters.
func (h *Hub) Metrics() *Metrics { return h.metrics }

// Close cancels all links/pumps and waits for bounded delivery to finish.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	h.cancel()
	h.mu.Unlock()
	h.wg.Wait()
}

func (h *Hub) stateFor(id string) *sessionState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.sessions[id]; st != nil {
		return st
	}
	st := &sessionState{id: id, stamp: newStreamStamp(NewMonoClock()), buf: newSessionBuffer(h.cfg.LaneCap)}
	h.sessions[id] = st
	return st
}

// Prime loads the epoch from authority. Frames never supply authority themselves.
func (h *Hub) Prime(ctx context.Context, id string) error {
	e, err := h.ledger.Current(ctx, id)
	if err != nil {
		return err
	}
	if e.ExpiredAt(time.Now()) {
		return errUnarmed
	}
	st := h.stateFor(id)
	st.mu.Lock()
	defer st.mu.Unlock()
	if e.Epoch > st.epoch {
		st.epoch = e.Epoch
		h.metrics.epochAdopted.Add(1)
	}
	return nil
}

// DevCreateSession is a local-only bootstrap, never a production create API.
func (h *Hub) DevCreateSession(ctx context.Context, id string) (directory.Epoch, error) {
	e, err := h.ledger.TryBump(ctx, id, 0, directory.ReasonSessionCreate, "dev-agent", "dev-runner", time.Now())
	if err == nil {
		err = h.Prime(ctx, id)
	}
	return e, err
}

// BindLink starts the session's bounded ingress and egress pumps once.
func (h *Hub) BindLink(id string) (RunnerLink, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrLinkClosed
	}
	st := h.sessions[id]
	if st == nil {
		st = &sessionState{id: id, stamp: newStreamStamp(NewMonoClock()), buf: newSessionBuffer(h.cfg.LaneCap)}
		h.sessions[id] = st
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.link != nil {
		return st.link, nil
	}
	if h.mesh == nil {
		return nil, errors.New("gateway: mesh factory missing")
	}
	st.link, st.source = h.mesh(id)
	if st.link == nil || st.source == nil {
		return nil, errors.New("gateway: incomplete mesh pair")
	}
	ctx, cancel := context.WithCancel(h.ctx)
	st.cancel = cancel
	h.wg.Add(2)
	go h.ingressPump(ctx, st)
	go h.egressPump(ctx, st)
	return st.link, nil
}

// EvictSession cancels its pumps and removes local state.
func (h *Hub) EvictSession(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.sessions[id]; st != nil {
		st.mu.Lock()
		if st.cancel != nil {
			st.cancel()
		}
		st.mu.Unlock()
		delete(h.sessions, id)
	}
}

func (h *Hub) attachClient(st *sessionState, sink ClientSink) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sink != nil {
		return false
	}
	st.sink = sink
	return true
}

func (h *Hub) detachClient(st *sessionState, sink ClientSink) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sink == sink {
		st.sink = nil
	}
}

// HandleClientFrame is a dev/test ingress seam; WS ingress also verifies the active attachment.
func (h *Hub) HandleClientFrame(id string, raw []byte) error {
	env, ln, err := ParseClientFrame(id, raw)
	if err != nil {
		h.metrics.malformedJSON.Add(1)
		return err
	}
	return h.ingestClient(id, nil, env, ln)
}

func (h *Hub) ingestClient(id string, sink ClientSink, env *sessionpb.Envelope, ln Lane) error {
	st := h.stateFor(id)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.epoch == 0 {
		return errUnarmed
	}
	if sink != nil && st.sink != sink {
		return errDisplaced
	}
	env.LeaseEpoch = st.epoch
	env.Seq, env.SessionClockNs = st.stamp.mint()
	if !st.buf.push(ln, env, h.metrics) && ln == LaneControlAck {
		return errSaturated
	}
	return nil
}

// filterFrame is a pure O(1) equality check against an authority-confirmed epoch.
func (h *Hub) filterFrame(st *sessionState, env *sessionpb.Envelope) bool {
	if env.GetSessionId() != st.id || env.GetLeaseEpoch() != st.epoch || st.epoch == 0 {
		h.metrics.staleEpochElected.Add(1)
		return false
	}
	return true
}

func (h *Hub) ingressPump(ctx context.Context, st *sessionState) {
	defer h.wg.Done()
	for {
		env := st.buf.pop()
		if env == nil {
			if !st.buf.waitSig(ctx) {
				return
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		e, err := h.ledger.Current(ctx, st.id)
		if err != nil || e.ExpiredAt(time.Now()) || e.Epoch != env.LeaseEpoch {
			h.metrics.staleEpochElected.Add(1)
			continue
		}
		if err := st.link.Send(ctx, env); err != nil {
			h.metrics.meshDrop.Add(1)
		}
	}
}

func (h *Hub) egressPump(ctx context.Context, st *sessionState) {
	defer h.wg.Done()
	for {
		env, err := st.source.Next(ctx)
		if err != nil {
			if ctx.Err() == nil && h.cfg.SourceFailure != nil && h.cfg.SourceFailure(err) {
				st.mu.Lock()
				st.sourceFailed = true
				if st.sink != nil {
					_ = h.send(ctx, st.sink, stateLost(st.id, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, "runner stream gap; close or explicit recovery required"))
				}
				st.sink = nil
				st.mu.Unlock()
			}
			return
		}
		if err := h.deliver(ctx, st, env); err != nil {
			h.log.DebugContext(ctx, "runner delivery failed", "err", err.Error())
		}
	}
}

func (h *Hub) deliver(ctx context.Context, st *sessionState, env *sessionpb.Envelope) error {
	// Local correctness baseline: the production directory watch may replace this consult
	// only when it proves equivalent fencing. Never adopt an epoch from runner data.
	e, err := h.ledger.Current(ctx, st.id)
	if err != nil {
		return err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if e.Epoch > st.epoch {
		st.epoch = e.Epoch
	}
	if e.ExpiredAt(time.Now()) || !h.filterFrame(st, env) {
		return nil
	}
	if env.Kind == "session_progress" {
		return h.ingestTick(ctx, env)
	}
	if env.Seq != 0 {
		return errors.New("gateway: fresh runner output must delegate sequence minting")
	}
	env = proto.Clone(env).(*sessionpb.Envelope)
	env.Seq, env.SessionClockNs = st.stamp.mint()
	// Return the gateway-stamped output as an emission receipt before any client can ack it.
	if receipts, ok := st.link.(EmissionReceipter); ok {
		if err := receipts.ConfirmEmission(ctx, proto.Clone(env).(*sessionpb.Envelope)); err != nil {
			return err
		}
	} else if env.Kind == "response.output_audio.delta" {
		if err := st.link.Send(ctx, proto.Clone(env).(*sessionpb.Envelope)); err != nil {
			return err
		}
	}
	st.replay = append(st.replay, env)
	if len(st.replay) > h.cfg.ReplayCap {
		st.replayFloor = st.replay[0].Seq
		st.replay[0] = nil
		st.replay = st.replay[1:]
	}
	if st.sink == nil {
		h.metrics.egressNoSink.Add(1)
		return nil
	}
	if err := h.send(ctx, st.sink, env); err != nil {
		st.sink = nil
		return err
	}
	return nil
}

func (h *Hub) send(ctx context.Context, sink ClientSink, env *sessionpb.Envelope) error {
	sendCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return sink.Send(sendCtx, env)
}

// allowTenantResume caps reconnect storms across all sessions of an authenticated tenant.
// With no tenant resolver, the local harness shares one conservative anonymous bucket.
func (h *Hub) allowTenantResume(ctx context.Context, id string) bool {
	tenant := "local"
	if h.cfg.TenantForSession != nil {
		resolved, err := h.cfg.TenantForSession(ctx, id)
		if err != nil || resolved == "" {
			return false
		}
		tenant = resolved
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tenantResumes == nil {
		h.tenantResumes = make(map[string]resumeWindow)
	}
	now := time.Now()
	for key, window := range h.tenantResumes {
		if now.Sub(window.start) >= time.Minute {
			delete(h.tenantResumes, key)
		}
	}
	window := h.tenantResumes[tenant]
	if window.count >= 100 {
		return false
	}
	if window.count == 0 {
		window.start = now
	}
	window.count++
	h.tenantResumes[tenant] = window
	return true
}
