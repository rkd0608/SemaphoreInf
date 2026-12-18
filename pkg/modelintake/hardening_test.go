package modelintake

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestEvidenceHashIgnoresWhatMovesWithoutTheTerms(t *testing.T) {
	base := Evidence{
		CollectedAt: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Repo: "a/b", Revision: "1111111111111111111111111111111111111111",
		Declared: "apache-2.0", TextSource: TextSource{Kind: SourceGitHub, URL: "https://github.com/a/b/blob/x/LICENSE", PinnedRef: "x", SHA256: "aa"},
		BaseModels: []BaseLicence{{Repo: "c/d", Revision: "r1", Declared: "mit"}},
	}
	moved := base
	moved.CollectedAt = base.CollectedAt.Add(time.Hour)
	moved.Revision = "2222222222222222222222222222222222222222"
	moved.TextSource.PinnedRef, moved.TextSource.URL = "y", "https://github.com/a/b/blob/y/LICENSE"
	moved.BaseModels = []BaseLicence{{Repo: "c/d", Revision: "r2", Declared: "mit"}}
	moved.Problems = []string{"github: HTTP 403"}
	if evidenceHash(base) != evidenceHash(moved) {
		t.Fatal("upstream commits or a transient problem changed the evidence hash")
	}
	if base.BaseModels[0].Revision != "r1" {
		t.Fatal("hashing mutated the caller's evidence")
	}
	changed := base
	changed.TextSource.SHA256 = "bb"
	if evidenceHash(base) == evidenceHash(changed) {
		t.Fatal("a different licence text kept the same hash")
	}
}

func TestRawURLEscapesPathSegments(t *testing.T) {
	h := NewHF("https://huggingface.co", nil, nil)
	got := h.RawURL("a/b", "c", "dir/LICENSE?x#y")
	if want := "https://huggingface.co/a/b/raw/c/dir/LICENSE%3Fx%23y"; got != want {
		t.Fatalf("RawURL = %s, want %s", got, want)
	}
}

func TestGitHubRepoNamesRefuseDotSegments(t *testing.T) {
	for repo, ok := range map[string]bool{"QwenLM/Qwen3-Omni": true, "a/b.c": true, "x/..": false, "x/.": false, "x/...": false} {
		if validGitHubRepo(repo) != ok {
			t.Errorf("validGitHubRepo(%q) = %v", repo, !ok)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for addr, ok := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false, "192.168.0.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "::1": false, "fd00::1": false, "0.0.0.0": false, "::ffff:127.0.0.1": false,
	} {
		if publicAddr(netip.MustParseAddr(addr)) != ok {
			t.Errorf("publicAddr(%s) = %v", addr, !ok)
		}
	}
}

func TestOperatorAPIRequiresItsEnvelope(t *testing.T) {
	var body string
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	api, err := NewOperatorAPI(srv.URL, "t", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// A bare 404 is a missing route, not "no cursor".
	status, body = http.StatusNotFound, "404 page not found"
	if _, ok, err := api.Cursor(ctx, "w", "pipeline:x"); err == nil || ok || errors.Is(err, ErrNotFound) {
		t.Fatalf("bare 404: ok=%v err=%v", ok, err)
	}
	status, body = http.StatusNotFound, `{"ok":false,"error":"no cursor"}`
	if _, ok, err := api.Cursor(ctx, "w", "pipeline:x"); err != nil || ok {
		t.Fatalf("enveloped 404: ok=%v err=%v", ok, err)
	}
	// A 200 that is not the envelope (a proxy page) is an error, not zero values.
	status, body = http.StatusOK, "<html>login</html>"
	if _, err := api.CreateRelease(ctx, Release{}); err == nil {
		t.Fatal("a non-envelope 200 was accepted")
	}
	status, body = http.StatusOK, `{"ok":true,"data":{}}`
	if _, err := api.CreateRelease(ctx, Release{}); err == nil {
		t.Fatal("a release without an id was accepted")
	}
	if _, _, err := api.Cursor(ctx, "w", "pipeline:x"); err == nil {
		t.Fatal("a cursor without high_water was accepted")
	}
}
