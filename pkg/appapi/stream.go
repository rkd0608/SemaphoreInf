package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Server-sent event streams (ADR-103).

type streamTiming struct {
	poll, heartbeat, recheck, lifetime, write time.Duration
}

var defaultStreamTiming = streamTiming{
	poll: 500 * time.Millisecond, heartbeat: 15 * time.Second, recheck: 30 * time.Second,
	lifetime: 30 * time.Minute, write: 10 * time.Second,
}

const (
	maxStreamReplay      = time.Hour
	streamReadRetries    = 3
	streamRetryMillis    = 2000
	streamEventsKind     = "event"
	streamLogsKind       = "log"
	streamEndUnavailable = "unavailable"
)

// streamFrame is one SSE message: an event name, a JSON body and the cursor after it.
type streamFrame struct {
	event  string
	data   any
	cursor appdir.StreamCursor
}

// streamRead returns the frames after cursor and the cursor after them; gap reports that rows
// the cursor had not seen were pruned.
type streamRead func(ctx context.Context, cursor appdir.StreamCursor, since time.Duration) ([]streamFrame, appdir.StreamCursor, bool, error)

// streamStart parses the resume position: Last-Event-ID or ?cursor=, else ?since= seconds.
func streamStart(r *http.Request) (appdir.StreamCursor, time.Duration, error) {
	q := r.URL.Query()
	text := r.Header.Get("Last-Event-ID")
	if text == "" {
		text = q.Get("cursor")
	}
	if text != "" {
		c, err := appdir.ParseStreamCursor(text)
		return c, 0, err
	}
	if v := q.Get("since"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > int(maxStreamReplay/time.Second) {
			return appdir.StreamCursor{}, 0, fmt.Errorf("%w: since must be 0 to 3600 seconds", appdir.ErrInvalid)
		}
		return appdir.StreamCursor{}, time.Duration(n) * time.Second, nil
	}
	return appdir.StreamCursor{}, 0, nil
}

type sseWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
	d  time.Duration
}

func (s sseWriter) send(text string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.d))
	if _, err := s.w.Write([]byte(text)); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s sseWriter) frame(f streamFrame) error {
	body, err := json.Marshal(f.data)
	if err != nil {
		return err
	}
	id := ""
	if !f.cursor.IsZero() {
		id = "id: " + f.cursor.String() + "\n"
	}
	return s.send(id + "event: " + f.event + "\ndata: " + string(body) + "\n\n")
}

func (s sseWriter) end(reason string) {
	_ = s.send("event: end\ndata: " + strconv.Quote(reason) + "\n\n")
}

// serveStream authorizes, then streams until the client leaves, the stream's lifetime ends,
// authorization is lost, or the store stays unavailable. Errors before the first byte are
// ordinary JSON replies.
// opening, when set, gives frames sent once before the first read (without event IDs).
func (s *Server) serveStream(w http.ResponseWriter, r *http.Request, authorize func(context.Context) error, read streamRead, opening func() []streamFrame) {
	cursor, since, err := streamStart(r)
	if err != nil {
		s.orgReply(w, 0, nil, err)
		return
	}
	ctx := r.Context()
	if err := authorize(ctx); err != nil {
		s.orgReply(w, 0, nil, err)
		return
	}
	t := s.streamTiming
	out := sseWriter{w: w, rc: http.NewResponseController(w), d: t.write}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if out.send("retry: "+strconv.Itoa(streamRetryMillis)+"\nevent: ready\ndata: {}\n\n") != nil {
		return
	}
	started := time.Now()
	lastBeat, lastCheck := started, started
	// A database read or slow write can outlive the authorization window. Check
	// again before emitting its results, and between frames in a large page.
	checkAccess := func() bool {
		now := time.Now()
		if ctx.Err() != nil {
			return false
		}
		if now.Sub(started) >= t.lifetime {
			out.end("reconnect")
			return false
		}
		if now.Sub(lastCheck) >= t.recheck {
			if err := authorize(ctx); err != nil {
				reason := streamEndUnavailable
				if errors.Is(err, appdir.ErrUnauthorized) || errors.Is(err, appdir.ErrForbidden) || errors.Is(err, appdir.ErrNotFound) {
					reason = "unauthorized"
				}
				out.end(reason)
				return false
			}
			lastCheck = time.Now()
		}
		return true
	}
	if opening != nil {
		for _, f := range opening() {
			if !checkAccess() || out.frame(f) != nil {
				return
			}
		}
	}
	failures := 0
	for {
		if !checkAccess() {
			return
		}
		frames, next, gap, err := read(ctx, cursor, since)
		if !checkAccess() {
			return
		}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			s.log.Warn("stream read failed", "error", err, "attempt", failures)
			if failures >= streamReadRetries {
				out.end(streamEndUnavailable)
				return
			}
		default:
			failures, since = 0, 0
			if gap && out.send("id: "+next.String()+"\nevent: gap\ndata: {}\n\n") != nil {
				return
			}
			for _, f := range frames {
				if !checkAccess() || out.frame(f) != nil {
					return
				}
			}
			cursor = next
		}
		now := time.Now()
		if now.Sub(lastBeat) >= t.heartbeat && !cursor.IsZero() {
			if out.send(": heartbeat\nid: "+cursor.String()+"\n\n") != nil {
				return
			}
			lastBeat = now
		}
		timer := time.NewTimer(t.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
