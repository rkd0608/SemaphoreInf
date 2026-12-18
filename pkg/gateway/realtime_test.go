package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
	"github.com/semaphoreinf/platform/pkg/realtime/realtimetest"
)

func TestRealtimeAPIKeySessionRelaysClaimsAndBills(t *testing.T) {
	f := newRTFixture(t, nil)
	header := keyHeader(rtKey)
	header.Set(realtime.ClaimsHeader, "forged")
	header.Set(realtime.ControlTokenHeader, "forged")
	header.Set("Semafore-Anything", "client")
	c := f.mustDial(t, "?model=qwen/qwen3-omni&opaque=1", header, "realtime")
	if c.Subprotocol() != "realtime" {
		t.Fatalf("subprotocol %q", c.Subprotocol())
	}
	if _, first := readFrame(t, c); string(first) != `{"type":"session.created"}` {
		t.Fatalf("first frame %q", first)
	}
	if err := c.Write(context.Background(), websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, echo := readFrame(t, c); string(echo) != "hello" {
		t.Fatalf("echo %q", echo)
	}
	upstream := f.adapter.lastHeader(t)
	if upstream.Get("Authorization") != "" || upstream.Get("Semafore-Anything") != "" {
		t.Fatal("client credential or platform header reached the app")
	}
	claims, err := realtime.DecodeClaims(upstream.Get(realtime.ClaimsHeader))
	if err != nil {
		t.Fatalf("claims %q: %v", upstream.Get(realtime.ClaimsHeader), err)
	}
	if claims.ModelRef != "qwen/qwen3-omni" || claims.ResolvedModel != "qwen/qwen3-omni@2026-12-17" ||
		claims.Credential != realtime.CredentialAPIKey || claims.Purpose != realtime.PurposeAPI ||
		claims.Transport != realtime.TransportWebSocket || !claims.Billing.Metered ||
		claims.Limits.MaxSessionSeconds != 3600 || claims.Limits.IdleTimeoutSeconds != 120 || claims.Limits.FirstEventTimeoutSeconds != 10 {
		t.Fatalf("claims = %+v", claims)
	}
	if token := upstream.Get(realtime.ControlTokenHeader); len(token) != 64 || token == "forged" {
		t.Fatalf("control token %q", token)
	}
	f.adapter.mu.Lock()
	query := f.adapter.queries[0]
	f.adapter.mu.Unlock()
	if query != "opaque=1" {
		t.Fatalf("query forwarded to the app = %q", query)
	}
	acquired, _ := f.authority.acquiredSnapshot()
	if len(acquired) != 1 || acquired[0] != rtSemafore+"|"+rtCatalogApp {
		t.Fatalf("admitted against %v, want the owner's catalog app", acquired)
	}
	if billable, _, ok := f.billing.Session(claims.SessionID); !ok || billable.IsZero() {
		t.Fatal("billable_from not recorded at the first upstream frame")
	}
	_ = c.Close(websocket.StatusNormalClosure, "bye")
	if reason := f.waitRelease(t); reason != "closed" {
		t.Fatalf("release reason %q", reason)
	}
	rtWaitFor(t, func() bool { return hasEntry(f.billing, "session:"+claims.SessionID+":end") })
}

func rtWaitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func hasEntry(b *realtimetest.Billing, ref string) bool {
	for _, e := range billingEntries(b) {
		if e.Ref == ref {
			return true
		}
	}
	return false
}

func billingEntries(b *realtimetest.Billing) []realtimetest.Entry {
	// Entries is appended under the fake's lock; Session takes that lock, so read after it.
	_, _, _ = b.Session("")
	return append([]realtimetest.Entry(nil), b.Entries...)
}

func TestRealtimeWrongOrgAppNameIsModelNotFound(t *testing.T) {
	f := newRTFixture(t, nil)
	bodies := map[string]string{}
	for _, model := range []string{rtOtherApp, "no-such-app", rtCatalogApp, "qwen/no-such-model", "qwen/qwen3-omni@2020-01-01"} {
		_, resp, err := f.dial(t, "?model="+url.QueryEscape(model), keyHeader(rtKey))
		if err == nil {
			t.Fatalf("%s: connected", model)
		}
		status, code, body := rtErrorBody(t, resp)
		if status != http.StatusNotFound || code != "model_not_found" {
			t.Fatalf("%s: %d %s", model, status, code)
		}
		encoded, _ := json.Marshal(body)
		bodies[model] = string(encoded)
	}
	if bodies[rtOtherApp] != bodies["no-such-app"] || bodies[rtCatalogApp] != bodies["no-such-app"] {
		t.Fatalf("another org's app is distinguishable: %v", bodies)
	}
	if acquired, grants := f.authority.acquiredSnapshot(); len(acquired)+len(grants) != 0 {
		t.Fatal("a refused model reached admission")
	}
}

func TestRealtimeResolutionRefusals(t *testing.T) {
	f := newRTFixture(t, nil)
	for _, tt := range []struct {
		query  string
		header http.Header
		status int
		code   string
	}{
		{"", keyHeader(rtKey), 400, "invalid_model"},
		{"?model=Qwen/Qwen3", keyHeader(rtKey), 400, "invalid_model"},
		{"?model=a&model=b", keyHeader(rtKey), 400, "invalid_model"},
		{"?model=plain-app", keyHeader(rtKey), 409, "model_not_realtime"},
		{"?model=nvidia/personaplex", keyHeader(rtKey), 403, "model_not_licensed_for_api"},
		{"?model=qwen/qwen3-omni@2026-11-01", keyHeader(rtKey), 410, "model_retired"},
		{"?model=qwen/qwen3-omni", keyHeader("sk_unknown"), 401, "invalid_api_key"},
		{"?model=qwen/qwen3-omni", nil, 401, "invalid_api_key"},
		{"?model=qwen/qwen3-omni", keyHeader(rtGrant(99)), 401, "invalid_grant"},
	} {
		t.Run(tt.query+"|"+tt.code, func(t *testing.T) {
			_, resp, err := f.dial(t, tt.query, tt.header)
			if err == nil {
				t.Fatal("connected")
			}
			if status, code, _ := rtErrorBody(t, resp); status != tt.status || code != tt.code {
				t.Fatalf("%d %s, want %d %s", status, code, tt.status, tt.code)
			}
		})
	}
}

func TestRealtimeOwnAppIsUnmeteredAndAdmittedAsTheOwner(t *testing.T) {
	f := newRTFixture(t, nil)
	c := f.mustDial(t, "?model="+rtOwnApp, keyHeader(rtKey))
	readFrame(t, c)
	claims, _ := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if claims.Billing.Metered || claims.ResolvedModel != rtOwnApp {
		t.Fatalf("claims = %+v", claims)
	}
	if _, _, ok := f.billing.Session(claims.SessionID); ok {
		t.Fatal("an own-app session was billed per second")
	}
	acquired, _ := f.authority.acquiredSnapshot()
	if acquired[0] != rtPayer+"|"+rtOwnApp {
		t.Fatalf("admitted as %v", acquired)
	}
}

func TestRealtimeBrowserAliasCarriesOnlyAGrant(t *testing.T) {
	f := newRTFixture(t, nil)
	browser := http.Header{"Origin": {"http://app.test"}}
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", browser, "realtime", "openai-insecure-api-key."+rtKey)
	if err == nil {
		t.Fatal("an API key in a subprotocol connected")
	}
	if status, code, _ := rtErrorBody(t, resp); status != 401 || code != "api_key_in_browser" {
		t.Fatalf("%d %s", status, code)
	}
	grant := rtGrant(1)
	f.creds.grants[grant] = realtime.GrantTerms{
		PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17",
		Purpose: realtime.PurposeAPI, MaxSessionSeconds: 600, EndUserID: "user-1",
		Preset: json.RawMessage(`{"instructions":"be brief"}`), Locked: []string{"model", "max_session_seconds", "max_spend_micros", "instructions"},
	}
	c := f.mustDial(t, "?model=qwen/qwen3-omni", browser, "realtime", "openai-insecure-api-key."+grant)
	if c.Subprotocol() != "realtime" {
		t.Fatalf("selected %q", c.Subprotocol())
	}
	readFrame(t, c)
	upstream := f.adapter.lastHeader(t)
	if offered := upstream.Get("Sec-WebSocket-Protocol"); strings.Contains(offered, "openai-insecure") || strings.Contains(offered, grant) || offered != "realtime" {
		t.Fatalf("the app was offered %q", offered)
	}
	claims, _ := realtime.DecodeClaims(upstream.Get(realtime.ClaimsHeader))
	if claims.Credential != realtime.CredentialGrant || claims.EndUserID != "user-1" || string(claims.Preset) != `{"instructions":"be brief"}` ||
		len(claims.Locked) != 4 || claims.Limits.MaxSessionSeconds != 600 {
		t.Fatalf("claims = %+v", claims)
	}
	_, grants := f.authority.acquiredSnapshot()
	if len(grants) != 1 || grants[0] != grant+"|"+rtCatalogApp {
		t.Fatalf("grant redeemed as %v", grants)
	}
}

func TestRealtimeBrowserAliasAnsweredWhenTheAppSelectsNone(t *testing.T) {
	f := newRTFixture(t, nil)
	grant := rtGrant(2)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17", Purpose: realtime.PurposeAPI}
	element := "openai-insecure-api-key." + grant
	c := f.mustDial(t, "", http.Header{"Origin": {"http://app.test"}}, element)
	if c.Subprotocol() != element {
		t.Fatalf("selected %q, want the offered element", c.Subprotocol())
	}
}

func TestRealtimeGrantForAnotherModelIsRefused(t *testing.T) {
	f := newRTFixture(t, nil)
	grant := rtGrant(3)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17", Purpose: realtime.PurposeAPI}
	_, resp, err := f.dial(t, "?model="+rtOwnApp, keyHeader(grant))
	if err == nil {
		t.Fatal("connected")
	}
	if status, code, _ := rtErrorBody(t, resp); status != 400 || code != "invalid_model" {
		t.Fatalf("%d %s", status, code)
	}
}

func TestRealtimeAdmissionRefusalsAre429Or503(t *testing.T) {
	t.Run("payer cap is 429", func(t *testing.T) {
		f := newRTFixture(t, nil)
		f.billing.Orgs[rtPayer].LiveSessionCap = 1
		c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
		readFrame(t, c)
		_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
		if err == nil {
			t.Fatal("second session over the cap connected")
		}
		if resp.Header.Get("Retry-After") == "" {
			t.Fatal("429 without Retry-After")
		}
		if status, code, body := rtErrorBody(t, resp); status != 429 || code != "concurrency_limit_reached" || body["type"] != "rate_limit_error" {
			t.Fatalf("%d %s %v", status, code, body)
		}
		if reason := f.waitRelease(t); reason != "handshake_failed" {
			t.Fatalf("refused session released as %q", reason)
		}
	})
	t.Run("capacity is 503", func(t *testing.T) {
		f := newRTFixture(t, nil)
		f.authority.fail = &appcontrol.CapacityRefusal{Code: appcontrol.CapacityStarting, RetryAfter: 7 * time.Second}
		_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
		if err == nil {
			t.Fatal("connected")
		}
		if resp.Header.Get("Retry-After") != "7" {
			t.Fatalf("Retry-After %q", resp.Header.Get("Retry-After"))
		}
		if status, code, _ := rtErrorBody(t, resp); status != 503 || code != "capacity_starting" {
			t.Fatalf("%d %s", status, code)
		}
	})
	t.Run("insufficient credit is 402", func(t *testing.T) {
		f := newRTFixture(t, nil)
		f.billing.Orgs[rtPayer].BalanceMicros = rtPrice - 1
		_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
		if err == nil {
			t.Fatal("connected")
		}
		if status, code, _ := rtErrorBody(t, resp); status != 402 || code != "insufficient_credit" {
			t.Fatalf("%d %s", status, code)
		}
		f.adapter.mu.Lock()
		dials := len(f.adapter.headers)
		f.adapter.mu.Unlock()
		if dials != 0 {
			t.Fatal("a refused payer's session dialed the replica")
		}
	})
	t.Run("owner quota on a catalog app is its own code, not capacity or the payer's limit", func(t *testing.T) {
		f := newRTFixture(t, nil)
		f.authority.fail = appcontrol.ErrSessionQuota
		_, resp, _ := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
		if status, code, _ := rtErrorBody(t, resp); status != 503 || code != "model_session_limit" {
			t.Fatalf("%d %s", status, code)
		}
		_, resp, _ = f.dial(t, "?model="+rtOwnApp, keyHeader(rtKey))
		if status, code, _ := rtErrorBody(t, resp); status != 429 || code != "concurrency_limit_reached" {
			t.Fatalf("own app: %d %s", status, code)
		}
	})
}

func TestRealtimeFirstEventTimeoutEndsUnjoinedAndUncharged(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.FirstEventTimeout = 300 * time.Millisecond })
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c)
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusPolicyViolation || reason != realtime.ReasonUnjoined {
		t.Fatalf("close %d %q", code, reason)
	}
	if r := f.waitRelease(t); r != realtime.ReasonUnjoined {
		t.Fatalf("release %q", r)
	}
	claims, _ := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	rtWaitFor(t, func() bool {
		_, charged, _ := f.billing.Session(claims.SessionID)
		return charged == 0
	})
}

