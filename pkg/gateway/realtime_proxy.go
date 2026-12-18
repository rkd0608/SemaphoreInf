package gateway

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// RealtimeCredentials authenticates /v1/realtime credentials (ADR-151 §2). Legacy tenant keys
// are never accepted here: they have no credit account.
type RealtimeCredentials interface {
	// InvokeKey resolves an organization service key with the models:invoke scope (live) or
	// realtime:test (test, Plan 39 §9a) to its org. Any other key is realtime.ErrInvalidAPIKey.
	InvokeKey(ctx context.Context, key string) (orgID string, test bool, err error)
	// GrantTerms reads an unused, unexpired, unrevoked realtime client secret without
	// redeeming it; redemption is atomic with the capacity slot (AcquireGrant). Anything else is
	// realtime.ErrInvalidGrant.
	GrantTerms(ctx context.Context, grant string) (realtime.GrantTerms, error)
}

// RealtimeConfig configures the /v1/realtime front door. It is off unless a binary builds one.
type RealtimeConfig struct {
	// Proxy is the app proxy whose admission, dial, relay, drain and metrics are reused.
	Proxy       *AppProxy
	Credentials RealtimeCredentials
	Resolver    realtime.Resolver
	// Billing is required to serve metered (catalog) sessions; without it they answer 503.
	Billing realtime.SessionBilling
	// Grants, when set, serves POST /v1/realtime/client_secrets and …/revoke.
	Grants RealtimeGrants
	// ICE, when set, adds TURN ice_servers to minted client secrets (ADR-151 §4.2).
	ICE    RealtimeICE
	Logger *slog.Logger

	// TestBilling, when set, meters test sessions on catalog refs (R4-billing's test ledger);
	// without it they are unmetered. A test session never touches Billing.
	TestBilling realtime.SessionBilling
	// Starts and Readiness, when both set, record a start for a cold start-on-request model
	// before its admission (R4-catalog owns the daily start limit).
	Starts    realtime.StartRequests
	Readiness RealtimeReadiness
	// ClientIP returns the client's address for the per-network playground limit (the trusted
	// forwarded address behind a load balancer); nil or "" uses the peer address.
	ClientIP func(*http.Request) string
	// Gateway-local limits, NOT global across gateways: test sessions per minute per org (10,
	// burst 5) and live playground sessions per client network (2).
	TestSessionsPerMinute, TestBurst, PlaygroundPerIP int
	// PlaygroundShedNotice is the going-away notice a playground session gets when a paying
	// session needs its capacity (10 s).
	PlaygroundShedNotice time.Duration

	// CORSOrigins are the console origins allowed to call client_secrets and /calls from a
	// browser (ParseRealtimeCORSOrigins); empty answers no CORS, as before.
	CORSOrigins map[string]bool

	// Timing; zero values take ADR-151's.
	FirstEventTimeout time.Duration // 10 s
	AccrualInterval   time.Duration // 60 s
	DrainNotice       time.Duration // 120 s, urgent drains
	MaxDurationNotice time.Duration // 60 s
	ShutdownNotice    time.Duration // time_left sent on a gateway drain, 30 s
	BillingTimeout    time.Duration // one ledger call, 5 s

	// Accrual failure policy (hardening 2026-12-17); zero values keep today's behaviour.
	// StrictAccrualTolerance is how long a strict (prepaid) session's accruals may keep failing,
	// for example through a database failover, before it is cut (0: three failures in a row).
	// A paying session whose accruals failed PaidAccrualFailureCap times in a row and for at
	// least PaidAccrualFailureWindow is ended as billing_unavailable (cap 0: never).
	StrictAccrualTolerance   time.Duration
	PaidAccrualFailureCap    int
	PaidAccrualFailureWindow time.Duration

	// Shared rate limits (hardening 2026-12-17), enforced through RateLimiter across every
	// gateway; a zero rate leaves that limit off (today's behaviour). Paying and playground
	// admissions spend one token from the payer org's bucket and one from the credential's
	// (API key or grant); client-secret mints spend one from the org's mint bucket. A limiter
	// error lets the request through: admission itself needs the same database.
	RateLimiter                           realtime.RateLimiter
	OrgSessionsPerMinute, OrgSessionBurst int
	KeySessionsPerMinute, KeySessionBurst int
	OrgMintsPerMinute, OrgMintBurst       int

	// accrualFailures counts failed accruals since the process started (admission summary).
	accrualFailures *atomic.Int64
	// startsUnrecorded counts sessions that ended with their billing start unrecorded (they
	// go uncharged).
	startsUnrecorded *atomic.Int64
}

