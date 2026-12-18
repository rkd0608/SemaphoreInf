// Package intaketest serves recorded Hugging Face, GitHub and licence-page responses to the
// intake's clients, so tests never touch the network. A repo with no recorded card answers 401,
// as a gated repo does to an anonymous read.
package intaketest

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
)

// Transport answers real Hub, GitHub and licence-page URLs from testdata, so no test
// touches the network. Unknown URLs are 404; it records every URL asked for.
type Transport struct {
	dir   string
	mu    sync.Mutex
	seen  []string
	Extra map[string]Reply // exact URL (without query) -> reply
	// Func, when set, answers first; nil means fall through to Extra and the files.
	Func func(r *http.Request) *Reply
}

// Reply is a canned response.
type Reply struct {
	Status int
	Body   string
	Header http.Header
}

// New answers from the fixtures under dir (hf/, github/, pages/).
func New(t testing.TB, dir string) *Transport {
	return &Transport{dir: dir, Extra: map[string]Reply{}}
}

// Client is an http.Client answering from the fixtures.
func (f *Transport) Client() *http.Client { return &http.Client{Transport: f} }

// URLs lists every URL asked for.
func (f *Transport) URLs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

// RoundTrip implements http.RoundTripper.
func (f *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.seen = append(f.seen, r.URL.String())
	f.mu.Unlock()
	if f.Func != nil {
		if rep := f.Func(r); rep != nil {
			return Respond(rep.Status, rep.Body, rep.Header), nil
		}
	}
	key := r.URL.Scheme + "://" + r.URL.Host + r.URL.Path
	if rep, ok := f.Extra[key]; ok {
		return Respond(rep.Status, rep.Body, rep.Header), nil
	}
	if rep, ok := f.Extra[r.URL.String()]; ok {
		return Respond(rep.Status, rep.Body, rep.Header), nil
	}
	file, status := f.route(r)
	if file == "" {
		return Respond(status, `{"error":"not found"}`, nil), nil
	}
	data, err := os.ReadFile(filepath.Join(f.dir, file))
	if err != nil {
		return Respond(http.StatusNotFound, `{"error":"no fixture"}`, nil), nil
	}
	return Respond(http.StatusOK, string(data), nil), nil
}

func (f *Transport) route(r *http.Request) (string, int) {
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
			name := "hf/" + fixName(repo) + ".README.md"
			if _, err := os.Stat(filepath.Join(f.dir, name)); err != nil {
				return "", http.StatusUnauthorized // no recorded card: a gated repo
			}
			return name, 0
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

// Respond builds a response.
func Respond(status int, body string, h http.Header) *http.Response {
	if status == 0 {
		status = http.StatusOK
	}
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewBufferString(body)),
		Status: fmt.Sprintf("%d %s", status, http.StatusText(status))}
}
