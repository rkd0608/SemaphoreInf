package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	mathrand "math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// GatewayConfig configures the durable admission authority for one gateway process. It
// serves every app in the registry (ADR-058); nothing about an app is configured here.
type GatewayConfig struct {
	Store       *Store
	ID, Address string
	TTL, Tick   time.Duration
	// QueueTimeout is an optional operator ceiling on any admission wait; zero means none.
	// Waits are otherwise bounded by capacity actually coming and the client's deadline
	// (ADR-090).
	QueueTimeout time.Duration
	// ScaleReaction is how long a session waits, with nothing coming, for the controller to
	// start capacity before it is refused. It measures controller latency, not a queue limit.
	ScaleReaction time.Duration
	SessionGrants bool
	// Ingress, when set, lets this gateway probe replicas behind a mutual TLS ingress so they
	// become admittable. It is the same credential the proxy dials them with.
	Ingress IngressDialer
	// ProbeTick is how often the gateway looks for replicas still awaiting a path probe, such
	// as one just recycled. It is separate from Tick so a recycled replica becomes admittable
	// within a fraction of a second, not on the next lease tick (plan 24 A3). It is never
	// slower than Tick; zero means defaultProbeTick.
	ProbeTick time.Duration
	// Relays sets up the session-scoped WebRTC relay before an attach ticket is returned.
	Relays WebRTCRelays
	// AdmissionConcurrency caps concurrent admission calls to the database (zero: the store's
	// pool size minus 2). AdmissionQueue bounds the calls waiting for one (zero: 32 per
	// concurrent call); a new session beyond it is refused as overloaded (plan 25 D3).
	AdmissionConcurrency int
	AdmissionQueue       int
	// CapacityWakeups enables the qualified Plan 25 D4 per-app queue and LISTEN path.
	CapacityWakeups bool
	// RefusalDemand records capacity refusals per app for the scaler (DemandPolicy.RefusalDemand),
	// flushed every RefusalFlush (zero: 2 s) with the shared RefusalHalfLife (zero: 1 min).
	RefusalDemand   bool
	RefusalFlush    time.Duration
	RefusalHalfLife time.Duration
	// ShortWait, when set, bounds how long a session waits for capacity that is coming: if the
	// app's next replica is not expected ready within it (from its start time and the app's
	// typical start), the session is refused at once with capacity_starting and a Retry-After of
	// that estimate, instead of holding its connection. Zero keeps today's wait (ADR-090).
	ShortWait time.Duration
	// FailoverRide, when set, lets an admission ride through a database failover: a new arrival
	// is held while the breaker is open, and a connection failure is retried, for up to this long
	// within the client's own deadline, instead of being refused at once. Zero keeps today's
	// immediate refusal.
	FailoverRide time.Duration
	Logger       *slog.Logger
}

type gatewaySession struct {
	member          Member
	granted         bool
	attachmentEpoch int64
	// relayed sessions have a WebRTC media relay to revoke when they end.
	relayed bool
	cancel  context.CancelCauseFunc
	pending *gatewayRelease // guarded by Gateway.mu
}

type gatewayRelease struct {
	reason  string
	touched bool
}

// Gateway implements the proxy's AppAuthority against the durable directory. Session
// liveness is the gateway's lease: if it cannot renew in time, it closes every client itself.
type Gateway struct {
	cfg               GatewayConfig
	reconciling       atomic.Bool
	residentEnds      atomic.Bool
	mu                sync.Mutex
	member            Member
	fenced            bool
	sessions          map[string]*gatewaySession
	keys              map[string]cachedKey
	serving           *servingCache
	admissions        *admissionLimiter
	breaker           *admissionBreaker
	capacityMu        sync.Mutex
	capacityQueues    map[string]*capacityQueue
	capacityListening atomic.Bool
	refusals          *refusalRecorder
	counters          admissionCounters
}

type cachedKey struct {
	tenant  string
	expires time.Time
}

// keyCacheTTL bounds how long a revoked key can still open sessions on this gateway.
const keyCacheTTL = 5 * time.Second

