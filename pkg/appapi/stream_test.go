package appapi

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type scriptedStream struct {
	mu      sync.Mutex
	pages   []appdir.StreamPage[appdir.ConsoleEvent]
	errs    int
	reads   atomic.Int64
	cursors []string
	since   []time.Duration
	authErr atomic.Pointer[error]
	big     bool
}

func (s *scriptedStream) authorize(context.Context) error {
	if p := s.authErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (s *scriptedStream) setAuth(err error) { s.authErr.Store(&err) }

func (s *scriptedStream) read(_ context.Context, c appdir.StreamCursor, since time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error) {
	s.reads.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors, s.since = append(s.cursors, c.String()), append(s.since, since)
	if s.errs > 0 {
		s.errs--
		return nil, c, false, errors.New("store down")
	}
	if s.big {
		data := strings.Repeat("x", 256<<10)
		return []streamFrame{{event: "log", data: data, cursor: appdir.StreamCursor{XID: 9, ID: c.ID + 1}}}, appdir.StreamCursor{XID: 9, ID: c.ID + 1}, false, nil
	}
	if len(s.pages) == 0 {
		return nil, c, false, nil
	}
	page := s.pages[0]
	s.pages = s.pages[1:]
	frames := make([]streamFrame, len(page.Rows))
	for i, r := range page.Rows {
		frames[i] = streamFrame{event: streamEventsKind, data: r.Row, cursor: r.Cursor}
	}
	return frames, page.Cursor, page.Gap, nil
}

func streamServer(t *testing.T, script *scriptedStream, timing streamTiming) *httptest.Server {
	t.Helper()
	srv, err := New(&fakeStore{}, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.streamTiming = timing
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.serveStream(w, r, script.authorize, script.read, nil)
	})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

var fastTiming = streamTiming{poll: 5 * time.Millisecond, heartbeat: 20 * time.Millisecond, recheck: 30 * time.Millisecond, lifetime: time.Second, write: 200 * time.Millisecond}

type sseMessage struct{ id, event, data, comment string }

// readSSE reads messages until stop returns true or the stream ends.
func readSSE(t *testing.T, resp *http.Response, stop func([]sseMessage) bool) []sseMessage {
	t.Helper()
	var out []sseMessage
	var cur sseMessage
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			out = append(out, cur)
			cur = sseMessage{}
			if stop(out) {
				return out
			}
		case strings.HasPrefix(line, ":"):
			cur.comment = strings.TrimSpace(line[1:])
		default:
			k, v, _ := strings.Cut(line, ": ")
			switch k {
			case "id":
				cur.id = v
			case "event":
				cur.event = v
			case "data":
				cur.data = v
			}
		}
	}
	return out
}

func get(t *testing.T, url string, header map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func row(xid uint64, id int64, subject string) appdir.StreamRow[appdir.ConsoleEvent] {
	c := appdir.StreamCursor{XID: xid, ID: id}
	return appdir.StreamRow[appdir.ConsoleEvent]{Cursor: c, Row: appdir.ConsoleEvent{ID: id, Kind: "session.ended", Subject: subject}}
}

func TestStreamSendsFramesHeartbeatsAndResumes(t *testing.T) {
	script := &scriptedStream{pages: []appdir.StreamPage[appdir.ConsoleEvent]{
		{Rows: []appdir.StreamRow[appdir.ConsoleEvent]{row(10, 1, "s1"), row(10, 2, "s2")}, Cursor: appdir.StreamCursor{XID: 11}},
		{Gap: true, Cursor: appdir.StreamCursor{XID: 12}},
	}}
	ts := streamServer(t, script, fastTiming)
	resp := get(t, ts.URL, map[string]string{"Last-Event-ID": "7.3"})
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || ct != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d type %q", resp.StatusCode, ct)
	}
	msgs := readSSE(t, resp, func(m []sseMessage) bool { return m[len(m)-1].comment == "heartbeat" })
	if msgs[0].event != "ready" {
		t.Fatalf("stream did not immediately report its connection: %+v", msgs[0])
	}
	var events, gaps int
	for _, m := range msgs {
		switch m.event {
		case streamEventsKind:
			events++
			if !strings.Contains(m.data, `"subject":"s`) || (m.id != "10.1" && m.id != "10.2") {
				t.Fatalf("frame %+v", m)
			}
		case "gap":
			gaps++
		}
	}
	last := msgs[len(msgs)-1]
	if events != 2 || gaps != 1 || last.id != "12.0" {
		t.Fatalf("events %d gaps %d heartbeat %+v (%v)", events, gaps, last, msgs)
	}
	script.mu.Lock()
	first, cursors := script.cursors[0], script.cursors
	script.mu.Unlock()
	if first != "7.3" || cursors[1] != "11.0" {
		t.Fatalf("cursors passed to the store %v", cursors)
	}
}

func TestStreamRefusesBadStartsBeforeStreaming(t *testing.T) {
	script := &scriptedStream{}
	ts := streamServer(t, script, fastTiming)
	for _, c := range []struct {
		path   string
		header map[string]string
		want   int
	}{
		{"/", map[string]string{"Last-Event-ID": "nonsense"}, 400},
		{"/?cursor=1.x", nil, 400},
		{"/?since=3601", nil, 400},
		{"/?since=-1", nil, 400},
	} {
		if resp := get(t, ts.URL+c.path, c.header); resp.StatusCode != c.want || resp.Header.Get("Content-Type") == "text/event-stream" {
			t.Errorf("%s %v: %d", c.path, c.header, resp.StatusCode)
		}
	}
	script.setAuth(appdir.ErrForbidden)
	if resp := get(t, ts.URL, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized start: %d", resp.StatusCode)
	}
	if script.reads.Load() != 0 {
		t.Fatal("store read before the start was accepted")
	}
	// since is passed for the first read only.
	script.setAuth(nil)
	resp := get(t, ts.URL+"/?since=120", nil)
	readSSE(t, resp, func(m []sseMessage) bool { return script.reads.Load() >= 3 })
	script.mu.Lock()
	defer script.mu.Unlock()
	if script.since[0] != 2*time.Minute || script.since[1] != 0 {
		t.Fatalf("since %v", script.since)
	}
}