func TestRealtimeIdleCountsClientFramesOnly(t *testing.T) {
	f := newRTFixture(t, nil)
	app := f.resolver.Apps[rtOwnApp]
	app.IdleTimeoutSeconds = 1
	f.resolver.Apps[rtOwnApp] = app
	f.adapter.chatter = 50 * time.Millisecond // continuous model output must not keep it alive
	c := f.mustDial(t, "?model="+rtOwnApp, keyHeader(rtKey))
	started := time.Now()
	if err := c.Write(context.Background(), websocket.MessageBinary, []byte{0}); err != nil {
		t.Fatal(err)
	}
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusPolicyViolation || reason != realtime.ReasonIdleTimeout {
		t.Fatalf("close %d %q", code, reason)
	}
	if elapsed := time.Since(started); elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("idle ended after %v", elapsed)
	}
}

func TestRealtimeMaxDurationSendsGoingAwayThenCloses(t *testing.T) {
	f := newRTFixture(t, nil)
	grant := rtGrant(4)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17", Purpose: realtime.PurposeAPI, MaxSessionSeconds: 2}
	c := f.mustDial(t, "", keyHeader(grant))
	go func() {
		for i := 0; i < 40; i++ {
			if c.Write(context.Background(), websocket.MessageText, []byte("a")) != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	msg := f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonMaxDuration)
	if msg.TimeLeftMS == nil || *msg.TimeLeftMS > 1100 || *msg.TimeLeftMS < 500 || msg.Deadline == nil || msg.V != 1 {
		t.Fatalf("going_away = %+v", msg)
	}
	f.adapter.mu.Lock()
	token := f.adapter.tokens[0]
	f.adapter.mu.Unlock()
	if token != f.adapter.lastHeader(t).Get(realtime.ControlTokenHeader) {
		t.Fatal("control message did not carry the session's control token")
	}
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusPolicyViolation || reason != realtime.ReasonMaxDuration {
		t.Fatalf("close %d %q", code, reason)
	}
}

func TestRealtimeSpendCapCutsWithNotice(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = 200 * time.Millisecond })
	grant := rtGrant(5)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17", Purpose: realtime.PurposeAPI, MaxSpendMicros: 1500}
	c := f.mustDial(t, "", keyHeader(grant))
	keepTalking(c)
	msg := f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonInsufficientCredit)
	if msg.TimeLeftMS == nil || *msg.TimeLeftMS > 1500 {
		t.Fatalf("going_away = %+v", msg)
	}
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusPolicyViolation || reason != realtime.ReasonInsufficientCredit {
		t.Fatalf("close %d %q", code, reason)
	}
	if r := f.waitRelease(t); r != realtime.ReasonInsufficientCredit {
		t.Fatalf("release %q", r)
	}
}

