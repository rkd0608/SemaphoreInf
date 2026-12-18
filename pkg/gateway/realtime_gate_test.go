package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// A test key opens semafore/* fakes only, unmetered without the test ledger, and every
// response says the key is a test key.
func TestRealtimeTestKeyOpensFakesUnmetered(t *testing.T) {
	f := newRTFixture(t, nil)
	c, resp, err := f.dial(t, "?model=semafore/fake-turn", keyHeader(rtTestKey))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get(realtime.KeyModeHeader) != "test" {
		t.Fatalf("key mode %q", resp.Header.Get(realtime.KeyModeHeader))
	}
	readFrame(t, c)
	claims, err := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if err != nil || claims.Billing.Metered {
		t.Fatalf("claims %+v %v", claims, err)
	}
	if _, _, ok := f.billing.Session(claims.SessionID); ok {
		t.Fatal("a test session reached the payer's ledger")
	}

	_, resp, err = f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtTestKey))
	if err == nil {
		t.Fatal("a test key opened a live model")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusForbidden || code != "test_key_model" {
		t.Fatalf("%d %s", status, code)
	}
	if resp.Header.Get(realtime.KeyModeHeader) != "test" {
		t.Fatal("refusal without key mode")
	}
}

func TestRealtimeLiveKeyReportsLiveMode(t *testing.T) {
	f := newRTFixture(t, nil)
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get(realtime.KeyModeHeader) != "live" {
		t.Fatalf("key mode %q", resp.Header.Get(realtime.KeyModeHeader))
	}
}

// A test session is metered on the test ledger when one is configured, never the live one.
func TestRealtimeTestKeyUsesTheTestLedger(t *testing.T) {
	var testLedger *rtCountingBilling
	f := newRTFixture(t, func(c *RealtimeConfig) {
		testLedger = &rtCountingBilling{SessionBilling: c.Billing}
		c.TestBilling = testLedger
		c.Billing = &rtCountingBilling{SessionBilling: c.Billing, fail: true}
	})
	c := f.mustDial(t, "?model=semafore/fake-turn", keyHeader(rtTestKey))
	readFrame(t, c)
	if testLedger.admits() != 1 {
		t.Fatalf("test ledger admits %d", testLedger.admits())
	}
}

// The gateway-local test rate refuses a burst past its limit.
func TestRealtimeTestKeyIsRateLimited(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.TestSessionsPerMinute, c.TestBurst = 1, 2 })
	for i := 0; i < 2; i++ {
		c := f.mustDial(t, "?model=semafore/fake-turn", keyHeader(rtTestKey))
		_ = c.CloseNow()
	}
	_, resp, err := f.dial(t, "?model=semafore/fake-turn", keyHeader(rtTestKey))
	if err == nil {
		t.Fatal("past the test rate")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusTooManyRequests || code != "test_rate_limited" {
		t.Fatalf("%d %s", status, code)
	}
}

