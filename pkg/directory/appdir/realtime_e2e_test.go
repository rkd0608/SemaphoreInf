package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Plan 39 integration: the /v1/realtime front door wired to the directory's own resolver
// (R4-catalog), session billing (R4-billing) and grants, as cmd/sema-app's realtimeServices
// wires them, against the real PostgreSQL. The container is a Go fake speaking the adapter
// contract (claims header, first frame, control path).

const (
	rtE2EModel     = "qwen/qwen3-omni"
	rtE2EApp       = "catalog-qwen-omni-20261217"
	rtE2EFakeApp   = "catalog-semafore-fake-turn-20261217"
	rtE2EColdModel = "qwen/qwen3-cold"
	rtE2EColdApp   = "catalog-qwen-cold-20261217"
	rtE2ERevision  = "2026-12-17"
)

type rtE2EAdapter struct {
	mu     sync.Mutex
	claims []realtime.Claims
	first  []time.Time // just before each session's first frame was written
}

func (a *rtE2EAdapter) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == realtime.ControlPath {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claims, err := realtime.DecodeClaims(r.Header.Get(realtime.ClaimsHeader))
	if err != nil {
		http.Error(w, "claims", http.StatusBadRequest)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"realtime"}})
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	ctx := context.Background()
	a.mu.Lock()
	a.claims = append(a.claims, claims)
	a.first = append(a.first, time.Now())
	a.mu.Unlock()
	if c.Write(ctx, websocket.MessageText, []byte(`{"type":"session.created"}`)) != nil {
		return
	}
	for {
		kind, data, err := c.Read(ctx)
		if err != nil || c.Write(ctx, kind, data) != nil {
			return
		}
	}
}

// last returns the claims of the most recent session.
func (a *rtE2EAdapter) last(t *testing.T) realtime.Claims {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.claims) == 0 {
		t.Fatal("the container saw no session")
	}
	return a.claims[len(a.claims)-1]
}

// session returns the claims and first-frame time of the session with this id.
func (a *rtE2EAdapter) session(t *testing.T, id string) (realtime.Claims, time.Time) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, c := range a.claims {
		if c.SessionID == id {
			return c, a.first[i]
		}
	}
	t.Fatalf("the container never saw session %s", id)
	return realtime.Claims{}, time.Time{}
}

type rtE2EFixture struct {
	*catalogFixture
	adapter *rtE2EAdapter
	server  *httptest.Server
	n       int
}