func keepTalking(c *websocket.Conn) {
	go func() {
		for {
			if c.Write(context.Background(), websocket.MessageText, []byte("a")) != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
}

func TestRealtimeStrictLowCreditWarnsAndAccrues(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = 300 * time.Millisecond })
	f.billing.Orgs[rtStrict].BalanceMicros = rtPrice * 2 // a hold of two minutes: under five
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtStrictKey))
	keepTalking(c)
	msg := f.adapter.waitControl(t, realtime.ControlCreditsLow, "")
	if msg.TimeLeftMS == nil || *msg.TimeLeftMS > 120_000 || msg.Deadline != nil {
		t.Fatalf("credits_low = %+v", msg)
	}
	time.Sleep(1300 * time.Millisecond)
	_ = c.Close(websocket.StatusNormalClosure, "")
	f.waitRelease(t)
	claims, _ := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	rtWaitFor(t, func() bool { return hasEntry(f.billing, "session:"+claims.SessionID+":end") })
	var accrued bool
	for _, e := range billingEntries(f.billing) {
		if strings.HasPrefix(e.Ref, "session:"+claims.SessionID+":") && !strings.HasSuffix(e.Ref, ":end") {
			accrued = true
		}
	}
	if !accrued {
		t.Fatal("no periodic accrual was made")
	}
	_, charged, _ := f.billing.Session(claims.SessionID)
	if charged < 1000 || charged > 3000 {
		t.Fatalf("charged %d micros for about one to two seconds", charged)
	}
}

