package buildworker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

func transferFixture() Transfer {
	return Transfer{
		SourceSHA256: "sha256:" + strings.Repeat("1", 64),
		SourceToken:  "bts_" + strings.Repeat("2", 64),
		OutputToken:  "bto_" + strings.Repeat("3", 64),
		ExpiresAt:    time.Now().Add(time.Minute),
	}
}

func TestBuildTransferDoesNotFollowRedirect(t *testing.T) {
	var redirected atomic.Bool
	to := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Store(true)
	}))
	defer to.Close()
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to.URL, http.StatusTemporaryRedirect)
	}))
	defer from.Close()
	grant := transferFixture()
	grant.URL = from.URL + "/v1/build-transfers/btx_" + strings.Repeat("a", 64)
	scratch := t.TempDir()
	if err := os.Chmod(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildAndUpload(t.Context(), grant, Request{}, scratch, io.Discard); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatal("redirect was not refused", err)
	}
	if redirected.Load() {
		t.Fatal("build transfer made a request to a different endpoint")
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatal("redirect left temporary data", err)
	}
}

func TestBuildTransferRequiresCompletedSourceTrailer(t *testing.T) {
	grant := transferFixture()
	manifest := buildsource.Manifest{PolicyVersion: buildsource.PolicyVersion, Dockerfile: "Dockerfile",
		Files: []buildsource.File{{Path: "Dockerfile", Size: 1, SHA256: grant.SourceSHA256}}}
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	grant.SourceSHA256 = digest
	var uploaded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Source-SHA256", digest)
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": manifest})
		case strings.HasSuffix(r.URL.Path, "/source"):
			_, _ = io.WriteString(w, "interrupted archive")
		default:
			uploaded.Store(true)
		}
	}))
	defer server.Close()
	grant.URL = server.URL + "/v1/build-transfers/btx_" + strings.Repeat("a", 64)
	scratch := t.TempDir()
	if err := os.Chmod(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildAndUpload(t.Context(), grant, Request{}, scratch, io.Discard); err == nil || !strings.Contains(err.Error(), "completed digest") {
		t.Fatal("incomplete source proceeded to build", err)
	}
	if uploaded.Load() {
		t.Fatal("incomplete source reached upload")
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatal("incomplete source left temporary data", err)
	}
}
