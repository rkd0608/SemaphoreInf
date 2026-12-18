package appapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture adds members to a private schema

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

const testWebhookSecret = "whsec_model_api_test"

type modelAPIFixture struct {
	api          *Server
	dsn          string
	stall        atomic.Bool
	invalidAudio atomic.Int32
	handler      http.Handler
	org          string
	owner        string
	developer    string
	viewer       string
	failing      atomic.Bool
	refused      atomic.Int32
}

func newModelAPIFixture(t *testing.T) *modelAPIFixture {
	t.Helper()
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql",
		migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql",
		migrations+"0075_service_key_creator.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0027_app_artifact_preparation.sql", migrations+"0103_artifact_preparation_attempts.sql",
		migrations+"0104_allocation_weight_progress.sql", migrations+"0028_app_worker_enrollment.sql", migrations+"0031_allocation_intent.sql",
		migrations+"0032_allocation_children.sql", migrations+"0096_model_api_credit.sql",
		migrations+"0107_compute_billing.sql", migrations+"0113_realtime_session_billing.sql", migrations+"0114_unified_credit_floor.sql"); err != nil {
		t.Fatal(err)
	}
	f := &modelAPIFixture{dsn: dsn}
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.failing.Load() {
			http.Error(w, "engine down", http.StatusServiceUnavailable)
			return
		}
		if status := f.refused.Load(); status != 0 {
			w.Header().Set("Retry-After", "7")
			http.Error(w, "private engine detail", int(status))
			return
		}
		if invalid := f.invalidAudio.Load(); invalid != 0 {
			w.Header().Set("Content-Type", "audio/wav")
			switch invalid {
			case 1:
				w.WriteHeader(200)
			case 2:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"error":"engine failure"}`))
			case 3:
				_, _ = w.Write(make([]byte, 48))
			case 4:
				_, _ = w.Write(append(testAPISpeechWAVHeader(1000), 0, 0))
			}
			return
		}
		if f.stall.Load() {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(append(testAPISpeechWAVHeader(48000), make([]byte, 56)...))
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(append(testAPISpeechWAVHeader(48000), make([]byte, 48_000)...)) // one second at 24 kHz
	}))
	t.Cleanup(engine.Close)
	catalog, err := modelapi.ParseCatalog(strings.NewReader(fmt.Sprintf(`{"models":[
 {"id":"qwen3-tts","name":"Qwen3 TTS","category":"speech","status":"live","tagline":"t","provider":"Qwen",
  "price":{"unit":"1M characters","micros_per_unit":15000000},"sample_rate_hz":24000,"max_input_characters":100,
  "voices":[{"id":"aiden","name":"Aiden"}],"languages":["English"],"upstream":%q},
 {"id":"world","name":"World","category":"world_model","status":"coming_soon","tagline":"t","provider":"Semafore","price":null}]}`, engine.URL)))
	if err != nil {
		t.Fatal(err)
	}
	stripeAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"cs_test_a","url":"https://checkout.stripe.com/c/pay/cs_test_a"}`)
	}))
	t.Cleanup(stripeAPI.Close)
	stripe, err := modelapi.NewStripe(modelapi.StripeConfig{SecretKey: "sk_test_x", WebhookSecret: testWebhookSecret,
		APIBase: stripeAPI.URL, ConsoleOrigin: "https://console.semafore.app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableModelAPIs(ModelAPIs{Catalog: catalog, Stripe: stripe}); err != nil {
		t.Fatal(err)
	}
	f.api = api
	f.handler = api.Handler()
	identity := func(subject string) string {
		credential, _, err := store.IssueLocalIdentity(t.Context(), subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		return credential
	}
	f.owner, f.developer, f.viewer = identity("models-owner"), identity("models-developer"), identity("models-viewer")
	org, err := store.CreateOrganization(t.Context(), f.owner, "Models team")
	if err != nil {
		t.Fatal(err)
	}
	f.org = org.ID
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	if _, err := db.Exec(t.Context(), `INSERT INTO app_org_members (org_id, subject, role) VALUES ($1,'models-developer','developer'),($1,'models-viewer','viewer')`, f.org); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *modelAPIFixture) do(t *testing.T, method, path, credential string, body any, want int) envelope {
	t.Helper()
	code, data, raw := call(t, f.handler, method, path, credential, body)
	if code != want {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, code, want, raw)
	}
	return data
}