func TestRealtimeUrgentDrainGivesNoticeThenEnds(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.DrainNotice = 400 * time.Millisecond })
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	keepTalking(c)
	readFrame(t, c)
	if n := f.realtime.UrgentDrain(rtCatalogApp, "other-replica"); n != 0 {
		t.Fatalf("drained %d sessions on another replica", n)
	}
	if n := f.realtime.UrgentDrain(rtCatalogApp, ""); n != 1 {
		t.Fatalf("drained %d sessions", n)
	}
	msg := f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonDrain)
	if msg.TimeLeftMS == nil || *msg.TimeLeftMS > 400 {
		t.Fatalf("going_away = %+v", msg)
	}
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusGoingAway || reason != realtime.ReasonDrain {
		t.Fatalf("close %d %q", code, reason)
	}
}

func TestRealtimeGatewayDrainNeverCutsALiveCall(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.ShutdownNotice = time.Second })
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c)
	f.proxy.Drain()
	msg := f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonGatewayShutdown)
	if msg.TimeLeftMS == nil {
		t.Fatalf("going_away = %+v", msg)
	}
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("a draining gateway admitted a new session")
	}
	if status, _, _ := rtErrorBody(t, resp); status != 503 {
		t.Fatalf("new session during drain: %d", status)
	}
	time.Sleep(1500 * time.Millisecond) // well past the notice: the call goes on
	if err := c.Write(context.Background(), websocket.MessageText, []byte("still here")); err != nil {
		t.Fatal(err)
	}
	for {
		if _, data := readFrame(t, c); string(data) == "still here" {
			break
		}
	}
}

