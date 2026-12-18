package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

func TestDoctorChecksLocalAndHostedPreflight(t *testing.T) {
	dir := t.TempDir()
	for name, output := range map[string]string{"docker": "linux/arm64", "nvidia-smi": "0\\n1"} {
		stub := "#!/bin/sh\nprintf '" + output + "\\n'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(stub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	port := occupied.Addr().(*net.TCPAddr).Port
	var anonymous, authenticated atomic.Int32
	session := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != appauth.SessionPath || r.URL.RawQuery != "" {
			t.Error("doctor used the wrong hosted probe")
		}
		switch r.Header.Get("Authorization") {
		case "":
			anonymous.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"data":null,"error":"valid organization credential required"}`))
		case "Bearer " + session:
			authenticated.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"data":{"subject":"oid_test","email":"private@example.test"}}`))
		default:
			t.Error("doctor forwarded an unexpected credential")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer api.Close()
	client := hostedHTTPClient()
	client.Transport = api.Client().Transport
	creds := fixtureCLICredentials{entries: map[string]string{api.URL: session}}
	opts := doctorOptions{origin: api.URL, ports: []int{port}, gpu: true}
	assertChecks := func(checks []doctorCheck, identityStatus string) {
		t.Helper()
		want := map[string]string{"binary": "pass", "docker": "pass", "port": "fail", "gpu": "pass", "hosted-api": "pass", "identity": identityStatus}
		for _, check := range checks {
			if check.Status != want[check.Name] {
				t.Fatalf("unexpected %s check: %v", check.Name, check)
			}
			delete(want, check.Name)
			if strings.Contains(check.Detail, session) || strings.Contains(check.Detail, "private@example.test") {
				t.Fatal("doctor exposed identity or credential data")
			}
		}
		if len(want) != 0 {
			t.Fatalf("missing checks: %v", want)
		}
	}
	assertChecks(checkDoctor(t.Context(), opts, "", client, creds), "pass")
	assertChecks(checkDoctor(t.Context(), opts, "svc_"+strings.Repeat("a", 64), client, creds), "skip")
	if anonymous.Load() != 2 || authenticated.Load() != 1 {
		t.Fatalf("unexpected probe counts: anonymous=%d authenticated=%d", anonymous.Load(), authenticated.Load())
	}
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:9999")
	var stdout bytes.Buffer
	if err := runDoctor([]string{"--json", "--port", strconv.Itoa(port)}, &stdout); err == nil {
		t.Fatal("an occupied port did not fail doctor")
	}
	var report struct{ Checks []doctorCheck }
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || len(report.Checks) != 6 ||
		report.Checks[2].Name != "port" || report.Checks[2].Status != "fail" || report.Checks[4].Status != "skip" {
		t.Fatalf("invalid JSON doctor report: %v, %v", report.Checks, err)
	}
	if err := occupied.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runDoctor([]string{"--port", strconv.Itoa(port)}, &stdout); err != nil {
		t.Fatalf("available port failed doctor: %v", err)
	}
	rebound, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("doctor left its listener open: %v", err)
	}
	_ = rebound.Close()
}

func TestDoctorIdentityNamesRealtimeTestKeys(t *testing.T) {
	for key, want := range map[string]string{
		"svc_" + strings.Repeat("a", 64):      "scoped service key configured",
		"svc_test_" + strings.Repeat("b", 64): "realtime test key",
		"svc_test_" + strings.Repeat("b", 63): "",
	} {
		check := checkDoctorIdentity(t.Context(), nil, nil, "", key)
		if want == "" {
			if check.Status != "fail" {
				t.Fatalf("%q: %+v", key, check)
			}
			continue
		}
		if check.Status != "skip" || !strings.HasPrefix(check.Detail, want) {
			t.Fatalf("%q: %+v", key, check)
		}
	}
}
