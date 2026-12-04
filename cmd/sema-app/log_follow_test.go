package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type sseScript struct {
	mu       sync.Mutex
	requests []*http.Request
	serve    func(n int, w http.ResponseWriter, r *http.Request)
}

func (s *sseScript) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r)
	n := len(s.requests)
	s.mu.Unlock()
	s.serve(n, w, r)
}

func (s *sseScript) seen() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.requests...)
}

func sse(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, f := range frames {
		_, _ = fmt.Fprint(w, f)
	}
	w.(http.Flusher).Flush()
}

func logFrame(id, text string, dropped int) string {
	return fmt.Sprintf("id: %s\nevent: log\ndata: {\"replica\":\"r1\",\"lines\":[{\"t\":\"2026-11-19T05:00:00.5Z\",\"stream\":\"stdout\",\"text\":%q}],\"dropped\":%d}\n\n", id, text, dropped)
}

func runFollow(t *testing.T, script *sseScript, o followOptions, until func(out string) bool) (string, string, error) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(script.handler))
	defer ts.Close()
	var out, errOut syncBuffer
	o.out, o.errOut, o.backoff = &out, &errOut, 5*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- followAppLogs(ctx, ts.Client(), ts.URL, "org_1", "echo", "tok", o) }()
	for {
		select {
		case err := <-done:
			return out.String(), errOut.String(), err
		case <-time.After(5 * time.Millisecond):
			if until != nil && until(out.String()+errOut.String()) {
				cancel()
				return out.String(), errOut.String(), <-done
			}
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func TestFollowPrintsReplaysAndResumesWithTheLastEventID(t *testing.T) {
	script := &sseScript{serve: func(n int, w http.ResponseWriter, r *http.Request) {
		switch n {
		case 1:
			sse(w, "retry: 2000\n\n", logFrame("5.1", "hello", 0), logFrame("5.2", "world", 3), ": heartbeat\nid: 9.0\n\n", "event: end\ndata: \"reconnect\"\n\n")
		default:
			sse(w, "event: gap\ndata: {}\n\n", logFrame("10.1", "after reconnect", 0))
			<-r.Context().Done()
		}
	}}
	out, errOut, err := runFollow(t, script, followOptions{since: 120}, func(s string) bool { return strings.Contains(s, "after reconnect") })
	if err != nil {
		t.Fatal(err)
	}
	if out != "2026-11-19T05:00:00.500Z [stdout r1] hello\n2026-11-19T05:00:00.500Z [stdout r1] world\n2026-11-19T05:00:00.500Z [stdout r1] after reconnect\n" {
		t.Fatalf("stdout %q", out)
	}
	if !strings.Contains(errOut, "[3 lines dropped") || !strings.Contains(errOut, "removed by its retention") {
		t.Fatalf("stderr %q", errOut)
	}
	reqs := script.seen()
	if reqs[0].URL.Path != "/v1/orgs/org_1/apps/echo/logs/stream" || reqs[0].URL.Query().Get("since") != "120" ||
		reqs[0].Header.Get("Authorization") != "Bearer tok" || reqs[0].Header.Get("Last-Event-ID") != "" {
		t.Fatalf("first request %v %v", reqs[0].URL, reqs[0].Header)
	}
	if reqs[1].Header.Get("Last-Event-ID") != "9.0" || reqs[1].URL.RawQuery != "" {
		t.Fatalf("resume %q %q", reqs[1].Header.Get("Last-Event-ID"), reqs[1].URL.RawQuery)
	}
}

func TestFollowStopsOnRefusalOrLostAccessAndRetriesOutages(t *testing.T) {
	refused := &sseScript{serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"ok":false,"error":"organization action not permitted"}`, http.StatusForbidden)
	}}
	if _, _, err := runFollow(t, refused, followOptions{}, nil); err == nil || len(refused.seen()) != 1 {
		t.Fatalf("refusal: %v after %d requests", err, len(refused.seen()))
	}
	revoked := &sseScript{serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, "event: end\ndata: \"unauthorized\"\n\n")
	}}
	if _, _, err := runFollow(t, revoked, followOptions{}, nil); !errors.Is(err, errFollowEnded) {
		t.Fatalf("revoked: %v", err)
	}
	flaky := &sseScript{serve: func(n int, w http.ResponseWriter, r *http.Request) {
		if n < 3 {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		sse(w, logFrame("1.1", "back", 0))
		<-r.Context().Done()
	}}
	out, _, err := runFollow(t, flaky, followOptions{}, func(s string) bool { return strings.Contains(s, "back") })
	if err != nil || !strings.Contains(out, "back") {
		t.Fatalf("outage: %q %v", out, err)
	}
}

func TestFollowReconnectsAfterASilentConnection(t *testing.T) {
	script := &sseScript{serve: func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			sse(w, logFrame("1.1", "first", 0))
			<-r.Context().Done() // then silence: no heartbeat
			return
		}
		sse(w, logFrame("1.2", "second", 0))
		<-r.Context().Done()
	}}
	out, errOut, err := runFollow(t, script, followOptions{idle: 50 * time.Millisecond}, func(s string) bool { return strings.Contains(s, "second") })
	if err != nil || !strings.Contains(errOut, "no data or heartbeat") || script.seen()[1].Header.Get("Last-Event-ID") != "1.1" {
		t.Fatalf("out %q err %q %v", out, errOut, err)
	}
}

func TestFollowJSONAndNotices(t *testing.T) {
	script := &sseScript{serve: func(_ int, w http.ResponseWriter, r *http.Request) {
		sse(w, "event: notice\ndata: {\"output\":\"off\",\"hint\":\"app output collection is off\"}\n\n", strings.Replace(logFrame("1.1", "json line", 0), `"stream":"stdout"`, `"stream":"platform"`, 1))
		<-r.Context().Done()
	}}
	out, errOut, err := runFollow(t, script, followOptions{json: true}, func(s string) bool { return strings.Contains(s, "json line") })
	if err != nil || !strings.Contains(errOut, "collection is off") ||
		!strings.Contains(out, `"replica":"r1"`) || !strings.Contains(out, `"stream":"platform"`) || !strings.Contains(out, `"text":"json line"`) {
		t.Fatalf("out %q err %q %v", out, errOut, err)
	}
}

func TestFollowFlagsAreChecked(t *testing.T) {
	for _, args := range [][]string{
		{"list", "--follow"},
		{"logs", "--name", "echo", "--since", "10"},
		{"logs", "--name", "echo", "--follow", "--since", "3601"},
		{"logs", "--name", "echo", "--follow"}, // needs --org
	} {
		t.Setenv("SEMA_API_URL", "http://127.0.0.1:1")
		if err := runClient("app", args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}