func TestRealtimeAdapterModelErrorIsRecorded(t *testing.T) {
	f := newRTFixture(t, nil)
	f.adapter.closeWith = &websocket.CloseError{Code: websocket.StatusInternalError, Reason: realtime.ReasonModelError}
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c)
	code, reason := readClose(t, c, 5*time.Second)
	if code != websocket.StatusInternalError || reason != realtime.ReasonModelError {
		t.Fatalf("close %d %q", code, reason)
	}
	if r := f.waitRelease(t); r != realtime.ReasonModelError {
		t.Fatalf("release %q", r)
	}
}

// The gateway never parses or injects a frame (ADR-056, ADR-151 §9): arbitrary bytes that are
// not JSON, binary frames and frames shaped like control events arrive byte for byte, in order,
// and nothing else arrives.
func TestRealtimeRelayIsPayloadBlind(t *testing.T) {
	f := newRTFixture(t, nil)
	f.adapter.firstFrame = []byte{0xff, 0x00, '{', 'n', 'o', 't', ' ', 'j', 's', 'o', 'n'}
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	kind, first := readFrame(t, c)
	if kind != websocket.MessageText || !bytes.Equal(first, f.adapter.firstFrame) {
		t.Fatalf("first frame %v %q", kind, first)
	}
	frames := []struct {
		kind websocket.MessageType
		data []byte
	}{
		{websocket.MessageText, []byte(`{"type":"session.update","session":{"model":"other"}}`)},
		{websocket.MessageText, []byte(`{"type":"semafore.session.going_away"}`)},
		{websocket.MessageBinary, bytes.Repeat([]byte{0, 1, 2}, 50_000)},
		{websocket.MessageText, []byte(`}{`)},
	}
	for _, frame := range frames {
		if err := c.Write(context.Background(), frame.kind, frame.data); err != nil {
			t.Fatal(err)
		}
		kind, data := readFrame(t, c)
		if kind != frame.kind || !bytes.Equal(data, frame.data) {
			t.Fatalf("frame changed: %v %q", kind, data[:min(len(data), 64)])
		}
	}
}

