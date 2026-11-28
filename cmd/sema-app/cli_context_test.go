package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain keeps every test away from the developer's real CLI context file.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sema-app-config-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("SEMA_CONFIG_DIR", dir)
	_ = os.Unsetenv("SEMA_ORG")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestCLIContextRoundTripPerProfile(t *testing.T) {
	store := cliContextStore{dir: t.TempDir()}
	empty, err := store.load("")
	if err != nil || empty != (cliContext{}) {
		t.Fatalf("missing context = %+v, %v; want zero, nil", empty, err)
	}
	want := cliContext{Origin: "https://api.example.test", Org: "org_one"}
	if err := store.save("", want); err != nil {
		t.Fatal(err)
	}
	if err := store.save("staging", cliContext{Origin: "https://staging.example.test", Org: "org_two"}); err != nil {
		t.Fatal(err)
	}
	got, err := store.load("")
	if err != nil || got != want {
		t.Fatalf("default profile = %+v, %v; want %+v", got, err, want)
	}
	other, err := store.load("staging")
	if err != nil || other.Org != "org_two" {
		t.Fatalf("staging profile = %+v, %v", other, err)
	}
	info, err := os.Stat(store.path(""))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("context mode = %v, want 0600", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(store.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("save left a temporary file: %s", e.Name())
		}
	}
}

func TestCLIContextRefusesCorruptFileWithGuidance(t *testing.T) {
	store := cliContextStore{dir: t.TempDir()}
	if err := os.WriteFile(store.path(""), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := store.load("")
	if err == nil || !strings.Contains(err.Error(), store.path("")) {
		t.Fatalf("err = %v, want a refusal naming the file", err)
	}
}

func TestResolveAPIBasePrecedence(t *testing.T) {
	remembered := cliContext{Origin: "https://remembered.example.test"}
	for _, tc := range []struct {
		env, baked string
		saved      cliContext
		want       string
	}{
		{"https://env.example.test/", "https://baked.example.test", remembered, "https://env.example.test"},
		{"", "https://baked.example.test", remembered, "https://remembered.example.test"},
		{"", "https://baked.example.test", cliContext{}, "https://baked.example.test"},
		{"", "", cliContext{}, ""},
	} {
		if got := resolveAPIBase(tc.env, tc.saved, tc.baked); got != tc.want {
			t.Errorf("resolveAPIBase(%q, %+v, %q) = %q, want %q", tc.env, tc.saved, tc.baked, got, tc.want)
		}
	}
}

func TestDefaultOrgPrecedence(t *testing.T) {
	saved := cliContext{Origin: "https://api.example.test", Org: "org_saved"}
	for _, tc := range []struct {
		flag, env, base, want string
	}{
		{"org_flag", "org_env", "https://api.example.test", "org_flag"},
		{"", "org_env", "https://api.example.test", "org_env"},
		{"", "", "https://api.example.test", "org_saved"},
		{"", "", "https://other.example.test", ""}, // remembered for another origin only
		{"", "", "http://127.0.0.1:8080", ""},
	} {
		if got := defaultOrg(tc.flag, tc.env, tc.base, saved); got != tc.want {
			t.Errorf("defaultOrg(%q, %q, %q) = %q, want %q", tc.flag, tc.env, tc.base, got, tc.want)
		}
	}
}

func TestProjectAppFromWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	if _, found, err := projectApp(dir); found || err != nil {
		t.Fatalf("empty dir: found=%v err=%v", found, err)
	}
	spec := filepath.Join(dir, projectSpecFile)
	if err := os.WriteFile(spec, []byte(`{"name":"my-app","image":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	project, found, err := projectApp(dir)
	if err != nil || !found || project.name != "my-app" || project.path != spec {
		t.Fatalf("project = %+v found=%v err=%v", project, found, err)
	}
	if err := os.WriteFile(spec, []byte(`{"image":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := projectApp(dir); err == nil || !strings.Contains(err.Error(), "name") {
		t.Fatalf("err = %v, want a missing-name refusal", err)
	}
}

func TestApplyAppDefaults(t *testing.T) {
	project := projectSpec{path: "/work/app.json", name: "my-app"}
	for _, tc := range []struct {
		verb               string
		spec, name         string
		wantSpec, wantName string
	}{
		{"deploy", "", "", "/work/app.json", ""},
		{"deploy", "other.json", "", "other.json", ""},
		{"status", "", "", "", "my-app"},
		{"logs", "", "", "", "my-app"},
		{"status", "", "named", "", "named"},
		{"list", "", "", "", ""},
		{"usage", "", "", "", ""}, // org-wide usage stays the default
	} {
		spec, name := tc.spec, tc.name
		applyAppDefaults(tc.verb, &spec, &name, project, true)
		if spec != tc.wantSpec || name != tc.wantName {
			t.Errorf("%s: spec=%q name=%q, want %q %q", tc.verb, spec, name, tc.wantSpec, tc.wantName)
		}
	}
	spec, name := "", ""
	applyAppDefaults("status", &spec, &name, projectSpec{}, false)
	if spec != "" || name != "" {
		t.Fatal("defaults applied without a project")
	}
}

func orgListServer(t *testing.T, orgs string) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/orgs" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":` + orgs + `,"error":null}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestChooseLoginOrg(t *testing.T) {
	one := `[{"id":"org_a","name":"Acme","role":"owner","state":"active"},{"id":"org_old","name":"Old","role":"owner","state":"archived"}]`
	two := `[{"id":"org_a","name":"Acme","role":"owner","state":"active"},{"id":"org_b","name":"Beta","role":"viewer","state":"active"}]`
	for _, tc := range []struct {
		name, orgs, requested, previous, want, wantOut string
		wantErr                                        bool
	}{
		{"single active org is chosen", one, "", "", "org_a", "Using organization Acme (org_a)", false},
		{"previous choice is kept", two, "", "org_b", "org_b", "Using organization Beta (org_b)", false},
		{"several orgs need a choice", two, "", "", "", "sema-app org use", false},
		{"no orgs need one created", `[]`, "", "", "", "sema-app org create --name", false},
		{"requested org is used", two, "org_b", "org_a", "org_b", "Using organization Beta", false},
		{"unknown requested org is refused", two, "org_x", "", "", "", true},
		{"archived requested org is refused", one, "org_old", "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := orgListServer(t, tc.orgs)
			var out bytes.Buffer
			got, err := chooseLoginOrg(context.Background(), server.Client(), server.URL, "tok", tc.requested, tc.previous, &out)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("org = %q, want %q", got, tc.want)
			}
			if !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("output %q does not contain %q", out.String(), tc.wantOut)
			}
		})
	}
}