// simulate is minted only by a test key, reaches the adapter in the claims, and the adapter's
// own pre-upgrade refusal passes through to the test client.
func TestRealtimeSimulateReachesTheAdapter(t *testing.T) {
	f := newRTFixture(t, withGrants)
	live := f.mint(t, rtKey, `{"session":{"model":"qwen/qwen3-omni"},"x_semafore":{"simulate":{"outcome":"model_error"}}}`)
	if live.status != http.StatusBadRequest || live.code != "unsupported_parameter" || live.param != "x_semafore.simulate" {
		t.Fatalf("live key simulate: %d %s %s", live.status, live.code, live.param)
	}
	got := f.mint(t, rtTestKey, `{"session":{"model":"semafore/fake-turn"},"x_semafore":{"simulate":{ "outcome" : "model_error", "after_s": 3 }}}`)
	if got.status != http.StatusCreated || got.header.Get(realtime.KeyModeHeader) != "test" {
		t.Fatalf("%d %s", got.status, got.rawBody)
	}
	c := f.mustDial(t, "", keyHeader(got.body.Value))
	readFrame(t, c)
	claims, err := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if err != nil || string(claims.Simulate) != `{"outcome":"model_error","after_s":3}` {
		t.Fatalf("simulate %s %v", claims.Simulate, err)
	}

	f.adapter.mu.Lock()
	f.adapter.refuse = http.StatusPaymentRequired
	f.adapter.mu.Unlock()
	refused := f.mint(t, rtTestKey, `{"session":{"model":"semafore/fake-turn"},"x_semafore":{"simulate":{"outcome":"payment_required"}}}`)
	_, resp, err := f.dial(t, "", keyHeader(refused.body.Value))
	if err == nil {
		t.Fatal("connected through a simulated refusal")
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusPaymentRequired || resp.Header.Get("Retry-After") != "7" || !strings.Contains(string(body), "simulated_refusal") {
		t.Fatalf("%d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
}

func TestRealtimeTestKeyMintsFakesOnly(t *testing.T) {
	f := newRTFixture(t, withGrants)
	got := f.mint(t, rtTestKey, `{"session":{"model":"qwen/qwen3-omni"}}`)
	if got.status != http.StatusForbidden || got.code != "test_key_model" || got.param != "session.model" {
		t.Fatalf("%d %s %s", got.status, got.code, got.param)
	}
}

// Playground sessions get the locked strict limits whatever the grant or model says.
func TestRealtimePlaygroundLimitsAreLocked(t *testing.T) {
	f := newRTFixture(t, nil)
	grant := rtGrant(41)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
		Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-1", MaxSessionSeconds: 3600}
	c := f.mustDial(t, "", keyHeader(grant))
	readFrame(t, c)
	claims, err := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Limits.MaxSessionSeconds != realtime.PlaygroundMaxSessionSeconds || claims.Limits.IdleTimeoutSeconds != realtime.PlaygroundIdleTimeoutSeconds ||
		claims.Credential != realtime.CredentialPlayground {
		t.Fatalf("claims %+v", claims)
	}
}

// Live playground sessions from one network are capped on this gateway; the slot frees when
// the session ends.
func TestRealtimePlaygroundPerNetworkLimit(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.PlaygroundPerIP = 1
		c.ClientIP = ForwardedClientIP("X-Forwarded-For")
	})
	network := http.Header{"X-Forwarded-For": {"198.51.100.1, 2001:db8:1:2::1"}}
	with := func(h http.Header) http.Header {
		for k, v := range network {
			h[k] = v
		}
		return h
	}
	playground := func(n int) string {
		grant := rtGrant(n)
		f.creds.mu.Lock()
		f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
			Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-" + string(rune('a'+n))}
		f.creds.mu.Unlock()
		return grant
	}
	c := f.mustDial(t, "", with(keyHeader(playground(51))))
	readFrame(t, c)
	if wait := f.authority.lastWait; wait != playgroundWait {
		t.Fatalf("playground admission wait %v: it must not queue", wait)
	}
	// Another address in the same /64, and a spoofed first entry, are the same network.
	network = http.Header{"X-Forwarded-For": {"203.0.113.7, 2001:db8:1:2::99"}}
	_, resp, err := f.dial(t, "", with(keyHeader(playground(52))))
	if err == nil {
		t.Fatal("past the per-network playground limit")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusTooManyRequests || code != "playground_limit_reached" {
		t.Fatalf("%d %s", status, code)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	f.waitRelease(t)
	rtWaitFor(t, func() bool {
		next, _, err := f.dial(t, "", with(keyHeader(playground(53))))
		if err == nil {
			_ = next.CloseNow()
		}
		return err == nil
	})
}

// A paying session refused for capacity sheds the oldest live playground session on the app
// with a short notice and is told to retry after it.
func TestRealtimePayingSessionShedsPlayground(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.PlaygroundShedNotice = 300 * time.Millisecond })
	grant := rtGrant(61)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
		Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-1"}
	pc := f.mustDial(t, "", keyHeader(grant))
	keepTalking(pc)
	readFrame(t, pc)

	f.authority.mu.Lock()
	f.authority.fail = &appcontrol.CapacityRefusal{Code: appcontrol.CapacityBusy, RetryAfter: time.Second}
	f.authority.mu.Unlock()
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("admitted past capacity")
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
		// 300 ms rounds up to one second.
		t.Fatalf("%d retry %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonDrain)
	if code, reason := readClose(t, pc, 5*time.Second); reason != realtime.ReasonDrain {
		t.Fatalf("playground close %d %q", code, reason)
	}
}

// A playground session is refused while a paying admission waits on the same app, and is
// never queued itself.
func TestRealtimePlaygroundYieldsToWaitingPayingSessions(t *testing.T) {
	f := newRTFixture(t, nil)
	done := f.realtime.payingWait(realtime.Caller{OrgID: rtPayer, Purpose: realtime.PurposeAPI}, rtCatalogApp)
	defer done()
	grant := rtGrant(71)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
		Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-1"}
	_, resp, err := f.dial(t, "", keyHeader(grant))
	if err == nil {
		t.Fatal("playground admitted ahead of a waiting paying session")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusServiceUnavailable || code != "playground_capacity" {
		t.Fatalf("%d %s", status, code)
	}
}

// A start-on-request model with no ready replica records a start first; the daily limit's
// refusal reaches the client.
func TestRealtimeStartOnRequest(t *testing.T) {
	starts := &rtStarts{}
	readiness := &rtReadiness{}
	f := newRTFixture(t, func(c *RealtimeConfig) { c.Starts, c.Readiness = starts, readiness })
	f.resolver.StartOnRequest = map[string]bool{rtCatalogApp: true}

	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c)
	if got := starts.requests(); len(got) != 1 || got[0].App != rtCatalogApp || got[0].PayerOrgID != rtPayer || got[0].Revision != "2026-12-17" {
		t.Fatalf("starts %+v", got)
	}
	readiness.set(1)
	c2 := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c2)
	if len(starts.requests()) != 1 {
		t.Fatal("recorded a start with a ready replica")
	}
	readiness.set(0)
	starts.refuse(realtime.ErrStartLimitReached)
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("started past the daily limit")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusTooManyRequests || code != "start_limit_reached" {
		t.Fatalf("%d %s", status, code)
	}
}

type rtStarts struct {
	mu   sync.Mutex
	got  []realtime.StartRequest
	fail error
}

func (s *rtStarts) RequestStart(_ context.Context, req realtime.StartRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.got = append(s.got, req)
	return nil
}

func (s *rtStarts) requests() []realtime.StartRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]realtime.StartRequest(nil), s.got...)
}

