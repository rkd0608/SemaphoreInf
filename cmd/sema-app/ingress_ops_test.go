package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestIngressCAInitAndGatewayCertificate(t *testing.T) {
	root := t.TempDir()
	caDir := filepath.Join(root, "ca")
	var out bytes.Buffer
	if err := ingressCAInit([]string{"--dir", caDir, "--days", "30"}, &out); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{ingressCAKeyFile: 0o600, ingressCAFile: 0o644} {
		info, err := os.Stat(filepath.Join(caDir, name))
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s mode %v: %v", name, info.Mode().Perm(), err)
		}
	}
	if strings.Contains(out.String(), "PRIVATE KEY") {
		t.Fatal("init printed key material")
	}
	if err := ingressCAInit([]string{"--dir", caDir}, io.Discard); err == nil {
		t.Fatal("init replaced an existing CA")
	}
	shared := filepath.Join(root, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ingressCAInit([]string{"--dir", shared}, io.Discard); err == nil {
		t.Fatal("init wrote a CA key into a readable directory")
	}
	gwDir := filepath.Join(root, "gateway")
	out.Reset()
	if err := ingressGatewayCert([]string{"--ca-dir", caDir, "--out-dir", gwDir, "--days", "7"}, &out); err != nil {
		t.Fatal(err)
	}
	var paths map[string]string
	if err := json.Unmarshal(out.Bytes(), &paths); err != nil || strings.Contains(out.String(), "PRIVATE KEY") {
		t.Fatal("gateway-cert output is not the credential paths alone")
	}
	expires, err := time.Parse(time.RFC3339, paths["expires_at"])
	if err != nil || expires.After(time.Now().Add(7*24*time.Hour+time.Minute)) {
		t.Fatalf("gateway certificate expiry %v", expires)
	}
	if info, err := os.Stat(paths["SEMA_GATEWAY_INGRESS_KEY"]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("gateway key is not private")
	}
	for name, path := range map[string]string{
		"SEMA_GATEWAY_INGRESS_CA": paths["SEMA_GATEWAY_INGRESS_CA"], "SEMA_GATEWAY_INGRESS_CERT": paths["SEMA_GATEWAY_INGRESS_CERT"],
		"SEMA_GATEWAY_INGRESS_KEY": paths["SEMA_GATEWAY_INGRESS_KEY"],
	} {
		t.Setenv(name, path)
	}
	if client, err := gatewayIngressClient(); err != nil || client == nil {
		t.Fatalf("issued gateway credential does not load: %v", err)
	}
	t.Setenv("SEMA_WORKER_INGRESS_CA_CERT", filepath.Join(caDir, ingressCAFile))
	t.Setenv("SEMA_WORKER_INGRESS_CA_KEY", filepath.Join(caDir, ingressCAKeyFile))
	if _, err := workerIngressAuthority(); err != nil {
		t.Fatalf("initialized CA does not load for the API: %v", err)
	}
	if err := ingressGatewayCert([]string{"--ca-dir", caDir, "--out-dir", gwDir}, io.Discard); err == nil {
		t.Fatal("gateway-cert replaced an existing credential")
	}
	if err := ingressGatewayCert([]string{"--ca-dir", caDir, "--out-dir", filepath.Join(root, "long"), "--days", "31"}, io.Discard); err == nil {
		t.Fatal("gateway-cert issued beyond 30 days")
	}
}