func (f *modelAPIFixture) webhook(t *testing.T, payload string, at time.Time) int {
	t.Helper()
	ts := fmt.Sprint(at.Unix())
	mac := hmac.New(sha256.New, []byte(testWebhookSecret))
	mac.Write([]byte(ts + "." + payload))
	req := httptest.NewRequest(http.MethodPost, "/v1/billing/stripe/webhook", strings.NewReader(payload))
	req.Header.Set("Stripe-Signature", "t="+ts+",v1="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec.Code
}

func (f *modelAPIFixture) speak(t *testing.T, path, credential, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+credential)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *modelAPIFixture) balance(t *testing.T) map[string]any {
	t.Helper()
	return f.do(t, http.MethodGet, "/v1/orgs/"+f.org+"/billing", f.owner, nil, http.StatusOK).Data.(map[string]any)
}

func TestPgModelAPIsCatalogAndBilling(t *testing.T) {
	f := newModelAPIFixture(t)
	root := "/v1/orgs/" + f.org
	models := f.do(t, http.MethodGet, root+"/models", f.viewer, nil, http.StatusOK).Data.([]any)
	if len(models) != 2 || strings.Contains(fmt.Sprint(models), "upstream") || strings.Contains(fmt.Sprint(models), "127.0.0.1") {
		t.Fatalf("catalog leaks or is wrong: %v", models)
	}
	f.do(t, http.MethodGet, root+"/models/qwen3-tts", f.viewer, nil, http.StatusOK)
	f.do(t, http.MethodGet, root+"/models/nope", f.viewer, nil, http.StatusNotFound)
	f.do(t, http.MethodGet, root+"/models", "", nil, http.StatusUnauthorized)
	if code, _, _ := call(t, f.handler, http.MethodGet, "/v1/models", "", nil); code != http.StatusOK {
		t.Fatalf("public catalog %d", code)
	}

	b := f.balance(t)
	if b["balance_micros"].(float64) != 0 || b["checkout_enabled"] != true || b["min_topup_micros"].(float64) != 5_000_000 || b["monthly_limit_micros"] != nil {
		t.Fatalf("billing %v", b)
	}
	checkout := f.do(t, http.MethodPost, root+"/billing/checkout", f.owner, map[string]int64{"amount_micros": 25_000_000}, http.StatusOK)
	if checkout.Data.(map[string]any)["url"] != "https://checkout.stripe.com/c/pay/cs_test_a" {
		t.Fatalf("checkout %v", checkout.Data)
	}
	f.do(t, http.MethodPost, root+"/billing/checkout", f.developer, map[string]int64{"amount_micros": 25_000_000}, http.StatusForbidden)
	f.do(t, http.MethodPost, root+"/billing/checkout", f.owner, map[string]int64{"amount_micros": 1_000_000}, http.StatusBadRequest)

	paid := fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_test_a","payment_status":"paid","amount_total":2500,"currency":"usd","metadata":{"org":%q}}}}`, f.org)
	for range 2 {
		if code := f.webhook(t, paid, time.Now()); code != http.StatusOK {
			t.Fatalf("webhook %d", code)
		}
	}
	if code := f.webhook(t, paid, time.Now().Add(-time.Hour)); code != http.StatusBadRequest {
		t.Fatalf("stale webhook %d", code)
	}
	unknown := `{"type":"checkout.session.completed","data":{"object":{"id":"cs_x","payment_status":"paid","amount_total":2500,"currency":"usd","metadata":{"org":"org_gone"}}}}`
	if code := f.webhook(t, unknown, time.Now()); code != http.StatusOK {
		t.Fatalf("unknown org webhook %d", code)
	}
	if b := f.balance(t); b["balance_micros"].(float64) != 25_000_000 {
		t.Fatalf("after duplicate webhook %v", b)
	}

	f.do(t, http.MethodPut, root+"/billing/limit", f.owner, map[string]any{"monthly_limit_micros": 10_000_000}, http.StatusOK)
	f.do(t, http.MethodPut, root+"/billing/limit", f.developer, map[string]any{"monthly_limit_micros": nil}, http.StatusForbidden)
	f.do(t, http.MethodPut, root+"/billing/limit", f.owner, map[string]any{}, http.StatusBadRequest)
	f.do(t, http.MethodPut, root+"/billing/limit", f.owner, map[string]any{"monthly_limit_micros": -5}, http.StatusBadRequest)
	cleared := f.do(t, http.MethodPut, root+"/billing/limit", f.owner, map[string]any{"monthly_limit_micros": nil}, http.StatusOK)
	if cleared.Data.(map[string]any)["monthly_limit_micros"] != nil {
		t.Fatalf("limit not cleared %v", cleared.Data)
	}
	charges := f.do(t, http.MethodGet, root+"/billing/charges", f.viewer, nil, http.StatusOK).Data.(map[string]any)["charges"].([]any)
	if len(charges) != 1 || charges[0].(map[string]any)["status"] != "credit_added" {
		t.Fatalf("charges %v", charges)
	}
}

