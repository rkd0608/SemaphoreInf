package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

func TestCLISessionsListsAndRevokes(t *testing.T) {
	token := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	const own, other = "hs_0123456789abcdef01234567", "hs_76543210fedcba9876543210"
	var othersRevoked bool
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		now := time.Now()
		switch r.Method + " " + r.URL.Path {
		case "GET " + appauth.SessionsPath:
			reply([]map[string]any{
				{"id": own, "kind": "cli", "label": "work laptop", "issued_at": now, "last_used_at": now, "expires_at": now.Add(time.Hour), "current": true},
				{"id": other, "kind": "browser", "issued_at": now, "expires_at": now.Add(time.Minute), "current": false},
			})
		case "DELETE " + appauth.SessionsPath + "/" + own:
			reply(map[string]bool{"current": true})
		case "DELETE " + appauth.SessionsPath + "/" + other:
			reply(map[string]bool{"current": false})
		case "POST " + appauth.SessionsPath + "/revoke-others":
			othersRevoked = true
			reply(map[string]int{"revoked": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := hostedHTTPClient()
	client.Transport = api.Client().Transport
	ctx := context.Background()
	run := func(req cliSessionsRequest, jsonOutput bool, credentials fixtureCLICredentials) (string, error) {
		var out bytes.Buffer
		err := executeCLISessions(ctx, api.URL, client, credentials, req, &out, jsonOutput)
		return out.String(), err
	}
	saved := fixtureCLICredentials{entries: map[string]string{api.URL: token}}
	table, err := run(cliSessionsRequest{}, false, saved)
	if err != nil || !strings.Contains(table, own+" (this CLI)") || !strings.Contains(table, "work laptop") || !strings.Contains(table, other) {
		t.Fatalf("list: %v\n%s", err, table)
	}
	listed, err := run(cliSessionsRequest{}, true, saved)
	if err != nil || !strings.Contains(listed, `"sessions"`) {
		t.Fatalf("json list: %v %s", err, listed)
	}
	if out, err := run(cliSessionsRequest{revoke: true, id: other}, false, saved); err != nil || !strings.Contains(out, "Ended session "+other) || saved.entries[api.URL] != token {
		t.Fatalf("revoke other: %v %s", err, out)
	}
	if out, err := run(cliSessionsRequest{revoke: true, others: true}, true, saved); err != nil || !othersRevoked || !strings.Contains(out, `"revoked":1`) {
		t.Fatalf("revoke others: %v %s", err, out)
	}
	if _, err := run(cliSessionsRequest{revoke: true, id: "hs_ffffffffffffffffffffffff"}, false, saved); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("revoke unknown: %v", err)
	}
	// Ending this CLI's own session signs it out.
	if out, err := run(cliSessionsRequest{revoke: true, id: own}, false, saved); err != nil || !strings.Contains(out, "signed out") {
		t.Fatalf("revoke own: %v %s", err, out)
	}
	if _, ok := saved.entries[api.URL]; ok {
		t.Fatal("the CLI kept a token it revoked")
	}
	if _, err := run(cliSessionsRequest{}, false, saved); err == nil {
		t.Fatal("listed without a saved session")
	}
}

func TestCLISessionsArguments(t *testing.T) {
	cases := []struct {
		action string
		req    cliSessionsRequest
		ok     bool
	}{
		{"sessions", cliSessionsRequest{}, true},
		{"sessions", cliSessionsRequest{revoke: true, id: "hs_0123456789abcdef01234567"}, true},
		{"sessions", cliSessionsRequest{revoke: true, others: true}, true},
		{"sessions", cliSessionsRequest{revoke: true}, false},
		{"sessions", cliSessionsRequest{revoke: true, others: true, id: "hs_0123456789abcdef01234567"}, false},
		{"sessions", cliSessionsRequest{revoke: true, id: "../logout"}, false},
		{"sessions", cliSessionsRequest{others: true}, false},
		{"login", cliSessionsRequest{others: true}, false},
		{"login", cliSessionsRequest{}, true},
	}
	for _, c := range cases {
		if err := c.req.validate(c.action); (err == nil) != c.ok {
			t.Errorf("%s %+v: %v", c.action, c.req, err)
		}
	}
	if deviceLabel("") != runtime.GOOS+"/"+runtime.GOARCH || deviceLabel("mine") != "mine" {
		t.Fatal("device label default")
	}
	if !validDeviceLabel("work laptop") || validDeviceLabel("a;b") || validDeviceLabel(strings.Repeat("a", 65)) {
		t.Fatal("device label rules")
	}
	// The command line parser turns `revoke ID` and `revoke --others` into these requests.
	for _, args := range [][]string{
		{"auth", "sessions", "revoke"},
		{"auth", "sessions", "revoke", "not-an-id"},
		{"auth", "login", "--device", "bad;label"},
		{"auth", "logout", "--device", "x"},
		{"auth", "sessions", "--others"},
	} {
		if err := runCLIAuth(append(args, "--origin", "https://api.example.test")); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}
