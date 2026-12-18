package modelintake

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// Recorded on 2026-12-17 from the public Hub and GitHub APIs (no weights). The four dry-run
// models and their pinned commits.
const (
	qwenRepo  = "Qwen/Qwen3-Omni-30B-A3B-Instruct"
	qwenSHA   = "26291f793822fb6be9555850f06dfe95f2d7e695"
	minicpm   = "openbmb/MiniCPM-o-4_5"
	minicpmSH = "fb09628e98b1f55d8d5b863e0eccfcdd11bff499"
	haruRepo  = "higurashi-ai/Haru-4B"
	haruSHA   = "8d6e83bcd3701a76fc27a764965665da1df7da78"
	ppRepo    = "nvidia/personaplex-7b-v1"
	ppSHA     = "fdaf4090a61cb315c138a1faee287ffd6c716309"
)

// fixtureTransport answers real Hub, GitHub and licence-page URLs from testdata, so no test
// touches the network. Unknown URLs are 404; it records every URL asked for.
type fixtureTransport struct {
	t     *testing.T
	mu    sync.Mutex
	seen  []string
	extra map[string]fixtureReply // exact URL (without query) -> reply
}

type fixtureReply struct {
	status int
	body   string
	header http.Header
}

func newFixtures(t *testing.T) *fixtureTransport {
	return &fixtureTransport{t: t, extra: map[string]fixtureReply{}}
}

func (f *fixtureTransport) client() *http.Client { return &http.Client{Transport: f} }

func (f *fixtureTransport) urls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func (f *fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.seen = append(f.seen, r.URL.String())
	f.mu.Unlock()
	key := r.URL.Scheme + "://" + r.URL.Host + r.URL.Path
	if rep, ok := f.extra[key]; ok {
		return respond(rep.status, rep.body, rep.header), nil
	}
	if rep, ok := f.extra[r.URL.String()]; ok {
		return respond(rep.status, rep.body, rep.header), nil
	}
	file, status := f.route(r)
	if file == "" {
		return respond(status, `{"error":"not found"}`, nil), nil
	}
	data, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		return respond(http.StatusNotFound, `{"error":"no fixture"}`, nil), nil
	}
	return respond(http.StatusOK, string(data), nil), nil
}

func (f *fixtureTransport) route(r *http.Request) (string, int) {
	p := r.URL.Path
	switch r.URL.Host {
	case "huggingface.co":
		switch {
		case strings.HasPrefix(p, "/api/models/") && strings.Contains(p, "/tree/"):
			repo := strings.TrimPrefix(p[:strings.Index(p, "/tree/")], "/api/models/")
			return "hf/" + fixName(repo) + ".tree.json", 0
		case strings.HasPrefix(p, "/api/models/"):
			return "hf/" + fixName(strings.TrimPrefix(p, "/api/models/")) + ".json", 0
		case strings.Contains(p, "/raw/") && strings.HasSuffix(p, "/README.md"):
			repo := strings.TrimPrefix(p[:strings.Index(p, "/raw/")], "/")
			if repo == ppRepo {
				return "", http.StatusUnauthorized // gated: the Hub refuses anonymous reads
			}
			return "hf/" + fixName(repo) + ".README.md", 0
		}
	case "api.github.com":
		parts := strings.Split(strings.TrimPrefix(p, "/repos/"), "/")
		if len(parts) >= 3 {
			name := parts[0] + "_" + parts[1]
			switch {
			case parts[2] == "commits":
				return "github/" + name + ".commit.json", 0
			case parts[2] == "license":
				return "github/" + name + ".license.json", 0
			}
		}
	case "www.nvidia.com":
		if strings.Contains(p, "nvidia-open-model-license") {
			return "pages/nvidia-open-model-license.html", 0
		}
	}
	return "", http.StatusNotFound
}

func fixName(repo string) string { return strings.ReplaceAll(repo, "/", "_") }

func respond(status int, body string, h http.Header) *http.Response {
	if status == 0 {
		status = http.StatusOK
	}
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewBufferString(body)),
		Status: fmt.Sprintf("%d %s", status, http.StatusText(status))}
}

// fastLimiter keeps tests quick while still going through the limiter.
func fastLimiter() *rate.Limiter { return rate.NewLimiter(rate.Inf, 1) }

func testClients(f *fixtureTransport) Clients {
	c := f.client()
	return Clients{
		HF:     NewHF("", c, fastLimiter()),
		GitHub: NewGitHub("", c, fastLimiter(), ""),
		Pages:  NewPages(c, fastLimiter()),
		Now:    func() time.Time { return time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC) },
	}
}