func newRTE2EFixture(t *testing.T) *rtE2EFixture {
	t.Helper()
	f := newCatalogFixture(t)
	ctx := t.Context()
	m := catalogMigrations
	if err := f.Migrate(ctx, m+"0017_app_session_grants.sql", m+"0108_realtime_grants.sql", m+"0023_app_session_duration_policy.sql",
		m+"0113_realtime_session_billing.sql", m+"0114_unified_credit_floor.sql"); err != nil {
		t.Fatal(err)
	}
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, rtE2EModel, rtE2ERevision, "apache-2.0", rtE2EApp, true)
	f.servingModel(t, rtE2EColdModel, rtE2ERevision, "apache-2.0", rtE2EColdApp, false)
	f.exec(t, `UPDATE catalog_models SET start_on_request_period=to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM') WHERE model_id=$1`, rtE2EColdModel)
	adapter := &rtE2EAdapter{}
	container := httptest.NewServer(http.HandlerFunc(adapter.serve))
	t.Cleanup(container.Close)
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(container.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := f.Join(ctx, KindAgent, "rt-e2e-agent", "localhost", 10*time.Minute) // outlives the 60 s strict session
	if err != nil {
		t.Fatal(err)
	}
	// Catalog apps are organization apps of the catalog org, deployed with full specs (the
	// gateway reads them at admission). The cold model gets no replica.
	f.deployCatalogAppSpec(t, rtE2EFakeApp, `{}`)
	for _, app := range []string{rtE2EApp, rtE2EColdApp, rtE2EFakeApp} {
		raw := rtE2ESpec(t, app)
		spec, err := ParseLocalOrgSpec(app, raw)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.DeployOrgApp(ctx, f.owner, f.org, app, raw, digest, nil); err != nil {
			t.Fatalf("deploy %s: %v", app, err)
		}
		if app == rtE2EColdApp {
			continue
		}
		dir := LocalRolloutDirectory{Store: f.Store, App: app}
		_, replica, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "replica-" + app, Host: host, Port: port})
		if err != nil || !ok {
			t.Fatalf("claim %s: %t %v", app, ok, err)
		}
		if err := dir.Transition(ctx, agent, replica.ID, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE app_replicas SET capacity=8 WHERE replica_id=$1`, replica.ID)
	}
	if _, err := f.SeedCatalogTestModels(ctx, CatalogOperator); err != nil {
		t.Fatal(err)
	}

	authority, err := NewGateway(ctx, GatewayConfig{Store: f.Store, ID: "rt-e2e-gw", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	// The gateway renews its directory membership as a running gateway does; a session that
	// outlives the TTL is otherwise released by a fenced member.
	run, stopRun := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); _ = authority.Run(run) }()
	t.Cleanup(func() { stopRun(); <-ran })
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	// The same pieces cmd/sema-app's realtimeServices and newRealtimeFrontDoor put together.
	resolver := CatalogResolver{Store: f.Store}
	creds := RealtimeCredentials{Store: f.Store}
	front, err := gateway.NewRealtimeProxy(gateway.RealtimeConfig{
		Proxy: proxy, Credentials: creds, Grants: creds, Resolver: resolver, Billing: f.RealtimeBilling(),
		TestBilling: f.TestModeBilling(), Starts: resolver, Readiness: creds,
		AccrualInterval: time.Second, Logger: slog.New(slog.NewTextHandler(rtE2ELog{t}, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(front)
	t.Cleanup(server.Close)
	return &rtE2EFixture{catalogFixture: f, adapter: adapter, server: server}
}

// rtE2ESpec is a realtime catalog app's spec: the echo example as a pinned-image adapter.
func rtE2ESpec(t *testing.T, app string) []byte {
	t.Helper()
	spec, _ := echoSpecAs(t, "websocket", nil)
	spec.Name, spec.Image, spec.Path = app, pinnedFake, "/v1/realtime"
	spec.SessionsPerReplica, spec.Recycle = 8, "reuse"
	spec.Session.IdleTimeoutS, spec.Session.MaxDurationS, spec.Session.RealtimeAdapter = 120, 3600, "2026-12-17"
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// payer creates an organization with a human owner. Paying credit is a Stripe top-up; free
// credit leaves the organization strict.
func (f *rtE2EFixture) payer(t *testing.T, credit int64, paying bool) (org, human string) {
	t.Helper()
	ctx := t.Context()
	f.n++
	subject := "rt-e2e-" + strconv.Itoa(f.n) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	human, _, err := f.IssueLocalIdentity(ctx, subject, subject+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.CreateOrganization(ctx, human, subject)
	if err != nil {
		t.Fatal(err)
	}
	ref := "test:" + subject
	if paying {
		ref = "stripe:test_" + subject
	}
	if _, err := f.GrantCredit(ctx, o.ID, credit, ref); err != nil {
		t.Fatal(err)
	}
	return o.ID, human
}

func (f *rtE2EFixture) key(t *testing.T, human, org, scope string) string {
	t.Helper()
	k, err := f.IssueOrgServiceKey(t.Context(), human, org, scope, []string{scope}, 600)
	if err != nil {
		t.Fatal(err)
	}
	return k.Token
}

func (f *rtE2EFixture) dial(t *testing.T, model, bearer string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/v1/realtime?model=" + model
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + bearer}}})
	if c != nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	return c, resp, err
}

// open dials, reads the container's first frame and sends a first client event.
func (f *rtE2EFixture) open(t *testing.T, model, bearer string) (*websocket.Conn, *http.Response) {
	t.Helper()
	c, resp, err := f.dial(t, model, bearer)
	if err != nil {
		code, body := rtE2EError(resp)
		t.Fatalf("dial %s: %v (%d %s)", model, err, code, body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, data, err := c.Read(ctx); err != nil || !strings.Contains(string(data), "session.created") {
		t.Fatalf("first frame %q %v", data, err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"input_audio_buffer.append","audio":""}`)); err != nil {
		t.Fatal(err)
	}
	return c, resp
}