func (s *rtStarts) refuse(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

type rtReadiness struct {
	mu    sync.Mutex
	ready int
}

func (r *rtReadiness) ReadyReplicas(context.Context, string, string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready, nil
}

func (r *rtReadiness) set(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ready = n
}

// rtCountingBilling counts admissions and can refuse every one.
type rtCountingBilling struct {
	realtime.SessionBilling
	mu   sync.Mutex
	n    int
	fail bool
}

func (b *rtCountingBilling) Admit(ctx context.Context, a realtime.BillingAdmission) (realtime.Account, error) {
	b.mu.Lock()
	b.n++
	fail := b.fail
	b.mu.Unlock()
	if fail {
		return realtime.Account{}, errors.New("live ledger used for a test session")
	}
	return b.SessionBilling.Admit(ctx, a)
}

func (b *rtCountingBilling) admits() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

// Test mode is the catalog's TestMode flag, not the owner: a tuned semafore/* model is live.
func TestRealtimeTestModeIsTheCatalogsFlag(t *testing.T) {
	f := newRTFixture(t, withGrants)
	_, resp, err := f.dial(t, "?model=semafore/tuned-voice", keyHeader(rtTestKey))
	if err == nil {
		t.Fatal("a test key opened a live semafore model")
	}
	if status, code, _ := rtErrorBody(t, resp); status != http.StatusForbidden || code != "test_key_model" {
		t.Fatalf("%d %s", status, code)
	}
	if got := f.mint(t, rtTestKey, `{"session":{"model":"semafore/tuned-voice"}}`); got.status != http.StatusForbidden || got.code != "test_key_model" {
		t.Fatalf("mint %d %s", got.status, got.code)
	}
}

// A live key on a test model is admitted and is free.
func TestRealtimeLiveKeyOnATestModelIsFree(t *testing.T) {
	f := newRTFixture(t, nil)
	c, resp, err := f.dial(t, "?model=semafore/fake-turn", keyHeader(rtKey))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get(realtime.KeyModeHeader) != "live" {
		t.Fatalf("key mode %q", resp.Header.Get(realtime.KeyModeHeader))
	}
	readFrame(t, c)
	claims, err := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if err != nil || claims.Billing.Metered {
		t.Fatalf("claims %+v %v", claims, err)
	}
	if _, _, ok := f.billing.Session(claims.SessionID); ok {
		t.Fatal("a live key was charged for a test model")
	}
}

// Without a trusted client address the per-network limit is off rather than counting every
// client behind the load balancer as one network.
func TestRealtimePlaygroundNetworkLimitNeedsTheClientAddress(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.PlaygroundPerIP = 1 })
	for n := 81; n < 84; n++ {
		grant := rtGrant(n)
		f.creds.mu.Lock()
		f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
			Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-" + string(rune('a'+n))}
		f.creds.mu.Unlock()
		c := f.mustDial(t, "", keyHeader(grant))
		readFrame(t, c)
	}
}

// One playground session is shed per app at a time, however many paying refusals arrive.
func TestRealtimeShedsOnePlaygroundSessionAtATime(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.PlaygroundShedNotice = 2 * time.Second })
	var conns []*websocket.Conn
	for n := 91; n < 93; n++ {
		grant := rtGrant(n)
		f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtStrict, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
			Purpose: realtime.PurposePlayground, PlaygroundUserID: "usr-" + string(rune('a'+n))}
		c := f.mustDial(t, "", keyHeader(grant))
		keepTalking(c)
		readFrame(t, c)
		conns = append(conns, c)
	}
	f.authority.mu.Lock()
	f.authority.fail = &appcontrol.CapacityRefusal{Code: appcontrol.CapacityBusy}
	f.authority.mu.Unlock()
	for i := 0; i < 3; i++ {
		if _, _, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey)); err == nil {
			t.Fatal("admitted past capacity")
		}
	}
	f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonDrain)
	select {
	case msg := <-f.adapter.control:
		t.Fatalf("a second session was shed: %+v", msg)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestRealtimeTestKeyMintsAreRateLimited(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) {
		withGrants(c)
		c.TestSessionsPerMinute, c.TestBurst = 1, 1
	})
	if got := f.mint(t, rtTestKey, `{"session":{"model":"semafore/fake-turn"}}`); got.status != http.StatusCreated {
		t.Fatalf("first mint %d", got.status)
	}
	if got := f.mint(t, rtTestKey, `{"session":{"model":"semafore/fake-turn"}}`); got.status != http.StatusTooManyRequests || got.code != "test_rate_limited" {
		t.Fatalf("second mint %d %s", got.status, got.code)
	}
}
