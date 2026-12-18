package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// RealtimeReadiness is optional: it counts an app's ready replicas, so a start-on-request
// model records a start (realtime.StartRequests) only when none is ready.
type RealtimeReadiness interface {
	ReadyReplicas(ctx context.Context, ownerOrgID, app string) (int, error)
}

// Gate defaults (Plan 39 §9a).
const (
	defaultTestSessionsPerMinute = 10
	defaultTestBurst             = 5
	defaultPlaygroundPerIP       = 2
	defaultPlaygroundShedNotice  = 10 * time.Second
	// playgroundWait is a playground admission's capacity wait: one try, never the queue (an
	// unset wait would take the app's default queue).
	playgroundWait = time.Millisecond
	// maxTestLimiters bounds the per-org limiter map; past it the map starts over, which only
	// ever grants a little extra test traffic.
	maxTestLimiters = 10_000
)

// realtimeGate holds the admission rules that run on this gateway alone. They are NOT global
// across gateways: the test-key rate and the per-network playground count are per process,
// so N gateways allow N times as much. The global limits (one live playground session per
// user, the org's live-session cap, the daily start limit) are in SessionBilling and
// StartRequests.
type realtimeGate struct {
	mu       sync.Mutex
	limiters map[string]*rate.Limiter // test org -> session rate
	networks map[string]int           // client network -> live playground sessions
	waiting  map[string]int           // app -> paying admissions in flight
}

func newRealtimeGate() *realtimeGate {
	return &realtimeGate{limiters: map[string]*rate.Limiter{}, networks: map[string]int{}, waiting: map[string]int{}}
}

// gateSlot is what one admission holds on the gate until its session ends. Release is
// idempotent; keep hands it to the session, whose stop releases it.
type gateSlot struct {
	release func()
	once    sync.Once
	kept    atomic.Bool
}

func (g *gateSlot) Release() {
	if g != nil && g.release != nil {
		g.once.Do(g.release)
	}
}

// releaseUnlessKept is deferred by the serving path: a slot no session took is released.
func (g *gateSlot) releaseUnlessKept() {
	if g != nil && !g.kept.Load() {
		g.Release()
	}
}

// clientNetwork is the client's network for the per-network playground count, from the
// configured ClientIP (the trusted forwarded address behind a load balancer). IPv6 clients
// count per /64, which one subscriber usually holds. "" when ClientIP is not configured or
// gives no address: behind a load balancer every peer is the balancer, so the peer address
// would count all clients as one network.
func (rp *RealtimeProxy) clientNetwork(r *http.Request) string {
	if rp.cfg.ClientIP == nil {
		return ""
	}
	addr, err := netip.ParseAddr(rp.cfg.ClientIP(r))
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is6() {
		prefix, _ := addr.Prefix(64)
		return prefix.String()
	}
	return addr.String()
}