// RealtimeProxy serves /v1/realtime (WebSocket) and /v1/realtime/calls (WebRTC SDP) as a
// payload-blind front door over the app proxy (ADR-151, ADR-056).
type RealtimeProxy struct {
	cfg   RealtimeConfig
	proxy *AppProxy

	mu       sync.Mutex
	sessions map[*realtimeSession]struct{}
	gate     *realtimeGate
	handler  http.Handler
}

// NewRealtimeProxy validates cfg and registers the proxy's drain notice.
func NewRealtimeProxy(cfg RealtimeConfig) (*RealtimeProxy, error) {
	if cfg.Proxy == nil || cfg.Credentials == nil || cfg.Resolver == nil {
		return nil, errors.New("realtime proxy: proxy, credentials and resolver required")
	}
	defaults := []struct {
		value *time.Duration
		def   time.Duration
	}{
		{&cfg.FirstEventTimeout, 10 * time.Second}, {&cfg.AccrualInterval, time.Minute},
		{&cfg.DrainNotice, 120 * time.Second}, {&cfg.MaxDurationNotice, time.Minute},
		{&cfg.ShutdownNotice, 30 * time.Second}, {&cfg.BillingTimeout, 5 * time.Second},
		{&cfg.PlaygroundShedNotice, defaultPlaygroundShedNotice},
	}
	for _, d := range defaults {
		if *d.value == 0 {
			*d.value = d.def
		}
		if *d.value < 0 {
			return nil, errors.New("realtime proxy: timings must be positive")
		}
	}
	for _, limit := range [][2]int{{cfg.OrgSessionsPerMinute, cfg.OrgSessionBurst}, {cfg.KeySessionsPerMinute, cfg.KeySessionBurst}, {cfg.OrgMintsPerMinute, cfg.OrgMintBurst}} {
		if limit[0] < 0 || limit[1] < 0 || (limit[0] > 0 && (limit[1] == 0 || cfg.RateLimiter == nil)) {
			return nil, errors.New("realtime proxy: a shared rate needs a positive burst and a rate limiter")
		}
	}
	if cfg.StrictAccrualTolerance < 0 || cfg.PaidAccrualFailureCap < 0 || cfg.PaidAccrualFailureWindow < 0 {
		return nil, errors.New("realtime proxy: accrual failure policy must not be negative")
	}
	cfg.accrualFailures, cfg.startsUnrecorded = new(atomic.Int64), new(atomic.Int64)
	for _, n := range []struct {
		value *int
		def   int
	}{{&cfg.TestSessionsPerMinute, defaultTestSessionsPerMinute}, {&cfg.TestBurst, defaultTestBurst}, {&cfg.PlaygroundPerIP, defaultPlaygroundPerIP}} {
		if *n.value == 0 {
			*n.value = n.def
		}
		if *n.value < 0 {
			return nil, errors.New("realtime proxy: limits must be positive")
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = cfg.Proxy.cfg.Logger
	}
	rp := &RealtimeProxy{cfg: cfg, proxy: cfg.Proxy, sessions: map[*realtimeSession]struct{}{}, gate: newRealtimeGate()}
	rp.handler = realtimeCORS(cfg.CORSOrigins, http.HandlerFunc(rp.route))
	cfg.Proxy.onDrain(func() { rp.notifyShutdown(cfg.ShutdownNotice) })
	return rp, nil
}

// IsRealtimePath reports whether path belongs to the /v1/realtime front door. The legacy
// session route lives at /v1/legacy-realtime/{session} (ADR-151 §12).
func IsRealtimePath(path string) bool {
	return path == "/v1/realtime" || strings.HasPrefix(path, "/v1/realtime/")
}

func (rp *RealtimeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rp.handler.ServeHTTP(w, r)
}

func (rp *RealtimeProxy) route(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/realtime":
		rp.serveSocket(w, r)
	case "/v1/realtime/calls":
		rp.serveCalls(w, r)
	case "/v1/realtime/client_secrets", "/v1/realtime/client_secrets/revoke":
		if rp.cfg.Grants == nil {
			rp.writeError(w, errRealtimeNotFound)
			return
		}
		rp.serveClientSecrets(w, r)
	default:
		rp.writeError(w, errRealtimeNotFound)
	}
}

