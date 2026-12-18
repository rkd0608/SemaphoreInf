package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
	"github.com/semaphoreinf/platform/pkg/realtime/realtimetest"
)

const (
	rtKey        = "sk_test_payer_key_0123456789abcdef"
	rtStrictKey  = "sk_test_strict_key_0123456789abcd"
	rtBoundKey   = "sk_test_bound_key_0123456789abcde"
	rtTestKey    = "svc_test_0123456789abcdef0123456789"
	rtFakeApp    = "fake-turn"
	rtPayer      = "org-payer"
	rtStrict     = "org-strict"
	rtSemafore   = "org-semafore"
	rtCatalogApp = "qwen3-omni-preview"
	rtOwnApp     = "own-voice"
	rtOtherApp   = "someone-elses-voice"
	rtPrice      = 60_000 // micro-USD a minute: 1000 a second
)

// rtGrant is a well-formed client secret.
func rtGrant(n int) string { return fmt.Sprintf("sg_%064x", n) }

// rtAuthority is the app authority for realtime tests: it admits by key, grant or WebRTC,
// hands out fresh session ids, and records each release once, as the directory would.
type rtAuthority struct {
	mu        sync.Mutex
	endpoint  string
	idle, max time.Duration
	next      int
	acquired  []string // tenant|app
	grants    []string // grant|app
	releases  map[string]string
	connected int
	lastWait  time.Duration // the capacity wait of the last grant admission
	fail      error
	billing   *realtimetest.Billing
	ended     chan string
}

func (a *rtAuthority) lease(app string) (appcontrol.Lease, error) {
	if a.fail != nil {
		return appcontrol.Lease{}, a.fail
	}
	a.next++
	return appcontrol.Lease{
		SessionID: fmt.Sprintf("%032x", a.next), TenantID: rtSemafore, App: app, ReplicaID: "replica-1",
		Endpoint: a.endpoint, IdleTimeout: a.idle, MaxDuration: a.max,
	}, nil
}

func (a *rtAuthority) Acquire(_ context.Context, tenant, app string) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acquired = append(a.acquired, tenant+"|"+app)
	return a.lease(app)
}

func (a *rtAuthority) AcquireGrant(ctx context.Context, grant, app string) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !realtime.GrantRedemption(ctx) {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	a.grants = append(a.grants, grant+"|"+app)
	a.lastWait, _ = appcontrol.MaxWait(ctx)
	return a.lease(app)
}

func (a *rtAuthority) CreateWebRTCSession(ctx context.Context, grant, app string) (appcontrol.WebRTCSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !realtime.GrantRedemption(ctx) {
		return appcontrol.WebRTCSession{}, appcontrol.ErrSessionGrant
	}
	a.grants = append(a.grants, grant+"|"+app)
	if a.fail != nil {
		return appcontrol.WebRTCSession{}, a.fail
	}
	return appcontrol.WebRTCSession{SessionID: "pending", AttachTicket: "at_" + strings.Repeat("1", 64)}, nil
}

func (a *rtAuthority) AttachWebRTC(_ context.Context, _, app, _ string) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lease(app)
}

func (a *rtAuthority) Connected(context.Context, appcontrol.Lease) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.connected++
	return nil
}

func (a *rtAuthority) Release(_ context.Context, lease appcontrol.Lease, reason string, _ bool) error {
	a.mu.Lock()
	if a.releases == nil {
		a.releases = map[string]string{}
	}
	if _, done := a.releases[lease.SessionID]; done {
		a.mu.Unlock()
		return fmt.Errorf("released twice: %s", lease.SessionID)
	}
	a.releases[lease.SessionID] = reason
	a.mu.Unlock()
	if a.billing != nil {
		a.billing.Ended(lease.SessionID, time.Now(), reason)
	}
	if a.ended != nil {
		a.ended <- reason
	}
	return nil
}

func (a *rtAuthority) acquiredSnapshot() ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.acquired...), append([]string(nil), a.grants...)
}

