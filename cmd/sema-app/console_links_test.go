package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestConsoleLinkNamesOnePagePerCommand(t *testing.T) {
	const base = "https://app.example.test"
	cases := []struct {
		command, verb, org, app, reply, want string
	}{
		{"app", "deploy", "org_1", "echo", "", base + "/org_1/apps/echo/deployments"},
		{"deployment", "stage", "org_1", "echo", "", base + "/org_1/apps/echo/deployments"},
		{"deployment", "rollback", "org_1", "echo", "", base + "/org_1/apps/echo/deployments"},
		{"app", "status", "org_1", "echo", "", base + "/org_1/apps/echo"},
		{"app", "suspend", "org_1", "echo", "", base + "/org_1/apps/echo"},
		{"session", "grant", "org_1", "echo", "", base + "/org_1/apps/echo"},
		{"session", "end", "org_1", "echo", "", base + "/org_1/apps/echo"},
		{"app", "list", "org_1", "", "", base + "/org_1/apps"},
		{"app", "logs", "org_1", "echo", "", base + "/org_1/apps/echo/logs"},
		{"app", "diagnostics", "org_1", "echo", "", base + "/org_1/apps/echo/diagnostics"},
		{"app", "output", "org_1", "echo", "", base + "/org_1/apps/echo/settings"},
		{"app", "usage", "org_1", "", "", base + "/org_1/usage"},
		{"org", "create", "", "", `{"ok":true,"data":{"id":"org_a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1","name":"x"}}`, base + "/org_a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"},
		{"org", "list", "", "", "", base + "/"},
		{"org", "members", "org_1", "", "", base + "/org_1/team"},
		{"invite", "create", "org_1", "", "", base + "/org_1/team"},
		{"invite", "redeem", "org_1", "", "", base + "/org_1"},
		{"org", "archive", "org_1", "", "", base + "/org_1/settings"},
		{"org", "audit", "org_1", "", "", base + "/org_1/audit"},
		{"org-key", "create", "org_1", "", "", base + "/org_1/keys"},
		// No console page: secrets, legacy tenant commands, an org create reply without an ID.
		{"org-secret", "create", "org_1", "echo", "", ""},
		{"tenant", "create", "", "", "", ""},
		{"app", "status", "", "echo", "", ""},
		{"org", "create", "", "", `{"ok":true,"data":{}}`, ""},
		{"org", "create", "", "", `{"ok":true,"data":{"id":"../evil"}}`, ""},
		// Names are escaped into one path segment.
		{"app", "status", "org_1", "a/b c", "", base + "/org_1/apps/a%2Fb%20c"},
	}
	for _, c := range cases {
		if got := consoleLink(base, c.command, c.verb, c.org, c.app, []byte(c.reply)); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.command, c.verb, got, c.want)
		}
	}
	if consoleLink("", "app", "list", "org_1", "", nil) != "" || consoleLink("not a url", "app", "list", "org_1", "", nil) != "" {
		t.Error("a link without a valid origin")
	}
	if got := consoleLink("https://app.example.test/", "app", "list", "org_1", "", nil); got != base+"/org_1/apps" {
		t.Errorf("trailing slash: %q", got)
	}
}

func TestConsoleLinkGoesToStderrOrIntoTheJSONReply(t *testing.T) {
	reply := []byte(`{"ok":true,"data":{"app":"echo"}}`)
	link := "https://api.example.test/org_1/apps/echo"
	var stderr bytes.Buffer
	if out := withConsoleLink(reply, link, false, &stderr); !bytes.Equal(out, reply) || stderr.String() != "View in the console: "+link+"\n" {
		t.Fatalf("text mode: %s / %q", out, stderr.String())
	}
	stderr.Reset()
	out := withConsoleLink(reply, link, true, &stderr)
	var parsed map[string]any
	if json.Unmarshal(out, &parsed) != nil || parsed["console_url"] != link || parsed["data"].(map[string]any)["app"] != "echo" || stderr.Len() != 0 {
		t.Fatalf("json mode: %s / %q", out, stderr.String())
	}
	// No link, or a reply that is not a JSON object: unchanged and silent.
	for _, c := range []struct {
		data []byte
		link string
	}{{reply, ""}, {[]byte(`[1,2]`), link}, {[]byte(`not json`), link}} {
		stderr.Reset()
		if out := withConsoleLink(c.data, c.link, true, &stderr); !bytes.Equal(out, c.data) || stderr.Len() != 0 {
			t.Fatalf("%s: changed to %s", c.data, out)
		}
	}
}