func TestWorkerRelayChecksBothSides(t *testing.T) {
	const allocation = "alloc-one"
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	var posts int
	var answer func(publicKey string) appdir.WorkerChallenge
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		var body struct {
			PublicKey string `json:"public_key"`
		}
		if r.Header.Get("Authorization") != "Bearer "+admin32 || r.URL.Path != "/v1/worker-enrollment/"+allocation+"/challenge" ||
			json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": answer(body.PublicKey)})
	}))
	defer server.Close()
	honest := func(publicKey string) appdir.WorkerChallenge {
		return appdir.WorkerChallenge{
			Allocation: allocation, ProviderRef: "i-1", Nonce: "wn_" + strings.Repeat("c", 64), PublicKey: publicKey,
			ExpiresAt: time.Now().Add(time.Minute),
		}
	}
	relay := func(line, token string) (string, error) {
		var out bytes.Buffer
		err := relayWorkerChallenge(t.Context(), server.Client(), server.URL, token, allocation, strings.NewReader(line), &out)
		return out.String(), err
	}
	answer = honest
	request := `{"allocation_id":"` + allocation + `","public_key":"` + key + `"}` + "\n"
	out, err := relay(request, admin32)
	var q appdir.WorkerChallenge
	if err != nil || json.Unmarshal([]byte(out), &q) != nil || q.PublicKey != key || q.Allocation != allocation || posts != 1 {
		t.Fatalf("relay: %q %v", out, err)
	}
	for name, line := range map[string]string{
		"another allocation": `{"allocation_id":"alloc-two","public_key":"` + key + `"}` + "\n",
		"short key":          `{"allocation_id":"` + allocation + `","public_key":"AAAA"}` + "\n",
		"extra field":        `{"allocation_id":"` + allocation + `","public_key":"` + key + `","nonce":"x"}` + "\n",
		"empty relay":        "",
	} {
		if _, err := relay(line, admin32); err == nil {
			t.Fatalf("%s was relayed", name)
		}
	}
	if posts != 1 {
		t.Fatal("a refused relay request reached the control plane")
	}
	if _, err := relay(request, "wrong-operator-token-0123456789abcdef"); err == nil {
		t.Fatal("relay succeeded with a refused operator credential")
	}
	answer = func(string) appdir.WorkerChallenge {
		return honest(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	}
	if out, err := relay(request, admin32); err == nil || out != "" {
		t.Fatal("relay passed back a challenge for another key")
	}
}

const admin32 = "operator-token-0123456789abcdef0123"

type fakeLineRelay struct {
	line    string
	readErr error
	written []byte
}

func (f *fakeLineRelay) ReadWorkerLine(context.Context, string) (string, error) {
	return f.line, f.readErr
}

func (f *fakeLineRelay) WriteChallenge(_ context.Context, _ string, line []byte) error {
	f.written = append([]byte(nil), line...)
	return nil
}

func TestSSMRelayDeliversOnlyAChallengeForThatInstance(t *testing.T) {
	const allocation, instance = "alloc-one", "i-0123456789abcdef0"
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	ref := instance
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appdir.WorkerChallenge{
			Allocation: allocation, ProviderRef: ref, Nonce: "wn_" + strings.Repeat("c", 64), PublicKey: key, ExpiresAt: time.Now().Add(time.Minute),
		}})
	}))
	defer server.Close()
	line := `{"allocation_id":"` + allocation + `","public_key":"` + key + `"}`
	relay := &fakeLineRelay{line: line}
	if err := relayOnWorkerChannel(t.Context(), relay, server.Client(), server.URL, admin32, allocation, instance); err != nil {
		t.Fatal(err)
	}
	var q appdir.WorkerChallenge
	if json.Unmarshal(relay.written, &q) != nil || q.ProviderRef != instance || q.PublicKey != key {
		t.Fatalf("delivered challenge: %s", relay.written)
	}
	ref = "i-0fffffffffffffff0"
	relay = &fakeLineRelay{line: line}
	if err := relayOnWorkerChannel(t.Context(), relay, server.Client(), server.URL, admin32, allocation, instance); err == nil || relay.written != nil {
		t.Fatal("a challenge for another instance was delivered")
	}
	before := posts
	relay = &fakeLineRelay{readErr: errors.New("ssm unavailable")}
	if err := relayOnWorkerChannel(t.Context(), relay, server.Client(), server.URL, admin32, allocation, instance); err == nil || posts != before {
		t.Fatal("a failed read reached the control plane")
	}
}