func rtE2EError(resp *http.Response) (int, string) {
	if resp == nil {
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &body)
	return resp.StatusCode, body.Error.Code
}

// sessionOf is the payer's one billed session.
func (f *rtE2EFixture) sessionOf(t *testing.T, payer string) string {
	t.Helper()
	var id string
	f.waitFor(t, "the payer's session", func() bool {
		return f.pool.QueryRow(t.Context(), `SELECT session_id FROM app_session_billing WHERE payer_org_id=$1`, payer).Scan(&id) == nil
	})
	return id
}

func (f *rtE2EFixture) waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPgRealtimeE2ECatalogSessionIsBilled(t *testing.T) {
	f := newRTE2EFixture(t)
	ctx := t.Context()
	payer, human := f.payer(t, 10_000_000, true)
	c, _ := f.open(t, rtE2EModel, f.key(t, human, payer, OrgInvokeModels))
	id := f.sessionOf(t, payer)
	claims, first := f.adapter.session(t, id)
	if claims.ResolvedModel != rtE2EModel+"@"+rtE2ERevision || claims.Purpose != realtime.PurposeAPI {
		t.Fatalf("claims %+v", claims)
	}
	// At least one accrual tick lands on the ledger while the session is live.
	f.waitFor(t, "an accrual", func() bool {
		var seconds int64
		return f.pool.QueryRow(ctx, `SELECT charged_seconds FROM app_session_billing WHERE session_id=$1`, id).Scan(&seconds) == nil && seconds >= 1
	})
	time.Sleep(1100 * time.Millisecond)
	if err := c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	f.waitSettled(t, id)
	var (
		billableFrom                 time.Time
		owner, model, rev, regime    string
		charged, chargedSecs, ledger int64
		entries                      int
	)
	if err := f.pool.QueryRow(ctx, `
SELECT b.billable_from, b.owner_org_id, b.model, b.revision, b.regime, b.charged_micros, b.charged_seconds,
       COALESCE((SELECT sum(amount_micros) FROM app_org_credit_entries WHERE kind='session' AND session_id=b.session_id),0),
       (SELECT count(*) FROM app_org_credit_entries WHERE kind='session' AND session_id=b.session_id)
FROM app_session_billing b WHERE b.session_id=$1`, id).
		Scan(&billableFrom, &owner, &model, &rev, &regime, &charged, &chargedSecs, &ledger, &entries); err != nil {
		t.Fatal(err)
	}
	// billable_from is the gateway's receipt of the container's first frame.
	// (Generous upper bound: under load the relay and the ledger write can lag the write.)
	if billableFrom.Before(first.Add(-time.Millisecond)) || billableFrom.After(first.Add(5*time.Second)) {
		t.Fatalf("billable_from %v, first frame written %v", billableFrom, first)
	}
	if owner != f.org || model != rtE2EModel || rev != rtE2ERevision || regime != "paying" {
		t.Fatalf("billing row owner=%s model=%s rev=%s regime=%s", owner, model, rev, regime)
	}
	if chargedSecs < 2 || charged <= 0 || entries == 0 || ledger != charged {
		t.Fatalf("charged %d µ$ for %d s in %d entries summing %d", charged, chargedSecs, entries, ledger)
	}
}