// rtCredentials is an in-memory key and grant store.
type rtCredentials struct {
	mu       sync.Mutex
	keys     map[string]string
	testKeys map[string]bool
	grants   map[string]realtime.GrantTerms
	minted   map[string]string // grant → minting key
	issued   int
}

func (c *rtCredentials) InvokeKey(_ context.Context, key string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if org, ok := c.keys[key]; ok {
		return org, c.testKeys[key], nil
	}
	return "", false, realtime.ErrInvalidAPIKey
}

func (c *rtCredentials) GrantTerms(_ context.Context, grant string) (realtime.GrantTerms, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if terms, ok := c.grants[grant]; ok {
		return terms, nil
	}
	return realtime.GrantTerms{}, realtime.ErrInvalidGrant
}

// Minter, Issue and Revoke make rtCredentials the in-memory client secret store: every
// org-wide key mints, rtBoundKey mints for rtOwnApp only.
func (c *rtCredentials) Minter(_ context.Context, key string) (realtime.Minter, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key == rtBoundKey {
		return realtime.Minter{OrgID: rtPayer, App: rtOwnApp}, nil
	}
	if org, ok := c.keys[key]; ok {
		return realtime.Minter{OrgID: org, Test: c.testKeys[key]}, nil
	}
	return realtime.Minter{}, realtime.ErrInvalidAPIKey
}

func (c *rtCredentials) Issue(ctx context.Context, key string, terms realtime.GrantTerms, connect time.Duration) (string, time.Time, error) {
	minter, err := c.Minter(ctx, key)
	if err != nil {
		return "", time.Time{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.issued++
	grant := rtGrant(1000 + c.issued)
	terms.PayerOrgID, terms.ExpiresAt = minter.OrgID, time.Now().Add(connect).Truncate(time.Second)
	c.grants[grant] = terms
	if c.minted == nil {
		c.minted = map[string]string{}
	}
	c.minted[grant] = key
	return grant, terms.ExpiresAt, nil
}

func (c *rtCredentials) Revoke(_ context.Context, key, grant string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.minted[grant] == key {
		delete(c.grants, grant)
	}
	return nil
}

// rtAdapter is a local Go stand-in for the in-container adapter (R2): it records what the
// gateway sent, opens with one opaque server frame, echoes, and records control messages.
type rtAdapter struct {
	t         *testing.T
	mu        sync.Mutex
	headers   []http.Header
	queries   []string
	controls  []realtime.ControlMessage
	tokens    []string
	silent    bool // send no first frame
	chatter   time.Duration
	closeWith *websocket.CloseError
	// refuse, when set, answers the upgrade with this status before accepting (a simulated
	// pre-upgrade 402 or 429).
	refuse     int
	firstFrame []byte
	control    chan realtime.ControlMessage
	answer     []byte
}

func newRTAdapter(t *testing.T) (*rtAdapter, *httptest.Server) {
	a := &rtAdapter{t: t, firstFrame: []byte(`{"type":"session.created"}`), control: make(chan realtime.ControlMessage, 32), answer: []byte("v=0\r\nanswer\r\n")}
	server := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(server.Close)
	return a, server
}

func (a *rtAdapter) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == realtime.ControlPath {
		var msg realtime.ControlMessage
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		a.controls = append(a.controls, msg)
		a.tokens = append(a.tokens, r.Header.Get(realtime.ControlTokenHeader))
		a.mu.Unlock()
		a.control <- msg
		w.WriteHeader(http.StatusNoContent)
		return
	}
	a.mu.Lock()
	a.headers = append(a.headers, r.Header.Clone())
	a.queries = append(a.queries, r.URL.RawQuery)
	silent, chatter, closeWith, first, answer, refuse := a.silent, a.chatter, a.closeWith, a.firstFrame, a.answer, a.refuse
	a.mu.Unlock()
	if refuse != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(refuse)
		_, _ = w.Write([]byte(`{"error":{"type":"simulated","code":"simulated_refusal","message":"simulated"}}`))
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"realtime"}})
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(1 << 20)
	ctx := context.Background()
	if r.URL.Path == "/signaling" {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		if err := c.Write(ctx, websocket.MessageText, answer); err != nil {
			return
		}
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}
	if !silent {
		if err := c.Write(ctx, websocket.MessageText, first); err != nil {
			return
		}
	}
	if closeWith != nil {
		_ = c.Close(closeWith.Code, closeWith.Reason)
		return
	}
	if chatter > 0 {
		go func() {
			for {
				time.Sleep(chatter)
				if c.Write(ctx, websocket.MessageText, []byte("chatter")) != nil {
					return
				}
			}
		}()
	}
	for {
		kind, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if c.Write(ctx, kind, data) != nil {
			return
		}
	}
}