// UrgentDrain gives every live session on app (and on replica, when set) a 120 s going-away
// notice, then ends it as drain (ADR-151 §8.2). Only urgent events call it: host failure in
// progress, a security patch, an operator force-drain. Routine drains never do. It returns how
// many sessions were notified on this gateway.
func (rp *RealtimeProxy) UrgentDrain(app, replicaID string) int {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	n := 0
	for s := range rp.sessions {
		if s.lease.App == app && (replicaID == "" || s.lease.ReplicaID == replicaID) {
			s.urgentDrain()
			n++
		}
	}
	return n
}

func (rp *RealtimeProxy) notifyShutdown(notice time.Duration) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	for s := range rp.sessions {
		s.gatewayShutdown(notice)
	}
}

func (rp *RealtimeProxy) track(s *realtimeSession) {
	rp.mu.Lock()
	rp.sessions[s] = struct{}{}
	rp.mu.Unlock()
}

func (rp *RealtimeProxy) untrack(s *realtimeSession) {
	rp.mu.Lock()
	delete(rp.sessions, s)
	rp.mu.Unlock()
}

var (
	errRealtimeNotFound    = &realtime.Error{Status: http.StatusNotFound, Code: "not_found", Message: "no such route"}
	errRealtimeUnavailable = realtime.ErrUnavailable
)

// writeRealtimeError answers with OpenAI's error shape (ADR-151 §7.1).
func writeRealtimeError(w http.ResponseWriter, err error) { realtime.WriteHTTPError(w, err) }

// writeError answers with OpenAI's error shape and logs the cause of an internal failure,
// whose text the client never sees. Credentials are never in err.
func (rp *RealtimeProxy) writeError(w http.ResponseWriter, err error) {
	var typed *realtime.Error
	if !errors.As(err, &typed) {
		rp.cfg.Logger.Error("realtime request failed", "error", err)
	}
	writeRealtimeError(w, err)
}

// AccrualFailures is how many realtime accruals failed since the process started.
func (rp *RealtimeProxy) AccrualFailures() int64 { return rp.cfg.accrualFailures.Load() }

// StartsUnrecorded is how many sessions ended with their billing start unrecorded.
func (rp *RealtimeProxy) StartsUnrecorded() int64 { return rp.cfg.startsUnrecorded.Load() }

// realtimeAdmissionError maps an app admission refusal to ADR-151's codes. Owner-side held
// caps (app_org_session_limits) are the payer's concurrency limit only when the payer is the
// owner; for a catalog session they are our capacity.
func realtimeAdmissionError(err error, metered bool) error {
	var refusal *appcontrol.CapacityRefusal
	var admitted *appcontrol.AdmittedRefusal
	switch {
	case errors.As(err, &refusal):
		base := realtime.ErrCapacityBusy
		switch refusal.Code {
		case appcontrol.CapacityStarting:
			base = realtime.ErrCapacityStarting
		case appcontrol.AdmissionOverloaded:
			base = realtime.ErrOverloaded
		}
		e := *base
		if refusal.RetryAfter > 0 {
			e.RetryAfter = refusal.RetryAfter
		}
		return &e
	case errors.Is(err, appcontrol.ErrOverloaded), errors.As(err, &admitted):
		return realtime.ErrOverloaded
	case errors.Is(err, appcontrol.ErrQueueFull):
		return realtime.ErrQueueFull
	case errors.Is(err, appcontrol.ErrSessionQuota):
		if metered {
			return realtime.ErrModelSessionLimit
		}
		return realtime.ErrConcurrencyLimit
	case errors.Is(err, appcontrol.ErrSessionGrant), errors.Is(err, errUnauthorized):
		return realtime.ErrInvalidGrant
	case errors.Is(err, appcontrol.ErrUnknownApp):
		return realtime.ErrModelNotFound
	case errors.Is(err, appcontrol.ErrWrongTransport), errors.Is(err, appcontrol.ErrUnsupportedProtocol):
		return realtime.ErrModelNotRealtime.With("the model does not serve this transport", "model")
	case errors.Is(err, appcontrol.ErrAppPaused), errors.Is(err, appcontrol.ErrAppSuspended), errors.Is(err, appcontrol.ErrCapacity):
		return realtime.ErrCapacityBusy
	}
	return err
}

