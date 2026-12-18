package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestCatalogIntakeNeedsTheOperatorEnvironment(t *testing.T) {
	t.Setenv("SEMA_API_URL", "")
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "")
	for _, args := range [][]string{nil, {"nonsense"}, {"run"}, {"decide", "--proposal", "lp_x"}} {
		if err := runCatalogIntake(args, io.Discard); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestCatalogIntakeRunNeedsSomethingToWatch(t *testing.T) {
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:1")
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "operator-token")
	err := runCatalogIntake([]string{"run"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--repo") {
		t.Fatalf("err = %v", err)
	}
	if err := runCatalogIntake([]string{"run", "--filter", "bogus"}, io.Discard); err == nil {
		t.Fatal("bad filter accepted")
	}
	if err := runCatalogIntake([]string{"run", "--repo", "a/b", "--draft-dir", t.TempDir()}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "--adapter-commit") {
		t.Fatalf("draft without adapter commit: %v", err)
	}
}

func TestCatalogIntakeDecideAndProposalsCallR4sLicenceRoutes(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" approval="+
			r.Header.Get("X-Sema-Licence-Approval")+" "+string(bytes.TrimSpace(body)))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"id": 7, "status": "decided"}})
	}))
	defer srv.Close()
	t.Setenv("SEMA_API_URL", srv.URL)
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "operator-token")
	t.Setenv("SEMA_LICENCE_APPROVAL_TOKEN", "")
	var out bytes.Buffer
	if err := runCatalogIntake([]string{"decide", "--proposal", "7", "--confirm", "--reviewer", "rakshit", "--reason", "GitHub Apache-2.0"}, &out); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_LICENCE_APPROVAL_TOKEN", "user-held-approval-token-0123456789abcdef")
	if err := runCatalogIntake([]string{"decide", "--proposal", "7", "--reject", "--reviewer", "rakshit", "--reason", "stale"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{
		{"decide", "--proposal", "7", "--confirm", "--reject", "--reviewer", "r", "--reason", "x"},
		{"decide", "--proposal", "lp_1", "--confirm", "--reviewer", "r", "--reason", "x"},
	} {
		if err := runCatalogIntake(bad, io.Discard); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	if err := runCatalogIntake([]string{"proposals"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := runCatalogIntake([]string{"proposals", "--release", "rel_1"}, &out); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 4 ||
		!strings.HasPrefix(seen[0], "POST /v1/operator/catalog/licence-proposals/7/confirm Bearer operator-token approval= ") ||
		!strings.Contains(seen[0], `"decided_by":"rakshit"`) ||
		!strings.HasPrefix(seen[1], "POST /v1/operator/catalog/licence-proposals/7/reject Bearer operator-token approval=user-held-approval-token") ||
		!strings.HasPrefix(seen[2], "GET /v1/operator/catalog/licence-proposals ") ||
		!strings.HasPrefix(seen[3], "GET /v1/operator/catalog/releases/rel_1/licence-records ") {
		t.Fatalf("requests = %q", seen)
	}
	if !strings.Contains(out.String(), "decided") {
		t.Fatalf("output = %s", out.String())
	}
}
