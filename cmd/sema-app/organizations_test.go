package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestOrganizationMembershipClient(t *testing.T) {
	for _, tc := range []struct {
		args           []string
		method, suffix string
		body           map[string]string
	}{
		{[]string{"rename", "--name", "Renamed team"}, http.MethodPatch, "", map[string]string{"name": "Renamed team"}},
		{[]string{"member-role", "--subject", "member", "--role", "developer"}, http.MethodPut, "/members/member/role", map[string]string{"role": "developer"}},
		{[]string{"member-remove", "--subject", "member"}, http.MethodDelete, "/members/member", nil},
		{[]string{"transfer-ownership", "--subject", "member"}, http.MethodPost, "/ownership-transfer", map[string]string{"subject": "member"}},
		{[]string{"archive"}, http.MethodPost, "/archive", nil},
		{[]string{"archive-status"}, http.MethodGet, "/archive", nil},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != "/v1/orgs/org_fixture"+tc.suffix || r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("organization command used the wrong method, path or credential")
				}
				if tc.body != nil {
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !maps.Equal(body, tc.body) {
						t.Errorf("body %v, want %v: %v", body, tc.body, err)
					}
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			t.Setenv("SEMA_API_URL", server.URL)
			t.Setenv("SEMA_API_KEY", "fixture-key")
			if err := runClient("org", append(tc.args, "--org", "org_fixture")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSessionGrantClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxDuration int `json:"max_duration_s"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/orgs/org_fixture/apps/echo/session-grants" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || body.MaxDuration != 17 {
			t.Error("session grant request used the wrong method, path, credential, or duration")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"data":{"token":"fixture-grant"}}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	if err := runClient("session", []string{"grant", "--org", "org_fixture", "--app", "echo", "--max-duration-s", "17"}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionEndClient(t *testing.T) {
	id := strings.Repeat("a", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/orgs/org_fixture/apps/echo/sessions/"+id+"/end" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" || r.ContentLength != 0 {
			t.Error("session end used the wrong route, method, credential or body")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"ok":true,"data":{"phase":"ending"}}`)
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	args := []string{"end", "--org", "org_fixture", "--app", "echo", "--session"}
	if err := runClient("session", append(args, "invalid")); err == nil {
		t.Fatal("accepted a malformed session ID")
	}
	if err := runClient("session", append(args, id, "--output", "json")); err != nil {
		t.Fatal(err)
	}
}

func TestSessionEndClientWaitsForSettlement(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 2 {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"phase":"ending"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"data":{"phase":"ended"}}`)
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	args := []string{"end", "--org", "org_fixture", "--app", "echo", "--session", strings.Repeat("a", 32), "--output", "json", "--wait"}
	if err := runClient("session", append(args, "100ms")); cliExitCode(err) != 5 {
		t.Fatalf("expected wait timeout, got %v", err)
	}
	calls.Store(0)
	if err := runClient("session", append(args, "4s")); err != nil || calls.Load() != 2 {
		t.Fatalf("expected two requests and settlement, got %d requests and %v", calls.Load(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForSessionEndPoll(ctx); cliExitCode(err) != 130 {
		t.Fatalf("expected canceled wait, got %v", err)
	}
}

func TestOrganizationAutomationKeepsHTTPErrorsOutOfResults(t *testing.T) {
	const private = "fixture-secret-response"
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
	}))
	defer target.Close()
	for _, status := range []struct{ http, exit int }{
		{http.StatusTemporaryRedirect, 1},
		{http.StatusUnauthorized, 3},
		{http.StatusForbidden, 3},
		{http.StatusTooManyRequests, 4},
		{http.StatusServiceUnavailable, 1},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target.URL+"/"+private)
			w.WriteHeader(status.http)
			_, _ = io.WriteString(w, private)
		}))
		client, err := localOrganizationHTTPClient(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		data, err := requestCLIAPI(ctx, client, http.MethodGet, server.URL, "fixture-key", nil, "", true)
		cancel()
		server.Close()
		if err == nil || cliExitCode(err) != status.exit || data != nil || strings.Contains(err.Error(), private) || redirected.Load() {
			t.Fatalf("unexpected automation result for HTTP %d", status.http)
		}
	}
}

func TestDeploymentRollbackClient(t *testing.T) {
	revision := "rev_" + strings.Repeat("1", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/orgs/org_fixture/apps/echo/revisions/"+revision+"/rollback" ||
			r.Header.Get("Idempotency-Key") != "restore-001" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("rollback request used the wrong method, path or headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true,"data":{"id":"dep_fixture","state":"staged"}}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	if err := runClient("deployment", []string{
		"rollback", "--org", "org_fixture", "--app", "echo",
		"--revision", revision, "--idempotency-key", "restore-001",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOrganizationDeploymentsSendExactImageProof(t *testing.T) {
	dir := t.TempDir()
	spec := filepath.Join(dir, "spec.json")
	proof := filepath.Join(dir, "image-proof.json")
	if err := os.WriteFile(spec, []byte(`{"name":"echo","artifacts":{"mount_path":"/semaphore/artifacts"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proof, []byte(`{"root":"cm9vdA==","config":"Y29uZmln"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Spec       json.RawMessage   `json:"spec"`
			ImageProof map[string]string `json:"image_proof"`
		}
		initial := r.Method == http.MethodPut && r.URL.Path == "/v1/orgs/org_fixture/apps/echo"
		staged := r.Method == http.MethodPost && r.URL.Path == "/v1/orgs/org_fixture/apps/echo/deployments" && r.Header.Get("Idempotency-Key") == "stage-001"
		if (!initial && !staged) ||
			json.NewDecoder(r.Body).Decode(&body) != nil || !strings.Contains(string(body.Spec), "artifacts") ||
			!maps.Equal(body.ImageProof, map[string]string{"root": "cm9vdA==", "config": "Y29uZmln"}) {
			t.Error("deployment command omitted the spec or image proof")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	if err := runClient("app", []string{"deploy", "--org", "org_fixture", "--spec", spec, "--image-proof", proof}); err != nil {
		t.Fatal(err)
	}
	if err := runClient("deployment", []string{"stage", "--org", "org_fixture", "--spec", spec, "--image-proof", proof, "--idempotency-key", "stage-001"}); err != nil {
		t.Fatal(err)
	}
}

func TestAppTrafficClient(t *testing.T) {
	for _, action := range []string{"pause", "resume", "suspend"} {
		t.Run(action, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/orgs/org_fixture/apps/echo/"+action ||
					r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("traffic command used the wrong method, path or credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			t.Setenv("SEMA_API_URL", server.URL)
			t.Setenv("SEMA_API_KEY", "fixture-key")
			if err := runClient("app", []string{action, "--org", "org_fixture", "--name", "echo"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOrganizationOperationsClient(t *testing.T) {
	for _, tc := range []struct {
		args []string
		uri  string
	}{
		{[]string{"list", "--after", "echo"}, "/apps?after=echo"},
		{[]string{"status", "--name", "echo"}, "/apps/echo?view=runtime"},
		{[]string{"logs", "--name", "echo"}, "/apps/echo/logs"},
		{[]string{"usage", "--name", "echo"}, "/usage?app=echo"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/orgs/org_fixture"+tc.uri ||
					r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("operations command used the wrong method, path or credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			t.Setenv("SEMA_API_URL", server.URL)
			t.Setenv("SEMA_API_KEY", "fixture-key")
			if err := runClient("app", append(tc.args, "--org", "org_fixture")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOrganizationAppOutputSettingRemoved(t *testing.T) {
	for _, args := range [][]string{
		{"output", "--name", "echo", "--org", "org_fixture"},
		{"logs", "--name", "echo", "--org", "org_fixture", "--retention-hours", "1"},
	} {
		if err := runClient("app", args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

// `app diagnostics` reads the app's platform events and failures, as JSON or plain text.
func TestOrganizationAppDiagnosticsClient(t *testing.T) {
	for _, tc := range []struct {
		args []string
		uri  string
	}{
		{[]string{"diagnostics", "--name", "echo"}, "/v1/orgs/org_fixture/apps/echo/diagnostics"},
		{[]string{"diagnostics", "--name", "echo", "--text"}, "/v1/orgs/org_fixture/apps/echo/diagnostics?format=text"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.RequestURI() != tc.uri || r.Header.Get("Authorization") != "Bearer fixture-key" {
				t.Errorf("%v: %s %s", tc.args, r.Method, r.URL.RequestURI())
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("app echo\n"))
		}))
		t.Setenv("SEMA_API_URL", server.URL)
		t.Setenv("SEMA_API_KEY", "fixture-key")
		if err := runClient("app", append(tc.args, "--org", "org_fixture")); err != nil {
			t.Fatal(err)
		}
		server.Close()
	}
	for _, args := range [][]string{
		{"diagnostics", "--name", "echo"},                            // needs --org
		{"diagnostics", "--org", "org_fixture"},                      // needs --name
		{"logs", "--name", "echo", "--org", "org_fixture", "--text"}, // only for diagnostics
	} {
		if err := runClient("app", args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

// `app usage` with a window reads the settled export (OPS-01), as JSON or CSV; without one it
// keeps the paged usage view.
func TestOrganizationUsageExportClient(t *testing.T) {
	from, to := "2026-11-01T00:00:00Z", "2026-11-02T00:00:00Z"
	window := "from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
	for _, tc := range []struct {
		args []string
		uri  string
	}{
		{[]string{"usage", "--from", from, "--to", to}, "/v1/orgs/org_fixture/usage/report?from=" + url.QueryEscape(from) + "&page=1&to=" + url.QueryEscape(to)},
		{[]string{"usage", "--from", from, "--to", to, "--csv"}, "/v1/orgs/org_fixture/usage/report.csv?" + window},
		{[]string{"usage", "--from", from, "--to", to, "--name", "echo"}, "/v1/orgs/org_fixture/usage/report?app=echo&from=" + url.QueryEscape(from) + "&page=1&to=" + url.QueryEscape(to)},
		{[]string{"usage"}, "/v1/orgs/org_fixture/usage"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.RequestURI() != tc.uri {
				t.Errorf("%v: %s %s", tc.args, r.Method, r.URL.RequestURI())
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"data":{"sessions":[],"unconnected":[]}}`))
		}))
		t.Setenv("SEMA_API_URL", server.URL)
		t.Setenv("SEMA_API_KEY", "fixture-key")
		if err := runClient("app", append(tc.args, "--org", "org_fixture")); err != nil {
			t.Fatal(err)
		}
		server.Close()
	}
	for _, args := range [][]string{
		{"usage", "--from", from, "--to", to},                                         // the export is per organization
		{"usage", "--org", "org_fixture", "--from", from},                             // needs both ends
		{"usage", "--org", "org_fixture", "--csv"},                                    // CSV needs a window
		{"usage", "--org", "org_fixture", "--from", "2026-11-01", "--to", to},         // RFC 3339 UTC only
		{"usage", "--org", "org_fixture", "--from", from, "--to", to, "--after", "x"}, // no cursor on a window
		{"logs", "--org", "org_fixture", "--name", "echo", "--from", from, "--to", to},
	} {
		if err := runClient("app", args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

// `deployment stage` binds the bundle the spec's manifest pins (uploaded or imported) without
// --artifact, and refuses an --artifact that names another bundle.
func TestDeploymentStageResolvesThePinnedArtifact(t *testing.T) {
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{
		Path: "model.safetensors", Size: 4, SHA256: "sha256:" + strings.Repeat("a", 64),
	}}}
	want, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	spec := filepath.Join(dir, "spec.json")
	raw, _ := json.Marshal(map[string]any{"name": "echo", "artifacts": manifest})
	if err := os.WriteFile(spec, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ArtifactID string `json:"artifact_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body.ArtifactID)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true,"data":{"id":"dep_fixture","state":"staged"}}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	stage := func(extra ...string) error {
		return runClient("deployment", append([]string{"stage", "--org", "org_fixture", "--spec", spec, "--idempotency-key", "stage-002"}, extra...))
	}
	if err := stage(); err != nil {
		t.Fatal(err)
	}
	if err := stage("--artifact", want); err != nil {
		t.Fatal(err)
	}
	if err := stage("--artifact", strings.Repeat("b", 64)); cliExitCode(err) != 2 || !strings.Contains(err.Error(), "drop --artifact") {
		t.Fatalf("a different --artifact: %v", err)
	}
	if len(sent) != 2 || sent[0] != want || sent[1] != want {
		t.Fatalf("artifact IDs sent = %v, want %s twice and no third request", sent, want)
	}
}