// Authenticate resolves a tenant key, cached briefly.
func (g *Gateway) Authenticate(ctx context.Context, key string) (string, error) {
	h := hashKey(key)
	g.mu.Lock()
	if c, ok := g.keys[h]; ok && time.Now().Before(c.expires) {
		g.mu.Unlock()
		return c.tenant, nil
	}
	g.mu.Unlock()
	tenant, err := g.cfg.Store.TenantForKey(ctx, key)
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	if len(g.keys) > 10000 {
		g.keys = map[string]cachedKey{}
	}
	g.keys[h] = cachedKey{tenant: tenant, expires: time.Now().Add(keyCacheTTL)}
	g.mu.Unlock()
	return tenant, nil
}

// NewGateway joins with a new epoch, which settles anything a crashed predecessor held.
func NewGateway(ctx context.Context, cfg GatewayConfig) (*Gateway, error) {
	if cfg.Store == nil || cfg.TTL <= 0 || cfg.ID == "" {
		return nil, errors.New("appdir gateway: invalid config")
	}
	if cfg.Tick <= 0 {
		cfg.Tick = cfg.TTL / 4
	}
	if cfg.ProbeTick <= 0 {
		cfg.ProbeTick = defaultProbeTick
	}
	cfg.ProbeTick = min(cfg.ProbeTick, cfg.Tick)
	if cfg.ScaleReaction <= 0 {
		cfg.ScaleReaction = defaultScaleReaction
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	member, err := cfg.Store.Join(ctx, KindGateway, cfg.ID, cfg.Address, cfg.TTL)
	if err != nil {
		return nil, fmt.Errorf("appdir gateway: join: %w", err)
	}
	concurrency, queue := admissionLimits(cfg)
	g := &Gateway{cfg: cfg, member: member, sessions: map[string]*gatewaySession{}, keys: map[string]cachedKey{}, serving: newServingCache(),
		admissions: newAdmissionLimiter(concurrency, queue), breaker: newAdmissionBreaker()}
	if cfg.RefusalDemand {
		g.refusals = newRefusalRecorder()
	}
	return g, nil
}

// Serving reports whether this gateway still holds its directory lease (ADR-094 readiness).
func (g *Gateway) Serving() bool {
	_, ok := g.current()
	return ok
}

func (g *Gateway) current() (Member, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.member, !g.fenced
}

func (g *Gateway) servingApp(ctx context.Context, tenant, app string) (AppRecord, appspec.Spec, error) {
	rec, err := g.cfg.Store.App(ctx, app)
	if errors.Is(err, ErrNotFound) || (err == nil && (rec.State != "active" || rec.TenantID != tenant)) {
		return AppRecord{}, appspec.Spec{}, appcontrol.ErrUnknownApp
	}
	if err != nil {
		return AppRecord{}, appspec.Spec{}, fmt.Errorf("app authority unavailable: %w", err)
	}
	spec, err := appspec.Parse(rec.Spec)
	if err != nil {
		return AppRecord{}, appspec.Spec{}, fmt.Errorf("app registry record invalid: %w", err)
	}
	// A WebRTC app's signaling is an opaque WebSocket on its path (CORE-03b); media never
	// passes through the gateway. An http_stream app is served by the streaming request
	// route (CORE-03f); nothing about its bytes is parsed here either.
	if spec.Protocol != "websocket" && spec.Protocol != "webrtc" && spec.Protocol != "http_stream" {
		return AppRecord{}, appspec.Spec{}, appcontrol.ErrUnsupportedProtocol
	}
	return rec, spec, nil
}

// Acquire admits onto the app's current digest. Each queued claim rechecks serving authority
// inside its slot transaction. A claim that races a revision change refreshes the serving spec.
func (g *Gateway) Acquire(ctx context.Context, tenant, app string) (appcontrol.Lease, error) {
	return g.acquire(ctx, tenant, app, nil)
}

func (g *Gateway) AcquireGrant(ctx context.Context, token, app string) (appcontrol.Lease, error) {
	if !g.cfg.SessionGrants {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	// A warm ordinary app supplies only a candidate tenant/spec. The function verifies the
	// grant and that candidate together before any hold; the cache is never authorization.
	if g.cfg.Store.functionAdmission && validSessionGrantToken(token) {
		if rec, spec, ok := g.serving.get(app); ok && rec.State == "active" && strings.HasPrefix(rec.TenantID, "org_") && spec.Protocol != "webrtc" && !spec.Session.ResidentReconnect {
			var raw [16]byte
			if _, err := rand.Read(raw[:]); err != nil {
				return appcontrol.Lease{}, err
			}
			claim := &grantClaim{tenant: rec.TenantID, hash: hashKey(token), requestID: "w_" + hex.EncodeToString(raw[:]), realtime: realtime.GrantRedemption(ctx)}
			return g.acquire(ctx, claim.tenant, app, claim)
		}
	}
	claim, err := g.grantClaim(ctx, token, app)
	if err != nil {
		return appcontrol.Lease{}, err
	}
	return g.acquire(ctx, claim.tenant, app, claim)
}

// grantClaim resolves a session grant before any slot is reserved.
func (g *Gateway) grantClaim(ctx context.Context, token, app string) (*grantClaim, error) {
	tenant, hash, presented, err := g.cfg.Store.resolveGrant(ctx, token, app)
	if err != nil {
		return nil, err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	return &grantClaim{tenant: tenant, hash: hash, presentedAt: presented, requestID: "w_" + hex.EncodeToString(raw[:]), realtime: realtime.GrantRedemption(ctx)}, nil
}

func (g *Gateway) acquire(ctx context.Context, tenant, app string, claim *grantClaim) (appcontrol.Lease, error) {
	lease, _, err := g.acquireMember(ctx, tenant, app, claim)
	return lease, err
}

// acquireMember also returns the gateway incarnation that admitted the session. It counts the
// outcome, and records a capacity refusal as demand when RefusalDemand is on.
func (g *Gateway) acquireMember(ctx context.Context, tenant, app string, claim *grantClaim) (appcontrol.Lease, Member, error) {
	lease, member, err := g.admitMember(ctx, tenant, app, claim)
	switch {
	case err == nil:
		g.counters.admitted.Add(1)
	case capacityRefusal(err):
		g.counters.capacityRefused.Add(1)
		g.refusals.note(tenant, app)
	default:
		g.counters.otherRefused.Add(1)
	}
	return lease, member, err
}

func (g *Gateway) admitMember(ctx context.Context, tenant, app string, claim *grantClaim) (appcontrol.Lease, Member, error) {
	rec, spec, err := g.cachedServingApp(ctx, tenant, app)
	if err == nil {
		err = checkTransport(spec, claim)
	}
	if err == nil {
		err = g.checkResident(spec, claim)
	}
	if err != nil {
		return appcontrol.Lease{}, Member{}, err
	}
	wait := g.newAdmissionWait(ctx, app)
	defer func() { g.leaveCapacityQueue(wait.capacity) }()
	waiter := ""
	if claim != nil {
		waiter, claim.queueUntil = claim.requestID, wait.waiterUntil()
	}
	wait.durableID = waiter
	admitted := false
	defer func() {
		// An admitted grant's waiter row was deleted in the admitting transaction
		// (consumeGrant), so that success path makes no extra round trip. Another admitted
		// session's demand waiter is removed in the background (it also expires on its own).
		// A refused request still removes its waiter before answering, so it never stands in
		// line ahead of later arrivals.
		if waiter == "" || (admitted && claim != nil) {
			return
		}
		remove := func(id string) {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = g.cfg.Store.RemoveWaiter(cleanup, id)
		}
		if admitted {
			go remove(waiter)
			return
		}
		remove(waiter)
	}()
	var waiterAdded time.Time
	for first := true; ; first = false {
		if claim != nil {
			claim.queueUntil = wait.waiterUntil()
		}
		member, ok := g.current()
		var a Admission
		err = ErrFenced
		if ok {
			var done func()
			done, err = g.admissions.acquire(ctx, first, wait.slotLimit())
			if errors.Is(err, errAdmissionSlotTimeout) {
				if refusal := wait.expired(); refusal != nil {
					return appcontrol.Lease{}, Member{}, refusal
				}
				return appcontrol.Lease{}, Member{}, appcontrol.ErrOverloaded
			}
			if err != nil {
				return appcontrol.Lease{}, Member{}, err
			}
			if allowed, retryAt := g.breaker.allow(); !allowed {
				// The database is failing (plan 25 D3, P7): refuse a new arrival at once, and
				// hold a session already in line until the breaker lets a probe through. With
				// FailoverRide a new arrival is held too, up to that bound (hardening F20).
				done()
				if first && !wait.ridingFailover() {
					return appcontrol.Lease{}, Member{}, appcontrol.ErrOverloaded
				}
				if refusal := wait.expired(); refusal != nil {
					return appcontrol.Lease{}, Member{}, refusal
				}
				if wait.failoverSpent() {
					return appcontrol.Lease{}, Member{}, appcontrol.ErrOverloaded
				}
				hold := time.Until(retryAt)
				if limit := time.Until(wait.rideLimit()); limit < hold {
					hold = limit
				}
				select {
				case <-ctx.Done():
					return appcontrol.Lease{}, Member{}, ctx.Err()
				case <-time.After(max(hold, 10*time.Millisecond)):
				}
				continue
			}
			if claim == nil {
				a, err = g.cfg.Store.admitCurrent(ctx, member, tenant, app, rec.SpecSHA256)
			} else {
				a, err = g.cfg.Store.admit(ctx, member, tenant, app, rec.SpecSHA256, true, claim)
			}
			g.breaker.record(ctx, err)
			done()
		}
		if errors.Is(err, appcontrol.ErrSessionQuota) && claim != nil {
			// A quota frees as soon as one of the organization's own sessions ends, so wait
			// in line up to the client's deadline instead of applying the scale reaction.
			if wait.expired() != nil {
				return appcontrol.Lease{}, Member{}, err
			}
			if g.cfg.CapacityWakeups {
				if paused := wait.pauseCapacity(ctx, true); paused != nil {
					if ctx.Err() == nil && wait.expired() != nil {
						return appcontrol.Lease{}, Member{}, err
					}
					return appcontrol.Lease{}, Member{}, paused
				}
				continue
			}
			select {
			case <-ctx.Done():
				return appcontrol.Lease{}, Member{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		if errors.Is(err, appcontrol.ErrSessionGrant) || errors.Is(err, appcontrol.ErrSessionQuota) || errors.Is(err, appcontrol.ErrQueueFull) {
			return appcontrol.Lease{}, Member{}, err
		}
		if errors.Is(err, errAppUnavailable) {
			g.serving.drop(app)
			return appcontrol.Lease{}, Member{}, appcontrol.ErrUnknownApp
		}
		if errors.Is(err, appcontrol.ErrAppPaused) || errors.Is(err, appcontrol.ErrAppSuspended) {
			return appcontrol.Lease{}, Member{}, err
		}
		if errors.Is(err, errReplicasBusy) {
			// Free slots exist but their rows stayed locked: retry soon, without queueing
			// a waiter, since capacity is not the problem (plan 25 D0).
			if refusal := wait.expired(); refusal != nil {
				return appcontrol.Lease{}, Member{}, refusal
			}
			select {
			case <-ctx.Done():
				return appcontrol.Lease{}, Member{}, ctx.Err()
			case <-time.After(busyRetryDelay()):
			}
			continue
		}
		if errors.Is(err, errRevisionChanged) {
			if refusal := wait.expired(); refusal != nil {
				return appcontrol.Lease{}, Member{}, refusal
			}
			g.serving.drop(app)
			rec, spec, err = g.cachedServingApp(ctx, tenant, app)
			if err == nil {
				err = checkTransport(spec, claim)
			}
			if err == nil {
				err = g.checkResident(spec, claim)
			}
			if err != nil {
				return appcontrol.Lease{}, Member{}, err
			}
			continue
		}
		if err == nil {
			attach := claim != nil && claim.attach != nil
			var attachmentEpoch int64
			if spec.Session.ResidentReconnect {
				attachmentEpoch = 1
			}
			if !attach {
				// An unattached WebRTC session is relayed by the gateway that claims it.
				g.mu.Lock()
				g.sessions[a.SessionID] = &gatewaySession{member: member, granted: claim != nil, attachmentEpoch: attachmentEpoch}
				g.mu.Unlock()
			}
			maxDuration := time.Duration(spec.Session.MaxDurationS) * time.Second
			if claim != nil {
				maxDuration = min(maxDuration, claim.maxDuration)
			}
			a.TenantID, a.App = tenant, app
			lease := leaseFor(a, time.Duration(spec.Session.IdleTimeoutS)*time.Second, maxDuration)
			lease.PlaybackAccounting = spec.Session.PlaybackAccounting
			if spec.Session.ResidentReconnect {
				lease.AttachmentEpoch, lease.ResumeGrant = attachmentEpoch, claim.resumeGrant
			}
			admitted = true
			return lease, member, nil
		}
		if databaseFailure(err) && pgconn.SafeToRetry(err) && wait.ridingFailover() && !wait.failoverSpent() && wait.expired() == nil {
			// A connection lost to a failover before the admission was sent: retry within the
			// ride bound (hardening F20). An error after sending (a lost COMMIT) may have admitted,
			// so it is not retried: a retry would leave the first session held with no client.
			g.counters.failoverRetries.Add(1)
			select {
			case <-ctx.Done():
				return appcontrol.Lease{}, Member{}, ctx.Err()
			case <-time.After(failoverRetryDelay):
			}
			continue
		}
		if !errors.Is(err, ErrNoCapacity) && !errors.Is(err, ErrFenced) {
			return appcontrol.Lease{}, Member{}, fmt.Errorf("app authority unavailable: %w", err)
		}
		if refusal := wait.expired(); refusal != nil {
			return appcontrol.Lease{}, Member{}, refusal
		}
		// Record demand, so the scaler can add capacity while this session waits. A long wait
		// refreshes it before it expires.
		if claim == nil && ok && errors.Is(err, ErrNoCapacity) && time.Since(waiterAdded) > admissionWaiterWindow/2 {
			if waiter != "" {
				_ = g.cfg.Store.RemoveWaiter(ctx, waiter)
				waiter = ""
			}
			id, werr := g.cfg.Store.AddWaiter(ctx, member, app, admissionWaiterWindow)
			switch {
			case errors.Is(werr, appcontrol.ErrQueueFull):
				return appcontrol.Lease{}, Member{}, werr
			case errors.Is(werr, errAppUnavailable):
				return appcontrol.Lease{}, Member{}, appcontrol.ErrUnknownApp
			case werr == nil:
				waiter, waiterAdded = id, time.Now()
			case !errors.Is(werr, ErrFenced):
				return appcontrol.Lease{}, Member{}, fmt.Errorf("app authority unavailable: %w", werr)
			}
		}
		if g.cfg.CapacityWakeups {
			wait.durableID = waiter
			wait.ensureCapacityQueue(ctx)
		}
		if refusal := wait.observe(ctx); refusal != nil {
			return appcontrol.Lease{}, Member{}, refusal
		}
		if g.cfg.CapacityWakeups {
			if err := wait.pauseCapacity(ctx, false); err != nil {
				return appcontrol.Lease{}, Member{}, err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return appcontrol.Lease{}, Member{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (g *Gateway) session(id string) (*gatewaySession, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.sessions[id]
	return s, ok
}

// BeginUpstream fences and records a dial before it can reach a replica.
func (g *Gateway) BeginUpstream(ctx context.Context, lease appcontrol.Lease, dialTimeout time.Duration) error {
	s, ok := g.session(lease.SessionID)
	if !ok || s.attachmentEpoch != lease.AttachmentEpoch {
		return ErrFenced
	}
	return g.cfg.Store.beginUpstream(ctx, s.member, lease.SessionID, s.attachmentEpoch, s.granted, dialTimeout)
}

// Connected starts the usage clock.
func (g *Gateway) Connected(ctx context.Context, lease appcontrol.Lease) error {
	return g.connectedAfter(ctx, lease, 0)
}

// ConnectedSince commits the usage clock now, started at since on this gateway's clock (a
// streaming request's dispatch to the replica). The directory converts it to an offset from its
// own clock and never starts before admission.
func (g *Gateway) ConnectedSince(ctx context.Context, lease appcontrol.Lease, since time.Time) error {
	return g.connectedAfter(ctx, lease, time.Since(since))
}

func (g *Gateway) connectedAfter(ctx context.Context, lease appcontrol.Lease, backdate time.Duration) error {
	s, ok := g.session(lease.SessionID)
	if !ok || s.attachmentEpoch != lease.AttachmentEpoch {
		return ErrFenced
	}
	if lease.AttachmentEpoch > 1 {
		return g.cfg.Store.confirmReattach(ctx, s.member, lease)
	}
	return g.cfg.Store.connected(ctx, s.member, lease.SessionID, s.granted, lease.MaxDuration, backdate)
}

// Release ends the session exactly once in the directory.
func (g *Gateway) Release(ctx context.Context, lease appcontrol.Lease, reason string, touched bool) error {
	s, ok := g.session(lease.SessionID)
	if !ok || s.attachmentEpoch != lease.AttachmentEpoch {
		return nil
	}
	relayClosed := false
	if lease.AttachmentEpoch > 0 && (touched || lease.AttachmentEpoch > 1) {
		var detachErr error
		if reason == appcontrol.ResidentClientLost {
			if s.relayed {
				if err := g.revokeRelay(ctx, lease); err != nil {
					g.cfg.Logger.Warn("resident relay closure unconfirmed", "session", lease.SessionID, "error", err)
				} else {
					relayClosed = true
				}
			}
			var detached bool
			if !s.relayed || relayClosed {
				detached, detachErr = g.detachResident(ctx, lease, s.member)
			}
			if detached {
				g.mu.Lock()
				if g.sessions[lease.SessionID] == s {
					delete(g.sessions, lease.SessionID)
				}
				g.mu.Unlock()
				return nil
			}
			reason = appcontrol.ResidentDetachFailed
		}
		if detachErr == nil {
			reason = g.endResident(ctx, lease, reason)
		}
	}
	err := g.cfg.Store.releaseAttachment(ctx, s.member, lease.SessionID, s.attachmentEpoch, reason, touched)
	g.mu.Lock()
	if err == nil || errors.Is(err, ErrFenced) {
		if g.sessions[lease.SessionID] == s {
			delete(g.sessions, lease.SessionID)
		}
	} else {
		// The proxy has closed both connections. Preserve the settlement intent until
		// a renewal tick can retry it, or the directory fences this gateway.
		s.pending = &gatewayRelease{reason: reason, touched: touched}
	}
	g.mu.Unlock()
	if err == nil && s.relayed && !relayClosed {
		// Revoke at once; if the relay cannot confirm, reconciliation retries.
		if rerr := g.revokeRelay(ctx, lease); rerr != nil {
			g.cfg.Logger.Warn("relay revocation deferred to reconciliation", "session", lease.SessionID, "error", rerr)
		}
	}
	if errors.Is(err, ErrFenced) && lease.AttachmentEpoch > 0 {
		return nil
	}
	return err
}

func (g *Gateway) endResident(ctx context.Context, lease appcontrol.Lease, reason string) string {
	if err := g.residentCommand(ctx, lease, appcontrol.ResidentEnd); err != nil {
		g.cfg.Logger.Warn("resident end unconfirmed; recycle required", "session", lease.SessionID)
		if reason != appcontrol.ResidentDetachFailed && reason != appcontrol.ResidentReattachFailed && reason != "handshake_failed" {
			return appcontrol.ResidentEndFailed
		}
	}
	return reason
}

// Watch derives the relay context; the directory can end it with an explicit reason.
func (g *Gateway) Watch(ctx context.Context, lease appcontrol.Lease) (context.Context, context.CancelFunc) {
	watched, cancel := context.WithCancelCause(ctx)
	g.mu.Lock()
	fenced := g.fenced
	if s, ok := g.sessions[lease.SessionID]; ok && s.attachmentEpoch == lease.AttachmentEpoch {
		s.cancel = cancel
		fenced = fenced || s.member.Epoch != g.member.Epoch
	} else if lease.AttachmentEpoch > 0 {
		fenced = true
	}
	g.mu.Unlock()
	if fenced {
		cancel(appcontrol.SessionEnded{Reason: "authority_lost"})
	}
	return watched, func() { cancel(nil) }
}

// Run renews the lease, sweeps, and closes sessions the directory ended. Past the lease
// deadline it closes all of its clients (self-fencing), then rejoins with a new epoch.
func (g *Gateway) Run(ctx context.Context) error {
	if g.cfg.CapacityWakeups {
		listening, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); g.capacityListen(listening) }()
		defer func() { stop(); <-done }()
	}
	if g.cfg.Ingress != nil {
		// Probes can take seconds; they run on their own loop and never delay lease renewal.
		go g.probeLoop(ctx)
	}
	if g.refusals != nil {
		every := g.cfg.RefusalFlush
		if every <= 0 {
			every = defaultRefusalFlush
		}
		go g.refusals.run(ctx, g.cfg.Store, every, g.cfg.RefusalHalfLife, func(err error) {
			g.cfg.Logger.Warn("refusal demand flush failed; kept for the next flush", "error", err)
		})
	}
	ticker := time.NewTicker(g.cfg.Tick)
	defer ticker.Stop()
	lastOK := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		member, ok := g.current()
		if !ok {
			g.rejoin(ctx)
			lastOK = time.Now()
			continue
		}
		call, cancel := context.WithTimeout(ctx, g.cfg.TTL/3)
		err := g.cfg.Store.Renew(call, member)
		cancel()
		if err != nil {
			fence, reason := renewalVerdict(err, time.Since(lastOK), g.cfg.TTL, g.cfg.Store.memberGrace)
			if fence {
				g.cfg.Logger.Error("gateway lease lost; closing its sessions", "epoch", member.Epoch, "reason", reason, "error", err)
				g.fence(reason)
			} else {
				g.cfg.Logger.Warn("gateway lease renewal failed; sessions continue, admissions wait", "error", err, "since_renewal", time.Since(lastOK).Round(time.Second))
			}
			continue
		}
		lastOK = time.Now()
		if _, err := g.cfg.Store.Sweep(ctx); err != nil && ctx.Err() == nil {
			g.cfg.Logger.Warn("sweep failed", "error", err)
		}
		if g.cfg.SessionGrants {
			sweep, cancel := context.WithTimeout(ctx, g.cfg.TTL/3)
			err := g.cfg.Store.sweepAbandonedGrants(sweep, member)
			cancel()
			if err != nil && ctx.Err() == nil {
				g.cfg.Logger.Warn("session grant sweep failed", "error", err)
			}
		}
		g.closeEnded(ctx, member)
		g.retryReleases(ctx)
		if g.cfg.SessionGrants && g.cfg.Ingress != nil && g.residentEnds.CompareAndSwap(false, true) {
			go func() {
				defer g.residentEnds.Store(false)
				if err := g.finishDetached(ctx); err != nil && ctx.Err() == nil {
					g.cfg.Logger.Warn("resident detached settlement incomplete", "error", err)
				}
			}()
		}
		if g.cfg.Relays != nil && g.reconciling.CompareAndSwap(false, true) {
			// Relay calls go over the network; they must never delay lease renewal.
			go func() {
				defer g.reconciling.Store(false)
				call, cancel := context.WithTimeout(ctx, g.cfg.TTL)
				defer cancel()
				if err := g.reconcileRelays(call); err != nil && ctx.Err() == nil {
					g.cfg.Logger.Warn("relay reconciliation incomplete", "error", err)
				}
			}()
		}
	}
}

// probeLoop probes replicas awaiting a gateway path check, one batch at a time, while this
// gateway holds an unfenced lease.
func (g *Gateway) probeLoop(ctx context.Context) {
	ticker := time.NewTicker(g.cfg.ProbeTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if member, ok := g.current(); ok {
			g.probeIngress(ctx, member)
		}
	}
}

// busyRetryDelay spreads retries after errReplicasBusy over 5–20 ms.
func busyRetryDelay() time.Duration {
	return 5*time.Millisecond + time.Duration(mathrand.Int64N(int64(15*time.Millisecond)))
}

// EndDatabaseUnreachable ends a gateway's sessions when the database stayed unreachable past
// the outage grace.
const EndDatabaseUnreachable = "database_unreachable"

// renewalVerdict decides what a failed renewal means. A fence (the epoch superseded or the
// lease swept) closes sessions at once. An unreachable database is ridden out for the outage
// grace (at least the lease), then sessions close as database_unreachable; with no grace the
// lease alone bounds it, as before.
func renewalVerdict(err error, sinceOK, ttl, grace time.Duration) (bool, string) {
	switch {
	case err == nil:
		return false, ""
	case errors.Is(err, ErrFenced):
		return true, "authority_lost"
	case grace <= 0 && sinceOK >= ttl:
		return true, "authority_lost"
	case grace > 0 && sinceOK >= max(grace, ttl):
		return true, EndDatabaseUnreachable
	}
	return false, ""
}

func (g *Gateway) fence(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fenced = true
	for _, s := range g.sessions {
		if s.cancel != nil {
			s.cancel(appcontrol.SessionEnded{Reason: reason})
		}
	}
}

func (g *Gateway) rejoin(ctx context.Context) {
	member, err := g.cfg.Store.Join(ctx, KindGateway, g.cfg.ID, g.cfg.Address, g.cfg.TTL)
	if err != nil {
		g.cfg.Logger.Warn("gateway rejoin failed", "error", err)
		return
	}
	g.mu.Lock()
	g.member, g.fenced = member, false
	g.mu.Unlock()
	g.cfg.Logger.Info("gateway rejoined", "epoch", member.Epoch)
}

func (g *Gateway) closeEnded(ctx context.Context, member Member) {
	g.mu.Lock()
	ids := make([]string, 0, len(g.sessions))
	for id, s := range g.sessions {
		if s.member.Epoch == member.Epoch && s.pending == nil {
			ids = append(ids, id)
		}
	}
	g.mu.Unlock()
	ended, err := g.cfg.Store.sessionClosures(ctx, member, ids, true)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, reason := range ended {
		if s, ok := g.sessions[id]; ok && s.cancel != nil {
			s.cancel(appcontrol.SessionEnded{Reason: reason})
		}
	}
}

func (g *Gateway) retryReleases(ctx context.Context) {
	type releaseAttempt struct {
		session *gatewaySession
		gatewayRelease
	}
	g.mu.Lock()
	var pending map[string]releaseAttempt
	for id, session := range g.sessions {
		if session.pending != nil {
			if pending == nil {
				pending = make(map[string]releaseAttempt)
			}
			pending[id] = releaseAttempt{session: session, gatewayRelease: *session.pending}
		}
	}
	g.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	call, cancel := context.WithTimeout(ctx, g.cfg.TTL/3)
	defer cancel()
	for id, attempt := range pending {
		err := g.cfg.Store.releaseAttachment(call, attempt.session.member, id, attempt.session.attachmentEpoch, attempt.reason, attempt.touched)
		if err != nil && !errors.Is(err, ErrFenced) {
			g.cfg.Logger.Warn("session settlement retry failed", "session", id, "error", err)
			return
		}
		g.mu.Lock()
		if g.sessions[id] == attempt.session {
			delete(g.sessions, id)
		}
		g.mu.Unlock()
	}
}

// Leave releases the lease at once after the proxy has drained, so a sweep settles leftovers.
func (g *Gateway) Leave(ctx context.Context) error {
	member, ok := g.current()
	if !ok {
		return nil
	}
	return g.cfg.Store.Leave(ctx, member)
}