func (a *rtAdapter) lastHeader(t *testing.T) http.Header {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.headers) == 0 {
		t.Fatal("adapter never dialed")
	}
	return a.headers[len(a.headers)-1]
}

func (a *rtAdapter) waitControl(t *testing.T, kind realtime.ControlType, reason string) realtime.ControlMessage {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case msg := <-a.control:
			if msg.Type == kind && (reason == "" || msg.Reason == reason) {
				return msg
			}
		case <-timeout:
			t.Fatalf("no %s/%s control message", kind, reason)
		}
	}
}

// rtFixture is a realtime front door over fakes of every dependency.
type rtFixture struct {
	authority *rtAuthority
	adapter   *rtAdapter
	creds     *rtCredentials
	resolver  *realtimetest.Resolver
	billing   *realtimetest.Billing
	proxy     *AppProxy
	realtime  *RealtimeProxy
	server    *httptest.Server
	backend   string
}

func newRTFixture(t *testing.T, tweak func(*RealtimeConfig)) *rtFixture {
	t.Helper()
	adapter, backend := newRTAdapter(t)
	billing := &realtimetest.Billing{Orgs: map[string]*realtimetest.Org{
		rtPayer:  {BalanceMicros: 10_000_000, Paying: true},
		rtStrict: {BalanceMicros: 10_000_000},
	}}
	authority := &rtAuthority{endpoint: backend.URL + "/v1/realtime", idle: time.Hour, max: time.Hour, billing: billing, ended: make(chan string, 16)}
	resolver := &realtimetest.Resolver{
		SemaforeOrgID: rtSemafore,
		Catalog: map[string]realtimetest.CatalogModel{
			"qwen/qwen3-omni": {Owner: "qwen", Name: "qwen3-omni", Current: "2026-12-17", App: rtCatalogApp, OwnerOrgID: rtSemafore,
				Revisions: map[string]realtimetest.Revision{
					"2026-12-17": {Licence: realtime.LicenceCommercial, PriceMicrosPerMinute: rtPrice},
					"2026-11-01": {Licence: realtime.LicenceCommercial, PriceMicrosPerMinute: rtPrice, Retired: true, Replacement: "qwen/qwen3-omni@2026-12-17"},
				}},
			"semafore/fake-turn": {Owner: "semafore", Name: "fake-turn", Current: "2026-12-17", App: rtFakeApp, OwnerOrgID: rtSemafore, TestMode: true,
				Revisions: map[string]realtimetest.Revision{"2026-12-17": {Licence: realtime.LicenceCommercial, PriceMicrosPerMinute: rtPrice}}},
			"semafore/tuned-voice": {Owner: "semafore", Name: "tuned-voice", Current: "2026-12-17", App: rtCatalogApp, OwnerOrgID: rtSemafore,
				Revisions: map[string]realtimetest.Revision{"2026-12-17": {Licence: realtime.LicenceCommercial, PriceMicrosPerMinute: rtPrice}}},
			"nvidia/personaplex": {Owner: "nvidia", Name: "personaplex", Current: "2026-12-17", App: "personaplex-preview", OwnerOrgID: rtSemafore,
				Revisions: map[string]realtimetest.Revision{"2026-12-17": {Licence: realtime.LicenceNeedsReview, PriceMicrosPerMinute: rtPrice}}},
		},
		Apps: map[string]realtimetest.App{
			rtOwnApp:     {Name: rtOwnApp, OrgID: rtPayer, AdapterVersion: "2026-12-17", MaxDurationSeconds: 3600, IdleTimeoutSeconds: 120},
			"plain-app":  {Name: "plain-app", OrgID: rtPayer, MaxDurationSeconds: 3600, IdleTimeoutSeconds: 120},
			rtOtherApp:   {Name: rtOtherApp, OrgID: "org-other", AdapterVersion: "2026-12-17", MaxDurationSeconds: 3600, IdleTimeoutSeconds: 120},
			rtCatalogApp: {Name: rtCatalogApp, OrgID: rtSemafore, AdapterVersion: "2026-12-17", MaxDurationSeconds: 3600, IdleTimeoutSeconds: 120},
			rtFakeApp:    {Name: rtFakeApp, OrgID: rtSemafore, AdapterVersion: "2026-12-17", MaxDurationSeconds: 3600, IdleTimeoutSeconds: 120},
		},
	}
	creds := &rtCredentials{keys: map[string]string{rtKey: rtPayer, rtStrictKey: rtStrict, rtTestKey: rtPayer}, testKeys: map[string]bool{rtTestKey: true}, grants: map[string]realtime.GrantTerms{}}
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority: authority, Authenticator: streamAuthenticator{}, GrantAuthority: authority, WebRTC: authority,
		AllowedOrigins: []string{"http://app.test"}, MaxMessageBytes: 1 << 20, CloseHandshakeTimeout: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := RealtimeConfig{Proxy: proxy, Credentials: creds, Resolver: resolver, Billing: billing, BillingTimeout: time.Second}
	if tweak != nil {
		tweak(&cfg)
	}
	rp, err := NewRealtimeProxy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(rp)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = proxy.Close(ctx)
		server.Close()
	})
	return &rtFixture{authority: authority, adapter: adapter, creds: creds, resolver: resolver, billing: billing, proxy: proxy, realtime: rp, server: server, backend: backend.URL}
}