const openAIKeySubprotocol = "openai-insecure-api-key."

// validGrantToken is a session grant's exact shape: sg_ and 64 hex.
func validGrantToken(token string) bool {
	rest, ok := strings.CutPrefix(token, appcontrol.SessionGrantPrefix)
	if !ok || len(rest) != 64 {
		return false
	}
	_, err := hex.DecodeString(rest)
	return err == nil
}

// realtimeRequest prepares a /v1/realtime upgrade for the shared handshake: the OpenAI-named
// subprotocol becomes the reserved grant element, and the model parameter is removed so it
// never reaches the app (ADR-151 §2). It returns the element the client offered, answered when
// the app selects none.
func realtimeRequest(r *http.Request) (*http.Request, string, error) {
	var offered string
	var lines []string
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		parts := strings.Split(line, ",")
		for i, part := range parts {
			part = strings.TrimSpace(part)
			value, ok := cutPrefixFold(part, openAIKeySubprotocol)
			if !ok {
				parts[i] = part
				continue
			}
			if !validGrantToken(value) {
				return nil, "", realtime.ErrAPIKeyInBrowser
			}
			if offered != "" {
				return nil, "", realtime.ErrInvalidGrant.With("more than one credential subprotocol", "")
			}
			offered, parts[i] = part, grantSubprotocolPrefix+value
		}
		lines = append(lines, strings.Join(parts, ", "))
	}
	clone := r.Clone(r.Context())
	if lines != nil {
		clone.Header.Del("Sec-WebSocket-Protocol")
		for _, line := range lines {
			clone.Header.Add("Sec-WebSocket-Protocol", line)
		}
	}
	clone.URL.RawQuery = withoutQueryName(r.URL.RawQuery, "model")
	return clone, offered, nil
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

// withoutQueryName removes every parameter called name, keeping the rest byte for byte.
func withoutQueryName(raw, name string) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	kept := parts[:0]
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(key); err == nil && decoded == name {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

// queryModel is the one model parameter; required unless a grant names it.
func queryModel(r *http.Request, grant bool) (realtime.ModelRef, bool, error) {
	values, ok := r.URL.Query()["model"]
	if !ok {
		if grant {
			return realtime.ModelRef{}, false, nil
		}
		return realtime.ModelRef{}, false, realtime.ErrInvalidModel
	}
	if len(values) != 1 {
		return realtime.ModelRef{}, false, realtime.ErrInvalidModel
	}
	ref, err := realtime.ParseModelRef(values[0])
	return ref, err == nil, err
}

// realtimeCaller authenticates the credential and returns the caller, the reference to
// resolve and, for a grant, its terms.
func (rp *RealtimeProxy) realtimeCaller(ctx context.Context, r *http.Request, key, grant string) (realtime.Caller, realtime.ModelRef, *realtime.GrantTerms, error) {
	asked, given, err := queryModel(r, grant != "")
	if err != nil {
		return realtime.Caller{}, realtime.ModelRef{}, nil, err
	}
	if grant == "" {
		org, test, err := rp.cfg.Credentials.InvokeKey(ctx, key)
		if err != nil {
			return realtime.Caller{}, realtime.ModelRef{}, nil, credentialError(err, realtime.ErrInvalidAPIKey)
		}
		return realtime.Caller{OrgID: org, Purpose: realtime.PurposeAPI, Test: test}, asked, nil, nil
	}
	terms, err := rp.cfg.Credentials.GrantTerms(ctx, grant)
	if err != nil {
		return realtime.Caller{}, realtime.ModelRef{}, nil, credentialError(err, realtime.ErrInvalidGrant)
	}
	ref, err := terms.ConnectRef()
	if err != nil {
		return realtime.Caller{}, realtime.ModelRef{}, nil, realtime.ErrInvalidGrant
	}
	if given && asked.Raw != terms.ModelRef && asked.Raw != ref.Raw {
		return realtime.Caller{}, realtime.ModelRef{}, nil, realtime.ErrInvalidModel.With("the client secret was minted for another model", "model")
	}
	purpose := terms.Purpose
	if purpose == "" {
		purpose = realtime.PurposeAPI
	}
	return realtime.Caller{OrgID: terms.PayerOrgID, Purpose: purpose, Test: terms.Test}, ref, &terms, nil
}

// credentialError keeps a typed credential refusal and hides every other failure.
func credentialError(err, refusal error) error {
	var e *realtime.Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, appcontrol.ErrSessionGrant) || errors.Is(err, errUnauthorized) {
		return refusal
	}
	return fmt.Errorf("realtime credential: %w", err)
}

