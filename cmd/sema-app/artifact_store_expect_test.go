package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The quota's conditional writes are 1-byte PUTs. Nebius evaluates If-None-Match before it
// reads the body, so every artifact store write must ask with Expect: 100-continue first.
func TestArtifactStoreWritesAskBeforeSendingTheirBody(t *testing.T) {
	var mu sync.Mutex
	var puts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Has("versioning") {
			_, _ = w.Write([]byte(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`))
			return
		}
		if r.Method == http.MethodPut {
			mu.Lock()
			puts = append(puts, r.Header.Get("Expect"))
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`<Error><Code>BadDigest</Code></Error>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	t.Setenv("SEMA_TEST_STORE_ACCESS_KEY", "test-access")
	t.Setenv("SEMA_TEST_STORE_SECRET_KEY", "test-secret")
	store, err := s3ArtifactStore(server.URL, "eu-north1", "bucket", "SEMA_TEST_STORE")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.VerifyQuotaStorage(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(puts) == 0 {
		t.Fatal("the probe sent no write")
	}
	for _, expect := range puts {
		if !strings.EqualFold(expect, "100-continue") {
			t.Fatalf("a 1-byte write did not ask first: Expect=%q", expect)
		}
	}
}
