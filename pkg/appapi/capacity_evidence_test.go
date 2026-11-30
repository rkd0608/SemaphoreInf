package appapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type capacityEvidenceFake struct {
	Store
	calls int
}

func (f *capacityEvidenceFake) ReadCapacityEvidence(_ context.Context, org, app string, from, to time.Time) (appdir.CapacityEvidence, error) {
	f.calls++
	if org != "org" || app != "echo" {
		return appdir.CapacityEvidence{}, appdir.ErrNotFound
	}
	if !from.Before(to) || to.Sub(from) > 24*time.Hour {
		return appdir.CapacityEvidence{}, appdir.ErrInvalid
	}
	return appdir.CapacityEvidence{SchemaVersion: 1, Organization: org, App: app, AppID: "app-fixture", Truncated: true}, nil
}

func TestCapacityEvidenceOperatorRouteIsBoundedAndPrivate(t *testing.T) {
	f := &capacityEvidenceFake{}
	admin := strings.Repeat("a", 32)
	s, err := New(f, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	root := "/v1/operator/orgs/org/apps/echo/capacity-evidence"
	query := "?from=2026-11-30T00:00:00Z&to=2026-11-30T01:00:00Z"
	call := func(path, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, key := range []string{"", strings.Repeat("b", 32), "org-user-key"} {
		if w := call(root+query, key); w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("operator-only read: %d", w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatal("unauthorized read reached directory")
	}
	for _, bad := range []string{"", "?from=bad&to=bad", query + "&token=secret", query + "&from=2026-11-30T00:00:00Z", "?from=2026-12-02T00:00:00Z&to=2026-11-30T01:00:00Z"} {
		if w := call(root+bad, admin); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid window %q: %d", bad, w.Code)
		}
	}
	w := call(root+query, admin)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"truncated":true`) || strings.Contains(w.Body.String(), admin) {
		t.Fatalf("bounded evidence: %d %s", w.Code, w.Body.String())
	}
	if w := call(strings.Replace(root, "/org/", "/foreign/", 1)+query, admin); w.Code != http.StatusNotFound {
		t.Fatalf("foreign scope read: %d", w.Code)
	}
}
