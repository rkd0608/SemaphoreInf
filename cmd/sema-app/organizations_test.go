package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if err := runClient("deployment", []string{"rollback", "--org", "org_fixture", "--app", "echo",
		"--revision", revision, "--idempotency-key", "restore-001"}); err != nil {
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
