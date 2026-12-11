package appapi

import (
	"context"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type supplyReadFake struct {
	Store
	calls int
}

func (f *supplyReadFake) ReadProviderSupply(context.Context) ([]appdir.ProviderSupplyDiagnostic, error) {
	f.calls++
	return []appdir.ProviderSupplyDiagnostic{{Controller: "controller", Reason: "stale"}}, nil
}
func TestProviderSupplyOperatorRouteDoesNotExposeInfrastructureToTenants(t *testing.T) {
	f := &supplyReadFake{}
	admin := strings.Repeat("a", 32)
	s, err := New(f, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	call := func(query, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/operator/provider-supply"+query, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, key := range []string{"", "org-user-key", strings.Repeat("b", 32)} {
		if w := call("", key); w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatal("tenant read reached directory")
	}
	if w := call("?token=secret", admin); w.Code != http.StatusBadRequest {
		t.Fatal(w.Code)
	}
	w := call("", admin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"reason":"stale"`) || strings.Contains(w.Body.String(), admin) || f.calls != 1 {
		t.Fatalf("read %d %s", w.Code, w.Body.String())
	}
}