func TestPgModelAPIsSpeechChargesOnlyDelivery(t *testing.T) {
	f := newModelAPIFixture(t)
	root := "/v1/orgs/" + f.org
	console := root + "/models/qwen3-tts/speech"

	// No credit yet: refused before the engine runs.
	if rec := f.speak(t, console, f.developer, `{"input":"hello"}`); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("no credit %d %s", rec.Code, rec.Body)
	}
	paid := fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_seed","payment_status":"paid","amount_total":500,"currency":"usd","metadata":{"org":%q}}}}`, f.org)
	if code := f.webhook(t, paid, time.Now()); code != http.StatusOK {
		t.Fatal(code)
	}

	rec := f.speak(t, console, f.developer, `{"input":"hello world"}`) // 11 chars at $15/1M = 165 micro-USD
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/wav" || rec.Body.Len() != 48_044 {
		t.Fatalf("speech %d %v %d", rec.Code, rec.Header(), rec.Body.Len())
	}
	if rec := f.speak(t, console, f.viewer, `{"input":"hello"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer %d", rec.Code)
	}
	if rec := f.speak(t, root+"/models/world/speech", f.developer, `{"input":"hello"}`); rec.Code != http.StatusConflict {
		t.Fatalf("coming soon model %d", rec.Code)
	}
	if rec := f.speak(t, console, f.developer, `{"input":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty input %d", rec.Code)
	}

	// The public API: an organization key with models:invoke names the model in the body.
	key := f.do(t, http.MethodPost, root+"/keys", f.owner, map[string]any{"name": "production", "scopes": []string{"models:invoke"}, "ttl_seconds": 3600}, http.StatusCreated).
		Data.(map[string]any)["token"].(string)
	if rec := f.speak(t, "/v1/audio/speech", key, `{"model":"qwen3-tts","input":"hi"}`); rec.Code != http.StatusOK {
		t.Fatalf("public speech %d %s", rec.Code, rec.Body)
	}
	reader := f.do(t, http.MethodPost, root+"/keys", f.owner, map[string]any{"name": "reader", "scopes": []string{"apps:read"}, "ttl_seconds": 3600}, http.StatusCreated).
		Data.(map[string]any)["token"].(string)
	if rec := f.speak(t, "/v1/audio/speech", reader, `{"model":"qwen3-tts","input":"hi"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("key without models:invoke %d", rec.Code)
	}
	if rec := f.speak(t, "/v1/audio/speech", f.owner, `{"model":"qwen3-tts","input":"hi"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("human session on the public route %d", rec.Code)
	}

	// An unavailable engine returns 503 and nothing is charged.
	f.failing.Store(true)
	if rec := f.speak(t, console, f.developer, `{"input":"hello again"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("engine down %d %s", rec.Code, rec.Body)
	}
	b := f.balance(t)
	if b["balance_micros"].(float64) != 5_000_000-165-30 || b["held_micros"].(float64) != 0 || b["month_requests"].(float64) != 2 {
		t.Fatalf("billing after requests %v", b)
	}
	charges := f.do(t, http.MethodGet, root+"/billing/charges", f.owner, nil, http.StatusOK).Data.(map[string]any)["charges"].([]any)
	first, second := charges[0].(map[string]any), charges[1].(map[string]any)
	if first["status"] != "not_charged" || first["amount_micros"].(float64) != 0 ||
		second["status"] != "charged" || second["key_name"] != "production" || second["audio_seconds"].(float64) != 1 {
		t.Fatalf("charges %v", charges)
	}

	// A limit below this month's spend plus the next request refuses it with 402.
	f.failing.Store(false)
	f.do(t, http.MethodPut, root+"/billing/limit", f.owner, map[string]any{"monthly_limit_micros": 200}, http.StatusOK)
	if rec := f.speak(t, console, f.developer, `{"input":"hello"}`); rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "monthly") {
		t.Fatalf("limit %d %s", rec.Code, rec.Body)
	}
}

func TestPgModelAPIsRefusalsReleaseCredit(t *testing.T) {
	f := newModelAPIFixture(t)
	paid := fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_refusals","payment_status":"paid","amount_total":500,"currency":"usd","metadata":{"org":%q}}}}`, f.org)
	if code := f.webhook(t, paid, time.Now()); code != http.StatusOK {
		t.Fatal(code)
	}
	root := "/v1/orgs/" + f.org
	key := f.do(t, http.MethodPost, root+"/keys", f.owner, map[string]any{"name": "application", "scopes": []string{"models:invoke"}, "ttl_seconds": 3600}, http.StatusCreated).Data.(map[string]any)["token"].(string)
	for _, tc := range []struct {
		engine, want int
		retry        string
	}{{429, 429, "7"}, {503, 503, "7"}, {422, 400, ""}, {500, 502, ""}} {
		f.refused.Store(int32(tc.engine))
		for _, route := range []struct{ path, token, body string }{
			{root + "/models/qwen3-tts/speech", f.developer, `{"input":"hello"}`},
			{"/v1/audio/speech", key, `{"model":"qwen3-tts","input":"hello"}`},
		} {
			rec := f.speak(t, route.path, route.token, route.body)
			if rec.Code != tc.want || rec.Header().Get("Retry-After") != tc.retry || !strings.Contains(rec.Body.String(), "not charged") || strings.Contains(rec.Body.String(), "private engine detail") {
				t.Fatalf("engine %d: status %d headers %v body %s", tc.engine, rec.Code, rec.Header(), rec.Body)
			}
			b := f.balance(t)
			if b["balance_micros"].(float64) != 5_000_000 || b["held_micros"].(float64) != 0 || b["month_requests"].(float64) != 0 {
				t.Fatalf("refusal changed credit: %v", b)
			}
		}
	}
	charges := f.do(t, http.MethodGet, root+"/billing/charges", f.owner, nil, http.StatusOK).Data.(map[string]any)["charges"].([]any)
	refusals := 0
	for _, raw := range charges {
		c := raw.(map[string]any)
		if c["status"] == "credit_added" {
			continue
		}
		refusals++
		if c["status"] != "not_charged" || c["amount_micros"].(float64) != 0 {
			t.Fatalf("refusal charge: %v", c)
		}
	}
	if refusals != 8 {
		t.Fatalf("refusal receipts: %d", refusals)
	}
}

// Shorten the actual test database hold while leaving the production settlement margin.
type shortSpeechHold struct {
	creditStore
	db *pgx.Conn
}

func (s shortSpeechHold) ReserveCredit(ctx context.Context, token, org string, req appdir.CreditRequest) (appdir.CreditHold, error) {
	hold, err := s.creditStore.ReserveCredit(ctx, token, org, req)
	if err != nil {
		return hold, err
	}
	err = s.db.QueryRow(ctx, `UPDATE app_org_credit_holds SET expires_at=clock_timestamp()+interval '1 minute 100 milliseconds' WHERE hold_id=$1 RETURNING expires_at`, hold.ID).Scan(&hold.ExpiresAt)
	return hold, err
}
func TestPgModelSpeechStopsBeforeHoldExpiresAndReleasesCredit(t *testing.T) {
	f := newModelAPIFixture(t)
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	if _, err := f.api.models.credit.GrantCredit(t.Context(), f.org, 1000, "test:deadline"); err != nil {
		t.Fatal(err)
	}
	f.api.models.credit = shortSpeechHold{f.api.models.credit, db}
	f.stall.Store(true)
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/orgs/"+f.org+"/models/qwen3-tts/speech", strings.NewReader(`{"input":"hello"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+f.owner)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, req)
	if response.Code != 200 || response.Body.Len() == 0 {
		t.Fatalf("no partial stream: %d", response.Code)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("delivery outlived shortened credit deadline")
	}
	account, err := f.api.models.credit.CreditAccount(t.Context(), f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if account.HeldMicros != 0 || account.BalanceMicros != 1000 || account.MonthSpentMicros != 0 {
		t.Fatalf("canceled stream accounting: %+v", account)
	}
	entries, err := f.api.models.credit.CreditEntries(t.Context(), f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Status != "not_charged" {
		t.Fatalf("settlement: %+v", entries)
	}
}

func testAPISpeechWAVHeader(bytes uint32) []byte {
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], bytes+36)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:20], 16)
	binary.LittleEndian.PutUint16(h[20:22], 1)
	binary.LittleEndian.PutUint16(h[22:24], 1)
	binary.LittleEndian.PutUint32(h[24:28], 24000)
	binary.LittleEndian.PutUint32(h[28:32], 48000)
	binary.LittleEndian.PutUint16(h[32:34], 2)
	binary.LittleEndian.PutUint16(h[34:36], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], bytes)
	return h
}

func TestPgModelAPIsDoNotChargeInvalid200Audio(t *testing.T) {
	f := newModelAPIFixture(t)
	if _, err := f.api.models.credit.GrantCredit(t.Context(), f.org, 1000, "test:invalid-audio"); err != nil {
		t.Fatal(err)
	}
	for invalid := 1; invalid <= 4; invalid++ {
		f.invalidAudio.Store(int32(invalid))
		f.speak(t, "/v1/orgs/"+f.org+"/models/qwen3-tts/speech", f.owner, `{"input":"hello"}`)
		account, err := f.api.models.credit.CreditAccount(t.Context(), f.owner, f.org)
		if err != nil {
			t.Fatal(err)
		}
		if account.BalanceMicros != 1000 || account.HeldMicros != 0 || account.MonthSpentMicros != 0 {
			t.Fatalf("invalid audio %d was charged: %+v", invalid, account)
		}
	}
	entries, err := f.api.models.credit.CreditEntries(t.Context(), f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 {
		t.Fatalf("settlement entries %d", len(entries))
	}
	for _, entry := range entries {
		if entry.Kind == "charge" && entry.Status != "not_charged" {
			t.Fatalf("invalid audio charge: %+v", entry)
		}
	}
}