// resolve resolves ref for caller and checks a grant still opens the app it was minted for.
func (rp *RealtimeProxy) resolve(ctx context.Context, ref realtime.ModelRef, caller realtime.Caller, terms *realtime.GrantTerms) (realtime.Resolution, error) {
	res, err := rp.cfg.Resolver.Resolve(ctx, ref, caller)
	if err != nil {
		return realtime.Resolution{}, err
	}
	if res.AdapterVersion == "" {
		return realtime.Resolution{}, realtime.ErrModelNotRealtime
	}
	if terms != nil && (res.App != terms.App || res.OwnerOrgID != terms.OwnerOrgID) {
		return realtime.Resolution{}, realtime.ErrInvalidGrant
	}
	if caller.Test && !res.TestMode {
		return realtime.Resolution{}, realtime.ErrTestModelOnly
	}
	if res.TestMode && !(caller.Test && rp.cfg.TestBilling != nil) {
		// Test models are free: a live key is never charged for one, and a test key is
		// metered only on the test ledger when there is one.
		res.Metered, res.PriceMicrosPerMinute = false, 0
	}
	if res.Metered && (res.PriceMicrosPerMinute <= 0 || rp.billingFor(caller) == nil) {
		return realtime.Resolution{}, errRealtimeUnavailable
	}
	return res, nil
}

// billingFor is the ledger that meters caller's sessions.
func (rp *RealtimeProxy) billingFor(caller realtime.Caller) realtime.SessionBilling {
	if caller.Test {
		return rp.cfg.TestBilling
	}
	return rp.cfg.Billing
}

