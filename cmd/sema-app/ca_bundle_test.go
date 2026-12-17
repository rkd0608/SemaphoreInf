package main

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// SEMA_CA_BUNDLE adds roots for a private HTTPS origin, such as the local stack's test CA or a
// corporate TLS proxy, without a system trust change. macOS ignores SSL_CERT_FILE.
func TestCABundleAddsTrustForHostedConnections(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()
	original, originalHosted := http.DefaultTransport, hostedTransport
	t.Cleanup(func() { http.DefaultTransport, hostedTransport = original, originalHosted })
	if _, err := http.Get(server.URL); err == nil {
		t.Fatal("the test server was trusted without the bundle")
	}
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	raw := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(bundle, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := trustCABundle(bundle); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("bundle root not trusted: %v", err)
	}
	_ = resp.Body.Close()
	// The hosted API client trusts the bundle too.
	resp, err = hostedHTTPClient().Get(server.URL)
	if err != nil {
		t.Fatalf("bundle root not trusted by the hosted API client: %v", err)
	}
	_ = resp.Body.Close()
	if err := trustCABundle(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Error("a missing bundle was accepted")
	}
	empty := filepath.Join(t.TempDir(), "empty.pem")
	_ = os.WriteFile(empty, []byte("not a certificate"), 0o600)
	if err := trustCABundle(empty); err == nil {
		t.Error("a bundle without certificates was accepted")
	}
	http.DefaultTransport = original
	if err := trustCABundle(""); err != nil || http.DefaultTransport != original {
		t.Error("an unset bundle changed the default transport")
	}
}