func (f *rtFixture) wsURL(query string) string {
	return "ws" + strings.TrimPrefix(f.server.URL, "http") + "/v1/realtime" + query
}

func (f *rtFixture) dial(t *testing.T, query string, header http.Header, protocols ...string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, f.wsURL(query), &websocket.DialOptions{HTTPHeader: header, Subprotocols: protocols})
	if c != nil {
		c.SetReadLimit(1 << 20)
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	return c, resp, err
}

func (f *rtFixture) mustDial(t *testing.T, query string, header http.Header, protocols ...string) *websocket.Conn {
	t.Helper()
	c, resp, err := f.dial(t, query, header, protocols...)
	if err != nil {
		body := ""
		if resp != nil {
			data, _ := io.ReadAll(resp.Body)
			body = fmt.Sprintf("%d %s", resp.StatusCode, data)
		}
		t.Fatalf("dial %s: %v %s", query, err, body)
	}
	return c
}

func (f *rtFixture) waitRelease(t *testing.T) string {
	t.Helper()
	select {
	case reason := <-f.authority.ended:
		return reason
	case <-time.After(10 * time.Second):
		t.Fatal("session was not released")
	}
	return ""
}

func keyHeader(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

// rtErrorBody reads an OpenAI-shaped error body.
func rtErrorBody(t *testing.T, resp *http.Response) (int, string, map[string]any) {
	t.Helper()
	if resp == nil {
		t.Fatal("no response")
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Error map[string]any `json:"error"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("error body %q: %v", data, err)
	}
	code, _ := body.Error["code"].(string)
	return resp.StatusCode, code, body.Error
}

func readFrame(t *testing.T, c *websocket.Conn) (websocket.MessageType, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	kind, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return kind, data
}

// readClose reads until the connection closes and returns its close status and reason.
func readClose(t *testing.T, c *websocket.Conn, within time.Duration) (websocket.StatusCode, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, _, err := c.Read(ctx)
		if err == nil {
			continue
		}
		var closeErr websocket.CloseError
		if ok := asCloseError(err, &closeErr); ok {
			return closeErr.Code, closeErr.Reason
		}
		t.Fatalf("connection ended without close frame: %v", err)
	}
}

func asCloseError(err error, target *websocket.CloseError) bool {
	return errors.As(err, target)
}