// ForwardedClientIP returns a ClientIP that reads the last address of header, the one the
// trusted load balancer in front of the gateway appended (an ALB's X-Forwarded-For). Earlier
// entries are the client's own claims and are ignored.
func ForwardedClientIP(header string) func(*http.Request) string {
	return func(r *http.Request) string {
		values := r.Header.Values(header)
		if len(values) == 0 {
			return ""
		}
		parts := strings.Split(values[len(values)-1], ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
}

// gateAdmission applies the gateway-local rules before admission and returns the slot to hold
// and the capacity wait to use. Playground sessions never queue: paying sessions are served
// first (§9a).
func (rp *RealtimeProxy) gateAdmission(ctx context.Context, r *http.Request, caller realtime.Caller, res realtime.Resolution, terms *realtime.GrantTerms, maxWait time.Duration) (*gateSlot, time.Duration, error) {
	g := rp.gate
	if (caller.Test || res.TestMode) && !rp.allowTest(caller.OrgID) {
		return nil, 0, realtime.ErrTestRateLimited
	}
	slot := &gateSlot{}
	if caller.Purpose == realtime.PurposePlayground {
		maxWait = playgroundWait
		network := rp.clientNetwork(r)
		g.mu.Lock()
		switch {
		case g.waiting[res.App] > 0:
			g.mu.Unlock()
			return nil, 0, realtime.ErrPlaygroundShed
		case network != "" && g.networks[network] >= rp.cfg.PlaygroundPerIP:
			g.mu.Unlock()
			return nil, 0, realtime.ErrPlaygroundBusy
		}
		if network == "" {
			g.mu.Unlock()
			return slot, maxWait, rp.startOnRequestReleasing(ctx, slot, caller, res, terms)
		}
		g.networks[network]++
		g.mu.Unlock()
		slot.release = func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.networks[network]--; g.networks[network] <= 0 {
				delete(g.networks, network)
			}
		}
	}
	if err := rp.startOnRequestReleasing(ctx, slot, caller, res, terms); err != nil {
		return nil, 0, err
	}
	return slot, maxWait, nil
}

func (rp *RealtimeProxy) startOnRequestReleasing(ctx context.Context, slot *gateSlot, caller realtime.Caller, res realtime.Resolution, terms *realtime.GrantTerms) error {
	if err := rp.startOnRequest(ctx, caller, res, terms); err != nil {
		slot.Release()
		return err
	}
	return nil
}

// allowTest spends one of org's gateway-local test-mode tokens: test keys (sessions and
// mints) and live keys on test models share it.
func (rp *RealtimeProxy) allowTest(org string) bool {
	return rp.gate.allowTest(org, rp.cfg.TestSessionsPerMinute, rp.cfg.TestBurst)
}

func (g *realtimeGate) allowTest(org string, perMinute, burst int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	limiter, ok := g.limiters[org]
	if !ok {
		if len(g.limiters) >= maxTestLimiters {
			g.limiters = map[string]*rate.Limiter{}
		}
		limiter = rate.NewLimiter(rate.Limit(float64(perMinute)/60), burst)
		g.limiters[org] = limiter
	}
	return limiter.Allow()
}

// payingWait marks a paying admission in flight on app, so playground admissions there are
// refused until it is served. The returned function ends the mark.
func (rp *RealtimeProxy) payingWait(caller realtime.Caller, app string) func() {
	if caller.Purpose == realtime.PurposePlayground || caller.Test {
		return func() {}
	}
	g := rp.gate
	g.mu.Lock()
	g.waiting[app]++
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.waiting[app]--; g.waiting[app] <= 0 {
			delete(g.waiting, app)
		}
	}
}

// startOnRequest records a start for a cold start-on-request model before the admission that
// starts it (realtime.Resolution.StartOnRequest). Without the start ledger or readiness the
// admission proceeds and answers as capacity allows.
func (rp *RealtimeProxy) startOnRequest(ctx context.Context, caller realtime.Caller, res realtime.Resolution, terms *realtime.GrantTerms) error {
	if !res.StartOnRequest || rp.cfg.Starts == nil || rp.cfg.Readiness == nil || caller.Test {
		return nil
	}
	ready, err := rp.cfg.Readiness.ReadyReplicas(ctx, res.OwnerOrgID, res.App)
	if err != nil {
		rp.cfg.Logger.Error("realtime readiness failed", "app", res.App, "error", err)
		return realtime.ErrStartUnavailable
	}
	if ready > 0 {
		return nil
	}
	req := realtime.StartRequest{
		PayerOrgID: caller.OrgID, OwnerOrgID: res.OwnerOrgID, App: res.App,
		ModelRef: res.Ref.Raw, Revision: res.Revision, Strict: caller.Purpose == realtime.PurposePlayground,
	}
	if terms != nil {
		req.PlaygroundUserID = terms.PlaygroundUserID
	}
	if err := rp.cfg.Starts.RequestStart(ctx, req); err != nil {
		var refusal *realtime.Error
		if errors.As(err, &refusal) {
			return refusal
		}
		rp.cfg.Logger.Error("realtime start request failed", "app", res.App, "error", err)
		return realtime.ErrStartUnavailable
	}
	return nil
}

// shedPlayground gives the oldest live playground session on app a short going-away notice
// after a paying admission there was refused for capacity: free sessions are shed first. One
// shed is in progress per app at a time, so a burst of paying retries drains one session per
// notice, not one each. It reports whether one is being shed.
func (rp *RealtimeProxy) shedPlayground(app string, err error) bool {
	if !capacityRefusal(err) {
		return false
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	var live []*realtimeSession
	for s := range rp.sessions {
		if !s.playground || s.lease.App != app {
			continue
		}
		if s.shed {
			return true
		}
		live = append(live, s)
	}
	if len(live) == 0 {
		return false
	}
	sort.Slice(live, func(i, j int) bool { return live[i].created.Before(live[j].created) })
	live[0].shed = true
	live[0].drainWithin(rp.cfg.PlaygroundShedNotice)
	return true
}

func capacityRefusal(err error) bool {
	var refusal *appcontrol.CapacityRefusal
	return errors.As(err, &refusal) || errors.Is(err, appcontrol.ErrCapacity) || errors.Is(err, appcontrol.ErrQueueFull)
}
