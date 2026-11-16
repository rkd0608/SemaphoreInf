package turnrelay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var controlToken = strings.Repeat("k", 40)

func controlServer(t *testing.T, r *Relay) *Client {
	t.Helper()
	handler, err := ControlHandler(r, controlToken)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient(server.URL, controlToken)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestControlAPIAssignsRevokesAndReports(t *testing.T) {
	r, _ := newTestRelay(t, 1, false)
	client := controlServer(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	worker, _ := udpPeer(t, true)
	req := AssignRequest{Session: testSession, Peer: worker.LocalAddr().String(), Expires: time.Now().Add(time.Minute)}
	a, err := client.Assign(ctx, req)
	if err != nil || a.ICE.ICETransportPolicy != "relay" || len(a.ICE.ICEServers) != 1 {
		t.Fatalf("assign %+v %v", a, err)
	}
	if _, err := client.Assign(ctx, req); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("duplicate assign: %v", err)
	}
	for name, bad := range map[string]AssignRequest{
		"peer":    {Session: strings.Repeat("ab", 16), Peer: "not-an-address", Expires: req.Expires},
		"session": {Session: "x", Peer: req.Peer, Expires: req.Expires},
	} {
		if _, err := client.Assign(ctx, bad); err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	if _, err := client.Assign(ctx, AssignRequest{Session: strings.Repeat("ab", 16), Peer: req.Peer, Expires: req.Expires}); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("assign beyond ports: %v", err)
	}
	stats, err := client.Stats(ctx, testSession)
	if err != nil || stats.Closed || stats.Session != testSession {
		t.Fatalf("stats %+v %v", stats, err)
	}
	if err := client.Revoke(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	if err := client.Revoke(ctx, testSession); err != nil {
		t.Fatalf("revoke twice: %v", err)
	}
	if err := client.Revoke(ctx, strings.Repeat("cd", 16)); err != nil {
		t.Fatalf("revoke unknown: %v", err)
	}
	if stats, err := client.Stats(ctx, testSession); err != nil || !stats.Closed {
		t.Fatalf("stats after revoke %+v %v", stats, err)
	}
	if _, err := client.Stats(ctx, strings.Repeat("cd", 16)); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("unknown stats: %v", err)
	}
	req.Session = strings.Repeat("cd", 16)
	if _, err := client.Assign(ctx, req); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("an assignment arriving after revocation was accepted: %v", err)
	}
}

func TestControlAPIRequiresTheToken(t *testing.T) {
	r, _ := newTestRelay(t, 1, false)
	if _, err := ControlHandler(r, "short"); err == nil {
		t.Fatal("short token accepted")
	}
	client := controlServer(t, r)
	for _, header := range []string{"", "Bearer wrong", "Bearer " + controlToken + "x", controlToken} {
		req, err := http.NewRequest(http.MethodDelete, client.BaseURL+"/v1/relays/"+testSession, nil)
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("authorization %q: %d", header, res.StatusCode)
		}
	}
	if _, err := NewClient("ftp://relay", controlToken); err == nil {
		t.Fatal("non-http control URL accepted")
	}
}