// newSession prepares the session clock and claims for an admitted lease, and admits the
// payer when the session is metered. On error the caller releases the lease.
func (rp *RealtimeProxy) newSession(ctx context.Context, lease *appcontrol.Lease, res realtime.Resolution, caller realtime.Caller, terms *realtime.GrantTerms, transport realtime.Transport) (*realtimeSession, error) {
	maxSeconds := res.MaxSessionSeconds
	if terms != nil && terms.MaxSessionSeconds > 0 && (maxSeconds <= 0 || terms.MaxSessionSeconds < maxSeconds) {
		maxSeconds = terms.MaxSessionSeconds
	}
	playground := caller.Purpose == realtime.PurposePlayground
	if playground && (maxSeconds <= 0 || maxSeconds > realtime.PlaygroundMaxSessionSeconds) {
		maxSeconds = realtime.PlaygroundMaxSessionSeconds
	}
	if maxSeconds > 0 {
		lease.MaxDuration = min(lease.MaxDuration, time.Duration(maxSeconds)*time.Second)
	}
	idle := time.Duration(res.IdleTimeoutSeconds) * time.Second
	if idle <= 0 {
		idle = 120 * time.Second
	}
	if playground {
		idle = min(idle, realtime.PlaygroundIdleTimeoutSeconds*time.Second)
	}
	lease.IdleTimeout = idle
	s := &realtimeSession{
		rp: rp, billing: rp.billingFor(caller), resolution: res, payer: caller.OrgID, metered: res.Metered, lease: *lease,
		idle: idle, clientIdle: transport == realtime.TransportWebSocket, playground: playground, created: time.Now(), test: caller.Test,
	}
	if transport == realtime.TransportWebSocket {
		s.firstEvent = rp.cfg.FirstEventTimeout
	}
	token, err := realtime.NewControlToken()
	if err != nil {
		return nil, err
	}
	s.controlToken = token
	claims := realtime.Claims{
		SessionID: lease.SessionID, ModelRef: res.Ref.Raw, ResolvedModel: res.ResolvedModel,
		Credential: realtime.CredentialAPIKey, Purpose: caller.Purpose, Transport: transport,
		Limits: realtime.Limits{
			MaxSessionSeconds: int(lease.MaxDuration / time.Second), IdleTimeoutSeconds: int(idle / time.Second),
			FirstEventTimeoutSeconds: int(rp.cfg.FirstEventTimeout / time.Second),
			EndsAt:                   time.Now().Add(lease.MaxDuration).UTC().Truncate(time.Second),
		},
		Billing: realtime.Billing{Metered: res.Metered},
	}
	if terms != nil {
		claims.ModelRef = terms.ModelRef
		claims.Credential = realtime.CredentialGrant
		if terms.Purpose == realtime.PurposePlayground {
			claims.Credential = realtime.CredentialPlayground
		}
		claims.EndUserID, claims.Preset, claims.Locked = terms.EndUserID, terms.Preset, terms.Locked
		if terms.Test {
			claims.Simulate = terms.Simulate
		}
		s.maxSpend = terms.MaxSpendMicros
	}
	if s.claimsHeader, err = realtime.EncodeClaims(claims); err != nil {
		return nil, err
	}
	if !res.Metered {
		return s, nil
	}
	admission := realtime.BillingAdmission{
		SessionID: lease.SessionID, PayerOrgID: caller.OrgID, OwnerOrgID: res.OwnerOrgID, App: res.App,
		ModelRef: res.Ref.Raw, Revision: res.Revision, PriceMicrosPerMinute: res.PriceMicrosPerMinute,
		MaxSessionSeconds: int(lease.MaxDuration / time.Second), MaxSpendMicros: s.maxSpend, Purpose: caller.Purpose,
	}
	if terms != nil {
		admission.ModelRef, admission.EndUserID, admission.PlaygroundUserID = terms.ModelRef, terms.EndUserID, terms.PlaygroundUserID
	}
	call, done := context.WithTimeout(ctx, rp.cfg.BillingTimeout)
	defer done()
	account, err := s.billing.Admit(call, admission)
	if err != nil {
		var refusal *realtime.Error
		if !errors.As(err, &refusal) {
			// A timeout or reset may follow a committed admission: settle after the release
			// (every SessionBilling call is idempotent) so no hold or live count is left.
			s.admitted = true
			return s, fmt.Errorf("realtime billing admission: %w", err)
		}
		return nil, err
	}
	s.admitted, s.admission = true, account
	return s, nil
}

// refuseAdmitted releases a lease refused after admission and settles any billing admission
// that may have been recorded.
func (rp *RealtimeProxy) refuseAdmitted(lease appcontrol.Lease, s *realtimeSession) {
	if rp.releaseRefused(lease) && s != nil {
		cleanup, done := context.WithTimeout(context.Background(), rp.cfg.BillingTimeout)
		defer done()
		s.settle(cleanup)
	}
}

// releaseRefused releases an admitted lease that never reached the app and reports whether the
// release was confirmed.
func (rp *RealtimeProxy) releaseRefused(lease appcontrol.Lease) bool {
	cleanup, done := context.WithTimeout(context.Background(), rp.proxy.cfg.CleanupTimeout)
	defer done()
	if err := rp.proxy.cfg.Authority.Release(cleanup, lease, "handshake_failed", false); err != nil {
		rp.proxy.cfg.Metrics.unconfirmedRelease()
		rp.cfg.Logger.Error("realtime session release unconfirmed", "session", lease.SessionID, "error", err)
		return false
	}
	return true
}

// admissionRefusal maps an admission refusal for caller. A paying session refused for capacity
// sheds the oldest live playground session on the app, so it may retry shortly; a refused
// playground session is told the playground is busy.
func (rp *RealtimeProxy) admissionRefusal(err error, caller realtime.Caller, res realtime.Resolution) error {
	refusal := realtimeAdmissionError(err, res.Metered)
	switch {
	case caller.Purpose == realtime.PurposePlayground && capacityRefusal(err):
		return realtime.ErrPlaygroundShed
	case !caller.Test && caller.Purpose != realtime.PurposePlayground && rp.shedPlayground(res.App, err):
		var typed *realtime.Error
		if errors.As(refusal, &typed) {
			shed := *typed
			shed.RetryAfter = rp.cfg.PlaygroundShedNotice
			return &shed
		}
	}
	return refusal
}

