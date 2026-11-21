package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWorkerDrainAndReplaceClient(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("worker action used %s or the wrong credential", r.Method)
		}
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"ok":true,"data":{}}`)
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	for _, verb := range []string{"drain", "replace"} {
		if err := runClient("app", []string{verb, "--org", "org_fixture", "--name", "echo", "--worker", "alloc_1", "--output", "json"}); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
	}
	if len(paths) != 2 || paths[0] != "/v1/orgs/org_fixture/workers/alloc_1/drain?app=echo" ||
		paths[1] != "/v1/orgs/org_fixture/workers/alloc_1/replace?app=echo" {
		t.Fatalf("paths %v", paths)
	}
	if err := runClient("app", []string{"status", "--org", "org_fixture", "--name", "echo", "--worker", "alloc_1"}); err == nil {
		t.Fatal("--worker was accepted for app status")
	}
	if err := runClient("app", []string{"drain", "--org", "org_fixture", "--name", "echo"}); err == nil {
		t.Fatal("drain without --worker was accepted")
	}
}

func TestDeployFollowRequiresAnOrganization(t *testing.T) {
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:1")
	t.Setenv("SEMA_API_KEY", "fixture-key")
	spec := t.TempDir() + "/app.json"
	if err := os.WriteFile(spec, []byte(`{"name":"echo"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runClient("app", []string{"deploy", "--spec", spec, "--follow"}); err == nil ||
		!strings.Contains(err.Error(), "requires --org") {
		t.Fatalf("deploy --follow without --org: %v", err)
	}
	if err := runClient("app", []string{"status", "--org", "org_fixture", "--name", "echo", "--follow"}); err == nil {
		t.Fatal("--follow was accepted for app status")
	}
}