// A strict (free-credit) organization with exactly the 60 s minimum is cut off at zero.
func TestPgRealtimeE2EStrictOrgIsCutAtZero(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a 60 s session")
	}
	f := newRTE2EFixture(t)
	ctx := t.Context()
	res, err := CatalogResolver{Store: f.Store}.Resolve(ctx, realtime.ModelRef{Kind: realtime.RefCatalog, Raw: rtE2EModel}, realtime.Caller{OrgID: "org_x", Purpose: realtime.PurposeAPI})
	if err != nil {
		t.Fatal(err)
	}
	payer, human := f.payer(t, res.PriceMicrosPerMinute, false) // one minute
	c, _ := f.open(t, rtE2EModel, f.key(t, human, payer, OrgInvokeModels))
	id := f.sessionOf(t, payer)
	closed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				closed <- err
				return
			}
		}
	}()
	var err2 error
	select {
	case err2 = <-closed:
	case <-time.After(90 * time.Second):
		t.Fatal("the strict session was never cut")
	}
	var ce websocket.CloseError
	if !errors.As(err2, &ce) || ce.Reason != realtime.ReasonInsufficientCredit {
		t.Fatalf("closed with %v, want %s", err2, realtime.ReasonInsufficientCredit)
	}
	f.waitSettled(t, id)
	var regime, reason string
	var charged, balance int64
	if err := f.pool.QueryRow(ctx, `
SELECT b.regime, b.charged_micros, COALESCE(s.end_reason,''), a.balance_micros
FROM app_session_billing b JOIN app_sessions s USING (session_id) JOIN app_org_credit_accounts a ON a.org_id=b.payer_org_id
WHERE b.session_id=$1`, id).Scan(&regime, &charged, &reason, &balance); err != nil {
		t.Fatal(err)
	}
	if regime != "strict" || charged != res.PriceMicrosPerMinute || balance != 0 || reason != realtime.ReasonInsufficientCredit {
		t.Fatalf("regime %s charged %d balance %d end %q", regime, charged, balance, reason)
	}
}

