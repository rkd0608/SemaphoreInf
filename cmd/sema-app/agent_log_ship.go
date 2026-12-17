package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// A prepared worker's own WARN and ERROR lines leave the machine on its agent link
// (appdir.AgentLogBatch), so a deleted VM no longer takes its failure with it. The queue is
// bounded and rate-limited: a noisy agent loses lines, counted, never memory or the link.

const (
	agentLogQueue         = 256
	agentLogKeepPerMinute = 60
	agentLogEvery         = 5 * time.Second
	agentLogAttempts      = 5
	agentLogFinalFlush    = 3 * time.Second
)

type agentLogSend func(context.Context, appdir.AgentLogBatch) error

// agentLogShipper keeps lines until a batch carrying them is stored.
type agentLogShipper struct {
	mu       sync.Mutex
	now      func() time.Time
	queue    []appdir.AgentLogLine
	dropped  int
	window   time.Time
	kept     int
	seq      int64
	pending  *appdir.AgentLogBatch
	attempts int
	format   bytes.Buffer // guarded by mu: one record's attributes at a time
}

func newAgentLogShipper() *agentLogShipper {
	return &agentLogShipper{now: time.Now}
}

func (s *agentLogShipper) keep(line appdir.AgentLogLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepLocked(line)
}

func (s *agentLogShipper) keepLocked(line appdir.AgentLogLine) {
	now := s.now()
	if now.Sub(s.window) >= time.Minute {
		s.window, s.kept = now, 0
	}
	if s.kept >= agentLogKeepPerMinute || len(s.queue) >= agentLogQueue {
		s.dropped++
		return
	}
	s.kept++
	s.queue = append(s.queue, line)
}

// take returns the batch to send: the unsent one first, else a new numbered batch.
func (s *agentLogShipper) take() *appdir.AgentLogBatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		return s.pending
	}
	if len(s.queue) == 0 && s.dropped == 0 {
		return nil
	}
	n := min(len(s.queue), appdir.MaxAgentLogLines)
	s.seq++
	s.pending = &appdir.AgentLogBatch{Seq: s.seq, Lines: append([]appdir.AgentLogLine(nil), s.queue[:n]...), Dropped: s.dropped}
	s.queue = append(s.queue[:0], s.queue[n:]...)
	s.dropped = 0
	return s.pending
}

// settle records a send's outcome. Before the first join and between epochs the link refuses
// (ErrFenced): the batch waits. Other failures give up after a few tries and count the loss.
func (s *agentLogShipper) settle(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.pending == nil:
	case err == nil:
		s.pending, s.attempts = nil, 0
	case errors.Is(err, appdir.ErrFenced):
	default:
		s.attempts++
		if s.attempts >= agentLogAttempts {
			s.dropped += s.pending.Dropped + len(s.pending.Lines)
			s.pending, s.attempts = nil, 0
		}
	}
}

// flush sends what is queued, batch by batch, until the queue is empty or a send fails.
func (s *agentLogShipper) flush(ctx context.Context, send agentLogSend) {
	for ctx.Err() == nil {
		b := s.take()
		if b == nil {
			return
		}
		err := send(ctx, *b)
		s.settle(err)
		if err != nil {
			return
		}
	}
}

func (s *agentLogShipper) run(ctx context.Context, send agentLogSend, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.flush(ctx, send)
		}
	}
}

// agentLogTee passes every record to next and keeps WARN and ERROR records for shipping, with
// their attributes as JSON (formatted by a JSON handler carrying the same attrs and groups).
type agentLogTee struct {
	next, format slog.Handler
	ship         *agentLogShipper
}

func newAgentLogTee(next slog.Handler, ship *agentLogShipper) agentLogTee {
	format := slog.NewJSONHandler(&ship.format, &slog.HandlerOptions{
		Level: slog.LevelWarn,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey || a.Key == slog.MessageKey) {
				return slog.Attr{}
			}
			return a
		},
	})
	return agentLogTee{next: next, format: format, ship: ship}
}

func (h agentLogTee) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn || h.next.Enabled(ctx, level)
}

func (h agentLogTee) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.next.Enabled(ctx, r.Level) {
		err = h.next.Handle(ctx, r)
	}
	if r.Level < slog.LevelWarn {
		return err
	}
	level := "WARN"
	if r.Level >= slog.LevelError {
		level = "ERROR"
	}
	h.ship.mu.Lock()
	defer h.ship.mu.Unlock()
	h.ship.format.Reset()
	var attrs json.RawMessage
	if h.format.Handle(ctx, r) == nil {
		attrs = json.RawMessage(bytes.TrimSpace(h.ship.format.Bytes()))
		attrs = append(json.RawMessage(nil), attrs...)
	}
	if string(attrs) == "{}" {
		attrs = nil
	}
	h.ship.keepLocked(appdir.AgentLogLine{At: r.Time, Level: level, Msg: r.Message, Attrs: attrs})
	return err
}

func (h agentLogTee) WithAttrs(attrs []slog.Attr) slog.Handler {
	return agentLogTee{next: h.next.WithAttrs(attrs), format: h.format.WithAttrs(attrs), ship: h.ship}
}

func (h agentLogTee) WithGroup(name string) slog.Handler {
	return agentLogTee{next: h.next.WithGroup(name), format: h.format.WithGroup(name), ship: h.ship}
}

// installAgentLogTee makes the process logger keep WARN and ERROR lines for shipping and
// returns the shipper and a function that restores the previous logger. Without
// SEMA_LOG_FORMAT=json it writes text to stderr itself: wrapping slog's default handler and
// installing it would loop through the log package.
func installAgentLogTee() (*agentLogShipper, func()) {
	previous := slog.Default()
	base := previous.Handler()
	if os.Getenv("SEMA_LOG_FORMAT") != "json" {
		base = slog.NewTextHandler(os.Stderr, nil)
	}
	ship := newAgentLogShipper()
	slog.SetDefault(slog.New(newAgentLogTee(base, ship)))
	return ship, func() { slog.SetDefault(previous) }
}

// shipAgentLog runs the shipper until the returned stop is called, then sends what is left
// within a short bound.
func shipAgentLog(ship *agentLogShipper, send agentLogSend) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ship.run(ctx, send, agentLogEvery)
	}()
	return func() {
		cancel()
		<-done
		final, release := context.WithTimeout(context.Background(), agentLogFinalFlush)
		defer release()
		ship.flush(final, send)
	}
}