func TestConsoleCommandPrintsAndOpensThePage(t *testing.T) {
	t.Setenv("SEMA_API_URL", "https://api.example.test")
	var opened []string
	var stdout bytes.Buffer
	open := func(target string) error { opened = append(opened, target); return nil }
	if err := runConsole([]string{"--org", "org_1", "--app", "echo"}, &stdout, open); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stdout.String()) != "https://console.example.test/org_1/apps/echo" || len(opened) != 1 || opened[0] != "https://console.example.test/org_1/apps/echo" {
		t.Fatalf("stdout %q opened %v", stdout.String(), opened)
	}
	stdout.Reset()
	if err := runConsole([]string{"--print"}, &stdout, open); err != nil || strings.TrimSpace(stdout.String()) != "https://console.example.test/" || len(opened) != 1 {
		t.Fatalf("--print: %q %v %v", stdout.String(), opened, err)
	}
	if err := runConsole([]string{"--app", "echo"}, &stdout, open); err == nil {
		t.Fatal("--app without --org accepted")
	}
	t.Setenv("SEMA_API_URL", "")
	if err := runConsole(nil, &stdout, open); err == nil {
		t.Fatal("no origin accepted")
	}
}

// captureOutput runs fn with stdout and stderr redirected and returns both.
func captureOutput(t *testing.T, fn func() error) (string, string, error) {
	t.Helper()
	stdoutR, stdoutW, _ := os.Pipe()
	stderrR, stderrW, _ := os.Pipe()
	saved, savedErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdoutW, stderrW
	err := fn()
	os.Stdout, os.Stderr = saved, savedErr
	_ = stdoutW.Close()
	_ = stderrW.Close()
	out, _ := io.ReadAll(stdoutR)
	errOut, _ := io.ReadAll(stderrR)
	return string(out), string(errOut), err
}

func TestOrganizationCommandsLinkTheirConsolePage(t *testing.T) {
	status := http.StatusCreated
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true,"data":{"token":"sg_fixture-grant"}}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", "fixture-key")
	grant := []string{"grant", "--org", "org_fixture", "--app", "echo"}
	stdout, stderr, err := captureOutput(t, func() error { return runClient("session", grant) })
	if err != nil || stderr != "View in the console: "+server.URL+"/org_fixture/apps/echo\n" || !strings.Contains(stdout, "sg_fixture-grant") || strings.Contains(stdout, "console") {
		t.Fatalf("default mode: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
	if strings.Contains(stderr, "sg_fixture") {
		t.Fatal("the link carried the grant")
	}
	stdout, stderr, err = captureOutput(t, func() error { return runClient("session", append(grant, "--output", "json")) })
	var reply map[string]any
	if err != nil || stderr != "" || json.Unmarshal([]byte(stdout), &reply) != nil || reply["console_url"] != server.URL+"/org_fixture/apps/echo" {
		t.Fatalf("json mode: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
	// A refused command prints no link.
	status = http.StatusForbidden
	_, stderr, err = captureOutput(t, func() error { return runClient("session", grant) })
	if err == nil || strings.Contains(stderr, "View in the console") {
		t.Fatalf("refused: err=%v stderr=%q", err, stderr)
	}
}

func TestConsoleHostSitsBesideASeparateAPIHost(t *testing.T) {
	tests := map[string]string{
		"api.semafore.app":         "console.semafore.app",
		"API.semafore.app:8443":    "console.semafore.app:8443",
		"app.semafore.app":         "app.semafore.app",
		"127.0.0.1:8443":           "127.0.0.1:8443",
		"api.":                     "api.",
		"staging.api.example.test": "staging.api.example.test",
	}
	for in, want := range tests {
		if got := consoleHost(in); got != want {
			t.Errorf("consoleHost(%q) = %q, want %q", in, got, want)
		}
	}
	if got := consoleLink("https://api.semafore.app", "org", "list", "", "", nil); got != "https://console.semafore.app/" {
		t.Fatalf("org list link = %q", got)
	}
}
