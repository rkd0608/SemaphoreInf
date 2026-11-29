package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Plan 26 J7: `sema-app run` must not fail because another program already listens on 8080.

func TestFreeLoopbackAddressPrefersTheDefaultAndFallsBack(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	busy := occupied.Addr().(*net.TCPAddr).Port
	moved, err := freeLoopbackAddress(busy)
	if err != nil {
		t.Fatal(err)
	}
	if moved == occupied.Addr().String() || !strings.HasPrefix(moved, "127.0.0.1:") {
		t.Fatalf("a busy port was not replaced: %s", moved)
	}
	if err := occupied.Close(); err != nil {
		t.Fatal(err)
	}
	kept, err := freeLoopbackAddress(busy)
	if err != nil {
		t.Fatal(err)
	}
	if kept != net.JoinHostPort("127.0.0.1", strconv.Itoa(busy)) {
		t.Fatalf("a free preferred port was not used: %s", kept)
	}
}

func TestFlagValue(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		value string
		found bool
	}{
		{[]string{"--listen", "127.0.0.1:9000"}, "127.0.0.1:9000", true},
		{[]string{"-listen=127.0.0.1:9001"}, "127.0.0.1:9001", true},
		{[]string{"--control", "x", "--listen=127.0.0.1:9002"}, "127.0.0.1:9002", true},
		{[]string{"---listen", "x"}, "", false},
		{[]string{"listen", "x"}, "", false},
		{[]string{"--listen"}, "", false},
		{nil, "", false},
	} {
		value, found := flagValue(tc.args, "listen")
		if value != tc.value || found != tc.found {
			t.Fatalf("flagValue(%q) = %q, %v", tc.args, value, found)
		}
	}
}

func TestDevListenAddressesKeepsExplicitFlags(t *testing.T) {
	args := []string{"--listen", "127.0.0.1:9100", "--control", "127.0.0.1:9101"}
	extra, notes, err := devListenAddresses(args)
	if err != nil || len(extra) != 0 || len(notes) != 0 {
		t.Fatalf("explicit addresses were overridden: %v %v %v", extra, notes, err)
	}
	if got := devGatewayAddress(args, extra); got != "127.0.0.1:9100" {
		t.Fatalf("gateway address %q", got)
	}
}

func TestDevListenAddressesChoosesBothPorts(t *testing.T) {
	extra, _, err := devListenAddresses(nil)
	if err != nil {
		t.Fatal(err)
	}
	listen, okListen := flagValue(extra, "listen")
	control, okControl := flagValue(extra, "control")
	if !okListen || !okControl || listen == control {
		t.Fatalf("unexpected run addresses: %v", extra)
	}
	if devGatewayAddress(nil, extra) != listen {
		t.Fatal("the printed gateway address differs from the one run serves")
	}
}

func TestEnsureDevTokensSharesTheSessionURL(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SEMA_APP_CONTROL_TOKEN", "")
	t.Setenv("SEMA_APP_SESSION_TOKEN", "")
	url := "ws://127.0.0.1:9200/v1/apps/my-app/sessions"
	cleanup, err := ensureDevTokens(dir, url)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, devURLFile))
	if err != nil || strings.TrimSpace(string(raw)) != url {
		t.Fatalf("dev URL file: %q, %v", raw, err)
	}
	info, err := os.Stat(filepath.Join(dir, devURLFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("dev URL file mode: %v, %v", info, err)
	}
	cleanup()
	for _, name := range []string{devURLFile, devSessionFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s left behind: %v", name, err)
		}
	}
}

func TestDoctorWarnsOnBusyDefaultPorts(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	port := occupied.Addr().(*net.TCPAddr).Port
	checks := checkDoctor(t.Context(), doctorOptions{ports: []int{port}, defaultPorts: true}, "", hostedHTTPClient(), fixtureCLICredentials{})
	for _, check := range checks {
		if check.Name == "port" {
			if check.Status != "warn" || !strings.Contains(check.Detail, "free port") {
				t.Fatalf("busy default port: %v", check)
			}
			return
		}
	}
	t.Fatal("no port check")
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/me/my-app":    "/Users/me/my-app",
		"/Users/me/My Apps/x": "'/Users/me/My Apps/x'",
		"/tmp/it's":           `'/tmp/it'\''s'`,
		"":                    "''",
	} {
		if got := shellQuote(in); got != want {
			t.Fatalf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}