func TestCLIContextFileIsNotSecret(t *testing.T) {
	store := cliContextStore{dir: t.TempDir()}
	if err := store.save("", cliContext{Origin: "https://api.example.test", Org: "org_a"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.path(""))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		if key != "origin" && key != "org" {
			t.Fatalf("context file holds unexpected field %q", key)
		}
	}
}

// TestFlaglessAppCommandsUseProjectAndRememberedOrg drives the real command path: inside a
// project directory with a remembered organization, `app status` and `app deploy` need no flags.
func TestFlaglessAppCommandsUseProjectAndRememberedOrg(t *testing.T) {
	var seen []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		_, _ = w.Write([]byte(`{"ok":true,"data":{},"error":null}`))
	}))
	defer api.Close()
	project := t.TempDir()
	spec := `{"name":"my-app","image":"example.test/app@sha256:` + strings.Repeat("a", 64) + `"}`
	if err := os.WriteFile(filepath.Join(project, projectSpecFile), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Setenv("SEMA_API_URL", "")
	t.Setenv("SEMA_API_KEY", "svc_local_test")
	store := cliContextStore{dir: t.TempDir()}
	t.Setenv("SEMA_CONFIG_DIR", store.dir)
	if err := store.save("", cliContext{Origin: api.URL, Org: "org_remembered"}); err != nil {
		t.Fatal(err)
	}
	if err := runClient("app", []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if err := runClient("app", []string{"deploy"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /v1/orgs/org_remembered/apps/my-app?view=runtime",
		"PUT /v1/orgs/org_remembered/apps/my-app",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
	// An explicit flag still wins over the project and the remembered organization.
	seen = nil
	if err := runClient("app", []string{"status", "--org", "org_flag", "--name", "other"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "GET /v1/orgs/org_flag/apps/other?view=runtime" {
		t.Fatalf("explicit flags: %v", seen)
	}
}