func TestRealtimeCallsExchangesSDPInOneRequest(t *testing.T) {
	f := newRTFixture(t, nil)
	f.authority.endpoint = f.backend + "/signaling"
	grant := rtGrant(6)
	f.creds.grants[grant] = realtime.GrantTerms{PayerOrgID: rtPayer, OwnerOrgID: rtSemafore, App: rtCatalogApp, ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17", Purpose: realtime.PurposeAPI}
	offer := "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\n"
	request, _ := http.NewRequest(http.MethodPost, f.server.URL+"/v1/realtime/calls?model=qwen/qwen3-omni", strings.NewReader(offer))
	request.Header.Set("Authorization", "Bearer "+grant)
	request.Header.Set("Content-Type", "application/sdp")
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("Content-Type") != "application/sdp" || string(answer) != string(f.adapter.answer) {
		t.Fatalf("%d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), answer)
	}
	session := resp.Header.Get("X-Semaphore-Session-ID")
	if resp.Header.Get("Location") != "/v1/realtime/calls/"+session {
		t.Fatalf("location %q", resp.Header.Get("Location"))
	}
	claims, _ := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if claims.Transport != realtime.TransportWebRTC || claims.SessionID != session {
		t.Fatalf("claims = %+v", claims)
	}
	rtWaitFor(t, func() bool { b, _, _ := f.billing.Session(session); return !b.IsZero() })
	// The signaling socket stays open after the answer: the session is live until it ends.
	select {
	case reason := <-f.authority.ended:
		t.Fatalf("session ended at once: %s", reason)
	case <-time.After(300 * time.Millisecond):
	}
	if n := f.realtime.UrgentDrain(rtCatalogApp, ""); n != 1 {
		t.Fatalf("live calls = %d", n)
	}
}

func TestRealtimeCallsRefusals(t *testing.T) {
	f := newRTFixture(t, nil)
	post := func(contentType, auth, body string) (int, string) {
		request, _ := http.NewRequest(http.MethodPost, f.server.URL+"/v1/realtime/calls?model=qwen/qwen3-omni", strings.NewReader(body))
		if auth != "" {
			request.Header.Set("Authorization", "Bearer "+auth)
		}
		request.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		status, code, _ := rtErrorBody(t, resp)
		return status, code
	}
	if s, c := post("application/json", rtGrant(7), "v=0"); s != 400 || c != "invalid_value" {
		t.Fatalf("json body: %d %s", s, c)
	}
	if s, c := post("application/sdp", rtKey, "v=0"); s != 401 || c != "invalid_grant" {
		t.Fatalf("api key: %d %s", s, c)
	}
	if s, c := post("application/sdp", rtGrant(7), strings.Repeat("a", maxSDPBytes+1)); s != 400 || c != "invalid_value" {
		t.Fatalf("large offer: %d %s", s, c)
	}
	if s, c := post("application/sdp", rtGrant(8), "v=0"); s != 401 || c != "invalid_grant" {
		t.Fatalf("unknown grant: %d %s", s, c)
	}
}

func TestRealtimeUnknownRoutesAndClientSecretsAreOff(t *testing.T) {
	f := newRTFixture(t, nil)
	for _, path := range []string{"/v1/realtime/client_secrets", "/v1/realtime/" + strings.Repeat("a", 32), "/v1/realtime/calls/x"} {
		resp, err := http.Post(f.server.URL+path, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if status, code, _ := rtErrorBody(t, resp); status != 404 || code != "not_found" {
			t.Fatalf("%s: %d %s", path, status, code)
		}
	}
	if !IsRealtimePath("/v1/realtime") || !IsRealtimePath("/v1/realtime/calls") || IsRealtimePath("/v1/realtimex") || IsRealtimePath("/v1/legacy-realtime/x") {
		t.Fatal("IsRealtimePath")
	}
}

func TestRealtimeErrorShape(t *testing.T) {
	w := &recordingWriter{header: http.Header{}}
	writeRealtimeError(w, fmt.Errorf("wrapped: %w", realtime.ErrModelNotFound))
	var body map[string]map[string]any
	if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	e := body["error"]
	if w.status != 404 || e["type"] != "invalid_request_error" || e["code"] != "model_not_found" || e["param"] != "model" || e["message"] == "" {
		t.Fatalf("%d %v", w.status, e)
	}
	w = &recordingWriter{header: http.Header{}}
	writeRealtimeError(w, fmt.Errorf("pq: connection refused at 10.0.0.1"))
	if w.status != 503 || strings.Contains(w.body.String(), "10.0.0.1") {
		t.Fatalf("internal error leaked: %d %s", w.status, w.body.String())
	}
}

type recordingWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *recordingWriter) Header() http.Header         { return w.header }
func (w *recordingWriter) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *recordingWriter) WriteHeader(status int)      { w.status = status }
