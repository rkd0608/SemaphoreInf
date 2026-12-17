package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

func withGrants(cfg *RealtimeConfig) { cfg.Grants = cfg.Credentials.(*rtCredentials) }

type rtSecretResult struct {
	status  int
	header  http.Header
	body    clientSecretResponse
	code    string
	param   string
	rawBody string
}

func (f *rtFixture) post(t *testing.T, path, key, body string) rtSecretResult {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	out := rtSecretResult{status: resp.StatusCode, header: resp.Header, rawBody: string(data)}
	if resp.StatusCode == http.StatusCreated {
		if err := json.Unmarshal(data, &out.body); err != nil {
			t.Fatalf("body %s: %v", data, err)
		}
		return out
	}
	var e struct {
		Error struct {
			Code  string  `json:"code"`
			Param *string `json:"param"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	out.code = e.Error.Code
	if e.Error.Param != nil {
		out.param = *e.Error.Param
	}
	return out
}

func (f *rtFixture) mint(t *testing.T, key, body string) rtSecretResult {
	t.Helper()
	return f.post(t, "/v1/realtime/client_secrets", key, body)
}

func TestRealtimeClientSecretMintsAndConnects(t *testing.T) {
	f := newRTFixture(t, withGrants)
	got := f.mint(t, rtKey, `{
		"expires_after": {"anchor": "created_at", "seconds": 120},
		"session": {"type": "realtime", "model": "qwen/qwen3-omni", "instructions": "be brief", "tools": [{"name": "lookup"}]},
		"x_semafore": {"max_session_seconds": 600, "max_spend_micros": 500000, "end_user_id": "user-1", "locked": ["instructions"]}
	}`)
	if got.status != http.StatusCreated {
		t.Fatalf("status %d: %s", got.status, got.rawBody)
	}
	if got.header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(got.body.Value, "sg_") {
		t.Fatalf("header %v value %q", got.header, got.body.Value)
	}
	if left := time.Until(time.Unix(got.body.ExpiresAt, 0)); left < 110*time.Second || left > 121*time.Second {
		t.Fatalf("expires in %v", left)
	}
	x := got.body.XSemafore
	wantLocked := "model,max_session_seconds,max_spend_micros,instructions,tools,tool_choice"
	if x.ResolvedModel != "qwen/qwen3-omni@2026-12-17" || x.MaxSessionSeconds != 600 || x.MaxSpendMicros != 500000 ||
		x.EndUserID != "user-1" || strings.Join(x.Locked, ",") != wantLocked || x.ICEServers != nil {
		t.Fatalf("x_semafore = %+v", x)
	}
	if string(got.body.Session["model"]) != `"qwen/qwen3-omni"` {
		t.Fatalf("session echoed as %v", got.body.Session)
	}

	browser := http.Header{"Origin": {"http://app.test"}}
	c := f.mustDial(t, "", browser, "realtime", "openai-insecure-api-key."+got.body.Value)
	readFrame(t, c)
	claims, err := realtime.DecodeClaims(f.adapter.lastHeader(t).Get(realtime.ClaimsHeader))
	if err != nil {
		t.Fatal(err)
	}
	if claims.ResolvedModel != "qwen/qwen3-omni@2026-12-17" || claims.EndUserID != "user-1" ||
		string(claims.Preset) != `{"instructions":"be brief","tools":[{"name":"lookup"}]}` ||
		strings.Join(claims.Locked, ",") != wantLocked || claims.Limits.MaxSessionSeconds != 600 {
		t.Fatalf("claims = %+v preset %s", claims, claims.Preset)
	}
}

func TestRealtimeClientSecretRefusals(t *testing.T) {
	f := newRTFixture(t, withGrants)
	const model = `"session": {"model": "qwen/qwen3-omni"}`
	cases := []struct {
		name, key, body string
		status          int
		code, param     string
	}{
		{"no key", "", `{` + model + `}`, 401, "invalid_api_key", ""},
		{"unknown key", "sk_nope", `{` + model + `}`, 401, "invalid_api_key", ""},
		{"a grant cannot mint", rtGrant(7), `{` + model + `}`, 401, "invalid_api_key", ""},
		{"unknown top-level field", rtKey, `{` + model + `, "client_secret": {}}`, 400, "unsupported_parameter", "client_secret"},
		{"unknown x_semafore field", rtKey, `{` + model + `, "x_semafore": {"budget": 1}}`, 400, "unsupported_parameter", "budget"},
		{"connect too short", rtKey, `{"expires_after": {"seconds": 5}, ` + model + `}`, 400, "invalid_value", "expires_after.seconds"},
		{"connect too long", rtKey, `{"expires_after": {"seconds": 601}, ` + model + `}`, 400, "invalid_value", "expires_after.seconds"},
		{"other anchor", rtKey, `{"expires_after": {"anchor": "now", "seconds": 60}, ` + model + `}`, 400, "invalid_value", "expires_after.anchor"},
		{"no model", rtKey, `{"session": {"instructions": "x"}}`, 400, "invalid_model", "session.model"},
		{"bad type", rtKey, `{"session": {"type": "transcription", "model": "qwen/qwen3-omni"}}`, 400, "invalid_value", "session.type"},
		{"another org's app", rtKey, `{"session": {"model": "` + rtOtherApp + `"}}`, 404, "model_not_found", "session.model"},
		{"not realtime", rtKey, `{"session": {"model": "plain-app"}}`, 409, "model_not_realtime", "session.model"},
		{"session too long", rtKey, `{` + model + `, "x_semafore": {"max_session_seconds": 3601}}`, 400, "invalid_value", "x_semafore.max_session_seconds"},
		{"spend under a minute", rtKey, `{` + model + `, "x_semafore": {"max_spend_micros": 59999}}`, 400, "invalid_value", "x_semafore.max_spend_micros"},
		{"spend cap on an app", rtKey, `{"session": {"model": "` + rtOwnApp + `"}, "x_semafore": {"max_spend_micros": 100000}}`, 400, "unsupported_parameter", "x_semafore.max_spend_micros"},
		{"end user control char", rtKey, `{` + model + `, "x_semafore": {"end_user_id": "a\nb"}}`, 400, "invalid_value", "x_semafore.end_user_id"},
		{"end user too long", rtKey, `{` + model + `, "x_semafore": {"end_user_id": "` + strings.Repeat("u", 129) + `"}}`, 400, "invalid_value", "x_semafore.end_user_id"},
		{"lock not allowed", rtKey, `{` + model + `, "x_semafore": {"locked": ["temperature"]}}`, 400, "invalid_value", "x_semafore.locked"},
		{"preset too large", rtKey, `{"session": {"model": "qwen/qwen3-omni", "instructions": "` + strings.Repeat("x", 12<<10) + `"}}`, 400, "invalid_value", "session"},
		{"bound key, other model", rtBoundKey, `{` + model + `}`, 404, "model_not_found", "session.model"},
		{"not json", rtKey, `{`, 400, "invalid_value", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := f.mint(t, tc.key, tc.body)
			if got.status != tc.status || got.code != tc.code || got.param != tc.param {
				t.Fatalf("got %d %s param %q, want %d %s param %q: %s", got.status, got.code, got.param, tc.status, tc.code, tc.param, got.rawBody)
			}
		})
	}
	if n := len(f.creds.grants); n != 0 {
		t.Fatalf("%d grants minted by refused requests", n)
	}
}

func TestRealtimeClientSecretDefaultsAndBoundKey(t *testing.T) {
	f := newRTFixture(t, withGrants)
	got := f.mint(t, rtBoundKey, `{"session": {"model": "`+rtOwnApp+`"}}`)
	if got.status != http.StatusCreated {
		t.Fatalf("status %d: %s", got.status, got.rawBody)
	}
	x := got.body.XSemafore
	if x.MaxSessionSeconds != 3600 || x.MaxSpendMicros != 0 || strings.Join(x.Locked, ",") != "model,max_session_seconds,max_spend_micros" {
		t.Fatalf("x_semafore = %+v", x)
	}
	if left := time.Until(time.Unix(got.body.ExpiresAt, 0)); left < 50*time.Second || left > 61*time.Second {
		t.Fatalf("default connect window %v", left)
	}
	terms := f.creds.grants[got.body.Value]
	if terms.Revision != "" || terms.App != rtOwnApp || terms.OwnerOrgID != rtPayer || string(terms.Preset) != `{}` {
		t.Fatalf("terms = %+v", terms)
	}
}

func TestRealtimeClientSecretRevoke(t *testing.T) {
	f := newRTFixture(t, withGrants)
	got := f.mint(t, rtKey, `{"session": {"model": "qwen/qwen3-omni"}}`)
	if got.status != http.StatusCreated {
		t.Fatalf("mint %d", got.status)
	}
	body := `{"value": "` + got.body.Value + `"}`
	if r := f.post(t, "/v1/realtime/client_secrets/revoke", rtStrictKey, body); r.status != http.StatusNoContent {
		t.Fatalf("another key: %d", r.status)
	}
	if _, ok := f.creds.grants[got.body.Value]; !ok {
		t.Fatal("another key revoked the grant")
	}
	if r := f.post(t, "/v1/realtime/client_secrets/revoke", rtKey, body); r.status != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", r.status, r.rawBody)
	}
	_, resp, err := f.dial(t, "", http.Header{"Origin": {"http://app.test"}}, "realtime", "openai-insecure-api-key."+got.body.Value)
	if err == nil {
		t.Fatal("a revoked grant connected")
	}
	if status, code, _ := rtErrorBody(t, resp); status != 401 || code != "invalid_grant" {
		t.Fatalf("%d %s", status, code)
	}
	for _, tc := range []struct{ key, body, code string }{
		{"sk_nope", body, "invalid_api_key"},
		{rtKey, `{"value": "x", "extra": 1}`, "unsupported_parameter"},
		{rtKey, `{}`, "invalid_value"},
	} {
		if r := f.post(t, "/v1/realtime/client_secrets/revoke", tc.key, tc.body); r.code != tc.code {
			t.Fatalf("%s: got %d %s", tc.body, r.status, r.code)
		}
	}
}

type rtICE struct{ until time.Time }

func (i *rtICE) ICEServers(_ context.Context, _ string, until time.Time) ([]appcontrol.ICEServer, error) {
	i.until = until
	return []appcontrol.ICEServer{{URLs: []string{"turn:turn.test:3478"}, Username: "u", Credential: "c"}}, nil
}

func TestRealtimeClientSecretICEAndMethod(t *testing.T) {
	ice := &rtICE{}
	f := newRTFixture(t, func(cfg *RealtimeConfig) { withGrants(cfg); cfg.ICE = ice })
	got := f.mint(t, rtKey, `{"session": {"model": "qwen/qwen3-omni"}, "x_semafore": {"max_session_seconds": 300}}`)
	if got.status != http.StatusCreated || len(got.body.XSemafore.ICEServers) != 1 {
		t.Fatalf("%d %+v", got.status, got.body.XSemafore)
	}
	if want := time.Unix(got.body.ExpiresAt, 0).Add(300 * time.Second); !ice.until.Equal(want) {
		t.Fatalf("TURN valid until %v, want %v", ice.until, want)
	}
	resp, err := http.Get(f.server.URL + "/v1/realtime/client_secrets")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/v1/realtime/client_secrets", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Authorization", "Bearer "+rtKey)
	req.Header.Set("Content-Type", "text/plain")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("text/plain: %d", resp.StatusCode)
	}
}
