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

func TestCatalogIntakeDecideAndProposalsCallTheOperatorAPI(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(bytes.TrimSpace(body)))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"id": "lp_1", "state": "confirmed"}})
	}))
	defer srv.Close()
	t.Setenv("SEMA_API_URL", srv.URL)
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "operator-token")
	var out bytes.Buffer
	if err := runCatalogIntake([]string{"decide", "--proposal", "lp_1", "--confirm", "--reviewer", "rakshit", "--reason", "GitHub Apache-2.0"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := runCatalogIntake([]string{"decide", "--proposal", "lp_1", "--confirm", "--reject", "--reviewer", "r", "--reason", "x"}, io.Discard); err == nil {
		t.Fatal("confirm and reject together accepted")
	}
	if err := runCatalogIntake([]string{"proposals", "--release", "rel_1"}, &out); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || !strings.HasPrefix(seen[0], "POST /v1/operator/catalog/licence-proposals/lp_1/decision Bearer operator-token") ||
		!strings.Contains(seen[0], `"confirm":true`) || !strings.HasPrefix(seen[1], "GET /v1/operator/catalog/releases/rel_1/licence-proposals") {
		t.Fatalf("requests = %q", seen)
	}
	if !strings.Contains(out.String(), "confirmed") {
		t.Fatalf("output = %s", out.String())
	}
}