func TestStreamEndsWhenAccessIsLostOrTheStoreStaysDown(t *testing.T) {
	script := &scriptedStream{}
	ts := streamServer(t, script, fastTiming)
	resp := get(t, ts.URL, nil)
	go func() { time.Sleep(50 * time.Millisecond); script.setAuth(appdir.ErrUnauthorized) }()
	msgs := readSSE(t, resp, func(m []sseMessage) bool { return m[len(m)-1].event == "end" })
	if last := msgs[len(msgs)-1]; last.event != "end" || last.data != `"unauthorized"` {
		t.Fatalf("revoked: %+v", last)
	}

	down := &scriptedStream{errs: streamReadRetries}
	msgs = readSSE(t, get(t, streamServer(t, down, fastTiming).URL, nil), func(m []sseMessage) bool { return m[len(m)-1].event == "end" })
	if last := msgs[len(msgs)-1]; last.data != `"unavailable"` {
		t.Fatalf("store down: %+v", last)
	}
	// One failure is ridden out.
	blip := &scriptedStream{errs: 1}
	resp = get(t, streamServer(t, blip, fastTiming).URL, nil)
	readSSE(t, resp, func(m []sseMessage) bool { return m[len(m)-1].comment == "heartbeat" })

	short := fastTiming
	short.lifetime = 30 * time.Millisecond
	msgs = readSSE(t, get(t, streamServer(t, &scriptedStream{}, short).URL, nil), func(m []sseMessage) bool { return m[len(m)-1].event == "end" })
	if last := msgs[len(msgs)-1]; last.data != `"reconnect"` {
		t.Fatalf("lifetime: %+v", last)
	}
}

func TestStreamDropsAReaderThatStopsReading(t *testing.T) {
	script := &scriptedStream{big: true}
	ts := streamServer(t, script, fastTiming)
	resp := get(t, ts.URL, nil)
	_ = resp // never read: the socket fills, a write misses its deadline, the handler returns
	deadline := time.Now().Add(5 * time.Second)
	for {
		before := script.reads.Load()
		time.Sleep(400 * time.Millisecond)
		if script.reads.Load() == before {
			return // the handler stopped
		}
		if time.Now().After(deadline) {
			t.Fatalf("a stalled reader kept the stream alive (%d reads)", script.reads.Load())
		}
	}
}

func TestStreamRechecksBeforeSendingAReadThatOutlivedAuthorization(t *testing.T) {
	server, err := New(&fakeStore{}, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	server.streamTiming = fastTiming
	var revoked atomic.Bool
	reading, ready := make(chan struct{}), make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.serveStream(w, r, func(context.Context) error {
			if revoked.Load() {
				return appdir.ErrUnauthorized
			}
			return nil
		}, func(ctx context.Context, c appdir.StreamCursor, _ time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error) {
			close(reading)
			select {
			case <-ready:
			case <-ctx.Done():
				return nil, c, false, ctx.Err()
			}
			return []streamFrame{{event: "private", data: "must not leave the server"}}, c, false, nil
		}, nil)
	}))
	defer ts.Close()
	response := get(t, ts.URL, nil)
	<-reading
	revoked.Store(true)
	time.Sleep(2 * fastTiming.recheck)
	close(ready)
	messages := readSSE(t, response, func(m []sseMessage) bool { return m[len(m)-1].event == "end" })
	for _, m := range messages {
		if m.event == "private" {
			t.Fatal("data emitted after overdue authorization check")
		}
	}
	if last := messages[len(messages)-1]; last.data != `"unauthorized"` {
		t.Fatalf("ending %+v", last)
	}
}

func TestStreamSinceRejectsOverflow(t *testing.T) {
	_, _, err := streamStart(httptest.NewRequest(http.MethodGet, "/?since=18446744073710", nil))
	if err == nil {
		t.Fatal("overflowed replay duration accepted")
	}
}

type pacedAuthorizationWriter struct {
	*httptest.ResponseRecorder
	revoked *atomic.Bool
	frames  int
}

func (w *pacedAuthorizationWriter) SetWriteDeadline(time.Time) error { return nil }
func (w *pacedAuthorizationWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(data)
	if strings.Contains(string(data), "event: private\n") {
		w.frames++
		if w.frames == 1 {
			w.revoked.Store(true)
			time.Sleep(2 * fastTiming.recheck)
		}
	}
	return n, err
}
func TestStreamRechecksBetweenFramesOfASlowPage(t *testing.T) {
	server, err := New(&fakeStore{}, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	server.streamTiming = fastTiming
	var revoked atomic.Bool
	w := &pacedAuthorizationWriter{ResponseRecorder: httptest.NewRecorder(), revoked: &revoked}
	server.serveStream(w, httptest.NewRequest(http.MethodGet, "/", nil), func(context.Context) error {
		if revoked.Load() {
			return appdir.ErrUnauthorized
		}
		return nil
	}, func(_ context.Context, c appdir.StreamCursor, _ time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error) {
		return []streamFrame{{event: "private", data: "first"}, {event: "private", data: "second"}, {event: "private", data: "third"}}, c, false, nil
	}, nil)
	if w.frames != 1 || !strings.Contains(w.Body.String(), `data: "unauthorized"`) {
		t.Fatalf("page continued after overdue recheck: frames=%d body=%s", w.frames, w.Body.String())
	}
}
