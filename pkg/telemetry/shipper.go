package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Source is the PostgreSQL outbox.
type Source interface {
	UnshippedEvents(ctx context.Context, limit int) ([]appdir.Event, error)
	MarkEventsShipped(ctx context.Context, ids []int64) error
	QuarantineEvent(ctx context.Context, id int64, reason string) error
	PruneEvents(ctx context.Context, keep, keepUnshipped time.Duration) (int64, error)
}

// Sink is the time-series store.
type Sink interface {
	EnsureSchema(ctx context.Context) error
	Insert(ctx context.Context, events []appdir.Event) error
	Ping(ctx context.Context) error
}

// RejectedFunc reports whether an insert error means the sink refused the data itself rather
// than being down. The ClickHouse sink's is Rejected.
type RejectedFunc func(error) bool

// Shipper copies outbox events to the sink: insert a batch, then mark it shipped. A crash
// between the two re-sends the batch, which the sink folds into the rows it has (ADR-101). With
// no sink it only prunes, so the outbox stays bounded.
type Shipper struct {
	Source Source
	Sink   Sink // nil: prune only
	Batch  int
	// Idle is the wait when the outbox is empty; failures back off from it to MaxBackoff.
	Idle, MaxBackoff time.Duration
	// Keep is how long shipped events stay for the live stream; KeepUnshipped bounds the rest.
	Keep, KeepUnshipped time.Duration
	PruneEvery          time.Duration
	Logger              *slog.Logger
	// Rejected classifies insert errors; nil uses Rejected (ClickHouse's HTTP 400).
	Rejected RejectedFunc
}

func (s *Shipper) defaults() {
	if s.Batch <= 0 {
		s.Batch = 500
	}
	if s.Idle <= 0 {
		s.Idle = time.Second
	}
	if s.MaxBackoff <= 0 {
		s.MaxBackoff = 30 * time.Second
	}
	if s.Keep <= 0 {
		s.Keep = 7 * 24 * time.Hour
	}
	if s.KeepUnshipped <= 0 {
		s.KeepUnshipped = 30 * 24 * time.Hour
	}
	if s.PruneEvery <= 0 {
		s.PruneEvery = 10 * time.Minute
	}
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.Rejected == nil {
		s.Rejected = Rejected
	}
}

// ShipOnce copies one batch and reports how many events it shipped. If the sink refuses a batch
// while it is up, the batch is retried row by row, and a row the sink refuses as bad data on its
// own is quarantined, unless every row of a larger batch is refused (then the fault is ours or
// the sink's, not the data's, and nothing is set aside).
func (s *Shipper) ShipOnce(ctx context.Context) (int, error) {
	s.defaults()
	if s.Sink == nil {
		return 0, nil
	}
	events, err := s.Source.UnshippedEvents(ctx, s.Batch)
	if err != nil || len(events) == 0 {
		return 0, err
	}
	err = s.Sink.Insert(ctx, events)
	if err == nil {
		return s.mark(ctx, events)
	}
	if !s.Rejected(err) || s.Sink.Ping(ctx) != nil {
		return 0, err // down or misconfigured: retry the whole batch later
	}
	return s.shipRowByRow(ctx, events)
}

func (s *Shipper) shipRowByRow(ctx context.Context, events []appdir.Event) (int, error) {
	type refusal struct {
		event appdir.Event
		err   error
	}
	var shipped []appdir.Event
	var refused []refusal
	for _, e := range events {
		err := s.Sink.Insert(ctx, []appdir.Event{e})
		switch {
		case err == nil:
			shipped = append(shipped, e)
		case s.Rejected(err):
			refused = append(refused, refusal{e, err})
		default:
			n, markErr := s.mark(ctx, shipped)
			return n, errors.Join(err, markErr)
		}
	}
	n, err := s.mark(ctx, shipped)
	if err != nil {
		return n, err
	}
	if len(refused) == len(events) && len(events) > 1 {
		return n, fmt.Errorf("every event in the batch was refused: %w", refused[0].err)
	}
	for _, r := range refused {
		s.Logger.Error("event refused by the time-series store; quarantined", "event_id", r.event.ID, "kind", r.event.Kind, "error", r.err)
		if err := s.Source.QuarantineEvent(ctx, r.event.ID, r.err.Error()); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (s *Shipper) mark(ctx context.Context, events []appdir.Event) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	ids := make([]int64, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	if err := s.Source.MarkEventsShipped(ctx, ids); err != nil {
		return 0, err // the next pass re-sends; the sink folds the duplicates
	}
	return len(events), nil
}

// Run ships until ctx ends. A full batch ships the next at once; failures back off.
func (s *Shipper) Run(ctx context.Context) {
	s.defaults()
	schemaReady := s.Sink == nil
	wait, lastPrune := s.Idle, time.Time{}
	for {
		if time.Since(lastPrune) >= s.PruneEvery {
			if n, err := s.Source.PruneEvents(ctx, s.Keep, s.KeepUnshipped); err != nil && ctx.Err() == nil {
				s.Logger.Warn("event outbox prune failed", "error", err)
			} else if n > 0 {
				s.Logger.Info("event outbox pruned", "events", n)
			}
			lastPrune = time.Now()
		}
		var shipped int
		var err error
		if !schemaReady {
			if err = s.Sink.EnsureSchema(ctx); err == nil {
				schemaReady = true
			}
		}
		if schemaReady {
			shipped, err = s.ShipOnce(ctx)
		}
		switch {
		case err != nil:
			if ctx.Err() == nil {
				s.Logger.Warn("event shipping failed; retrying", "error", err, "in", wait)
			}
			wait = min(wait*2, s.MaxBackoff)
		case shipped == s.Batch:
			wait = 0
		default:
			wait = s.Idle
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait == 0 {
			wait = s.Idle
		}
	}
}