func TestPgRealtimeE2ETestKey(t *testing.T) {
	f := newRTE2EFixture(t)
	ctx := t.Context()
	payer, human := f.payer(t, 1_000_000, true)
	key := f.key(t, human, payer, OrgRealtimeTest)
	c, resp := f.open(t, "semafore/fake-turn", key)
	if mode := resp.Header.Get(realtime.KeyModeHeader); mode != "test" {
		t.Fatalf("key mode %q", mode)
	}
	time.Sleep(1500 * time.Millisecond)
	claims := f.adapter.last(t)
	if !strings.HasPrefix(claims.ResolvedModel, "semafore/fake-turn@") {
		t.Fatalf("test session claims %+v", claims)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	// Checked once the directory has released the session, so a late settlement would show.
	f.waitFor(t, "the test session's release", func() bool {
		var state string
		return f.pool.QueryRow(ctx, `SELECT state FROM app_sessions WHERE session_id=$1`, claims.SessionID).Scan(&state) == nil && state == "ended"
	})
	var balance int64
	var entries int
	if err := f.pool.QueryRow(ctx, `
SELECT a.balance_micros, (SELECT count(*) FROM app_org_credit_entries e WHERE e.org_id=a.org_id AND e.kind='session')
FROM app_org_credit_accounts a WHERE a.org_id=$1`, payer).Scan(&balance, &entries); err != nil {
		t.Fatal(err)
	}
	if balance != 1_000_000 || entries != 0 {
		t.Fatalf("a test session touched the real ledger: balance %d, %d session entries", balance, entries)
	}
	_, resp, err := f.dial(t, rtE2EModel, key)
	if code, body := rtE2EError(resp); err == nil || code != http.StatusForbidden || body != "test_key_model" {
		t.Fatalf("test key on a live model: %v %d %s", err, code, body)
	}
}

func TestPgRealtimeE2EPlaygroundSecret(t *testing.T) {
	f := newRTE2EFixture(t)
	ctx := t.Context()
	payer, human := f.payer(t, 10_000_000, true)
	secret := func() string {
		t.Helper()
		grant, err := f.IssuePlaygroundGrant(ctx, human, payer, func(ctx context.Context) (RealtimeGrantRequest, error) {
			res, err := CatalogResolver{Store: f.Store}.Resolve(ctx, realtime.ModelRef{Kind: realtime.RefCatalog, Raw: rtE2EModel},
				realtime.Caller{OrgID: payer, Purpose: realtime.PurposePlayground})
			if err != nil {
				return RealtimeGrantRequest{}, err
			}
			return RealtimeGrantRequest{OwnerOrgID: res.OwnerOrgID, App: res.App, ModelRef: rtE2EModel, Revision: res.Revision,
				Preset: json.RawMessage(`{}`), Locked: realtime.AlwaysLocked}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return grant.Token
	}
	f.open(t, rtE2EModel, secret())
	id := f.sessionOf(t, payer)
	claims, _ := f.adapter.session(t, id)
	if claims.Purpose != realtime.PurposePlayground || claims.Limits.MaxSessionSeconds != realtime.PlaygroundMaxSessionSeconds ||
		claims.Limits.IdleTimeoutSeconds != realtime.PlaygroundIdleTimeoutSeconds {
		t.Fatalf("playground claims %+v", claims)
	}
	// One live playground session per user.
	_, resp, err := f.dial(t, rtE2EModel, secret())
	if code, body := rtE2EError(resp); err == nil || code != http.StatusTooManyRequests {
		t.Fatalf("second playground session: %v %d %s", err, code, body)
	}
}

func TestPgRealtimeE2EColdModelStartsOnce(t *testing.T) {
	f := newRTE2EFixture(t)
	ctx := t.Context()
	payer, human := f.payer(t, 10_000_000, true)
	key := f.key(t, human, payer, OrgInvokeModels)
	const callers = 5
	var wg sync.WaitGroup
	codes := make([]int, callers)
	errs := make([]string, callers)
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, resp, err := f.dial(t, rtE2EColdModel, key)
			if err == nil {
				codes[i] = http.StatusSwitchingProtocols
				return
			}
			codes[i], errs[i] = rtE2EError(resp)
		}()
	}
	wg.Wait()
	var started, total int
	if err := f.pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE admitted AND NOT joined), count(*) FROM catalog_start_requests WHERE model_id=$1`, rtE2EColdModel).
		Scan(&started, &total); err != nil {
		t.Fatal(err)
	}
	// No replica comes up in this test, so every caller is refused while the one start runs.
	for i, code := range codes {
		if code != http.StatusServiceUnavailable && code != http.StatusTooManyRequests {
			t.Errorf("caller %d answered %d %s", i, code, errs[i])
		}
	}
	if started != 1 || total != callers {
		t.Fatalf("%d starts of %d requests (answers %v)", started, total, codes)
	}
}

// rtE2ELog sends the gateway's log to the test log.
type rtE2ELog struct{ t *testing.T }

func (l rtE2ELog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

// waitSettled waits for the session's settlement and shows both rows if it never comes.
func (f *rtE2EFixture) waitSettled(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var settled bool
		if f.pool.QueryRow(t.Context(), `SELECT settled_at IS NOT NULL FROM app_session_billing WHERE session_id=$1`, id).Scan(&settled) == nil && settled {
			return
		}
		if time.Now().After(deadline) {
			var billing, session string
			_ = f.pool.QueryRow(t.Context(), `SELECT row_to_json(b)::text FROM app_session_billing b WHERE session_id=$1`, id).Scan(&billing)
			_ = f.pool.QueryRow(t.Context(), `SELECT row_to_json(s)::text FROM app_sessions s WHERE session_id=$1`, id).Scan(&session)
			t.Fatalf("session %s never settled:\nbilling %s\nsession %s", id, billing, session)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
