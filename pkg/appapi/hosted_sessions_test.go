package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// sessionStore answers for one signed-in credential and records what was asked.
type sessionStore struct {
	hostedIdentityStore
	credential    string
	revokedID     string
	revokedOthers bool
	subject       string
	email         string
}

func (f *sessionStore) ListHostedSessions(_ context.Context, credential string) ([]appdir.HostedSessionInfo, error) {
	if credential != f.credential {
		return nil, appdir.ErrUnauthorized
	}
	return []appdir.HostedSessionInfo{{ID: "hs_0123456789abcdef01234567", Kind: appdir.SessionCLI, Current: true}}, nil
}

func (f *sessionStore) RevokeOwnHostedSession(_ context.Context, credential, id string) (bool, error) {
	if credential != f.credential {
		return false, appdir.ErrUnauthorized
	}
	if id != "hs_0123456789abcdef01234567" {
		return false, appdir.ErrNotFound
	}
	f.revokedID = id
	return true, nil
}

func (f *sessionStore) RevokeOtherHostedSessions(_ context.Context, credential string) (int, error) {
	if credential != f.credential {
		return 0, appdir.ErrUnauthorized
	}
	f.revokedOthers = true
	return 2, nil
}

func (f *sessionStore) RevokeSubjectHostedSessions(_ context.Context, subject, email string) (appdir.RevokedHostedSessions, error) {
	f.subject, f.email = subject, email
	if subject == "oid_unknown" {
		return appdir.RevokedHostedSessions{}, appdir.ErrNotFound
	}
	return appdir.RevokedHostedSessions{Subjects: []string{"oid_1"}, Revoked: 3}, nil
}

func TestHostedSessionRoutes(t *testing.T) {
	const origin, admin = "https://api.test", "operator-token-0123456789abcdef0123456789"
	s := &Server{adminToken: admin, hosted: &hostedIdentity{origin: origin, scope: "scope"}}
	cli := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	store := &sessionStore{credential: s.hosted.cliCredential(cli)}
	s.hosted.store = store
	mux := http.NewServeMux()
	s.hostedSessionRoutes(mux)
	do := func(method, path, bearer, requestOrigin string, cookie *http.Cookie, body any) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(data))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if requestOrigin != "" {
			r.Header.Set("Origin", requestOrigin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	if rec := do(http.MethodGet, appauth.SessionsPath, cli, "", nil, nil); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"current":true`)) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodGet, appauth.SessionsPath, "", "", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("list without a session: %d", rec.Code)
	}
	if rec := do(http.MethodGet, appauth.SessionsPath, "svc_not_a_session", "", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("list with a service key: %d", rec.Code)
	}
	if rec := do(http.MethodDelete, appauth.SessionsPath+"/hs_ffffffffffffffffffffffff", cli, "", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revoke unknown: %d", rec.Code)
	}
	if rec := do(http.MethodDelete, appauth.SessionsPath+"/hs_0123456789abcdef01234567", cli, "", nil, nil); rec.Code != http.StatusOK || store.revokedID == "" {
		t.Fatalf("revoke own: %d", rec.Code)
	}
	// A cookie-authenticated write must come from the API's own origin.
	cookie := &http.Cookie{Name: sessionCookie, Value: "browser-value"}
	if rec := do(http.MethodPost, appauth.SessionsPath+"/revoke-others", "", "https://evil.test", cookie, nil); rec.Code != http.StatusForbidden || store.revokedOthers {
		t.Fatalf("cross-origin revoke-others: %d", rec.Code)
	}
	if rec := do(http.MethodPost, appauth.SessionsPath+"/revoke-others", cli, "", nil, nil); rec.Code != http.StatusOK || !store.revokedOthers ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"revoked":2`)) {
		t.Fatalf("revoke-others: %d %s", rec.Code, rec.Body)
	}
	// Operator: admin token, exactly one of subject or email.
	op := appauthOperatorPath
	if rec := do(http.MethodPost, op, cli, "", nil, map[string]string{"subject": "oid_1"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("operator route with a person's token: %d", rec.Code)
	}
	for _, body := range []map[string]string{{}, {"subject": "oid_1", "email": "a@b.test"}} {
		if rec := do(http.MethodPost, op, admin, "", nil, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("operator body %v: %d", body, rec.Code)
		}
	}
	if rec := do(http.MethodPost, op, admin, "", nil, map[string]string{"email": "pilot@example.test"}); rec.Code != http.StatusOK ||
		store.email != "pilot@example.test" || !bytes.Contains(rec.Body.Bytes(), []byte(`"revoked":3`)) {
		t.Fatalf("operator by email: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodPost, op, admin, "", nil, map[string]string{"subject": "oid_unknown"}); rec.Code != http.StatusNotFound {
		t.Fatalf("operator unknown subject: %d", rec.Code)
	}
}

const appauthOperatorPath = operatorHostedSessionRevoke