// admissionContext bounds the capacity wait as the app routes do (ADR-090), and marks the
// admission as /v1/realtime: only realtime client secrets redeem there, and only there.
func (rp *RealtimeProxy) admissionContext(ctx context.Context, maxWait time.Duration) (context.Context, context.CancelFunc) {
	waiting := realtime.WithGrantRedemption(ctx)
	if maxWait > 0 {
		waiting = appcontrol.WithMaxWait(waiting, maxWait)
	}
	if rp.proxy.cfg.AdmissionTimeout > 0 {
		return context.WithTimeout(waiting, rp.proxy.cfg.AdmissionTimeout)
	}
	return context.WithCancel(waiting)
}

func (rp *RealtimeProxy) serveSocket(w http.ResponseWriter, r *http.Request) {
	p := rp.proxy
	done, closed := p.enter()
	if closed != "" {
		rp.writeError(w, realtime.ErrOverloaded.With(closed, ""))
		return
	}
	defer done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	upgrade, offered, err := realtimeRequest(r)
	if err != nil {
		rp.writeError(w, err)
		return
	}
	handshake, refused := parseAppHandshake(upgrade, p.allowed)
	if refused != nil {
		p.cfg.Metrics.refusedRequest(transportWebSocket, refused.status)
		code := "invalid_request"
		if refused.status == http.StatusUnauthorized {
			code = realtime.ErrInvalidAPIKey.Code
		}
		rp.writeError(w, &realtime.Error{Status: refused.status, Code: code, Message: refused.reason})
		return
	}
	if handshake.ticket != "" {
		rp.writeError(w, realtime.ErrInvalidGrant)
		return
	}
	if offered != "" {
		// Answer with the element the client offered; the rewritten one was for parsing only.
		handshake.reserved = offered
		upgrade.Header.Del("Sec-WebSocket-Protocol")
		for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
			upgrade.Header.Add("Sec-WebSocket-Protocol", line)
		}
	}
	// The model is read from the client's own query; upgrade no longer carries it.
	caller, ref, terms, err := rp.realtimeCaller(ctx, r, handshake.key, handshake.grant)
	if caller.OrgID != "" {
		setKeyMode(w, caller.Test)
	}
	if err != nil {
		rp.writeError(w, err)
		return
	}
	res, err := rp.resolve(ctx, ref, caller, terms)
	if err != nil {
		rp.writeError(w, err)
		return
	}
	if err := rp.allowSession(ctx, caller, handshake.key+handshake.grant); err != nil {
		rp.writeError(w, err)
		return
	}
	slot, maxWait, err := rp.gateAdmission(ctx, r, caller, res, terms, handshake.maxWait)
	if err != nil {
		rp.writeError(w, err)
		return
	}
	defer slot.releaseUnlessKept()
	waiting, stopWaiting := rp.admissionContext(ctx, maxWait)
	defer stopWaiting()
	requested := p.cfg.Metrics.startAdmission()
	served := rp.payingWait(caller, res.App)
	var lease appcontrol.Lease
	if terms != nil {
		if p.cfg.GrantAuthority == nil {
			err = errUnauthorized
		} else {
			lease, err = p.cfg.GrantAuthority.AcquireGrant(waiting, handshake.grant, res.App)
		}
	} else {
		lease, err = p.cfg.Authority.Acquire(waiting, res.OwnerOrgID, res.App)
	}
	served()
	setup := newSessionSetup(requested)
	setup.record(setupAdmission, time.Since(requested))
	p.cfg.Metrics.admitted(transportWebSocket, err, requested)
	if err != nil {
		p.logAdmissionRefusal(res.App, transportWebSocket, requested, err)
		rp.writeError(w, rp.admissionRefusal(err, caller, res))
		return
	}
	session, err := rp.newSession(ctx, &lease, res, caller, terms, realtime.TransportWebSocket)
	if err != nil {
		rp.refuseAdmitted(lease, session)
		rp.writeError(w, err)
		return
	}
	session.slot = slot
	admit, admitDone := context.WithTimeout(ctx, p.cfg.HandshakeTimeout)
	defer admitDone()
	p.serveAdmitted(ctx, admit, w, upgrade, appRoute{kind: routeSessions, app: res.App}, transportWebSocket, handshake, lease, setup, session)
}
