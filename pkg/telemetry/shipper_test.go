package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type memSource struct {
	mu       sync.Mutex
	events   []appdir.Event
	shipped  map[int64]bool
	quarant  map[int64]string
	markErr  error
	prunes   int
	readErrs int
}

func newMemSource(n int) *memSource {
	s := &memSource{shipped: map[int64]bool{}, quarant: map[int64]string{}}
	for i := 1; i <= n; i++ {
		s.events = append(s.events, appdir.Event{ID: int64(i), Kind: "session.ended", Subject: "s"})
	}
	return s
}

func (m *memSource) UnshippedEvents(_ context.Context, limit int) ([]appdir.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErrs > 0 {
		m.readErrs--
		return nil, errors.New("postgres down")
	}
	var out []appdir.Event
	for _, e := range m.events {
		if _, q := m.quarant[e.ID]; !m.shipped[e.ID] && !q && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *memSource) MarkEventsShipped(_ context.Context, ids []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.markErr != nil {
		err := m.markErr
		m.markErr = nil
		return err
	}
	for _, id := range ids {
		m.shipped[id] = true
	}
	return nil
}

func (m *memSource) QuarantineEvent(_ context.Context, id int64, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quarant[id] = reason
	return nil
}

func (m *memSource) PruneEvents(context.Context, time.Duration, time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prunes++
	return 0, nil
}

func (m *memSource) unshipped() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events) - len(m.shipped) - len(m.quarant)
}

// memSink keeps every inserted row, duplicates included, like the raw table before a merge.
type memSink struct {
	mu        sync.Mutex
	rows      []int64
	failUntil time.Time
	schemaErr int
	poison    map[int64]bool // rows the sink refuses as bad data
	refuseAll bool           // every insert refused as bad data (a fault of ours, not the data's)
	downAfter int            // after this many accepted inserts the sink goes down (0: never)
	inserts   int
	pingDown  bool
}

func (m *memSink) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pingDown || (m.downAfter > 0 && m.inserts >= m.downAfter) {
		return errors.New("clickhouse down")
	}
	return nil
}

func (m *memSink) EnsureSchema(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.schemaErr > 0 {
		m.schemaErr--
		return errors.New("clickhouse down")
	}
	return nil
}

func (m *memSink) Insert(_ context.Context, events []appdir.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Now().Before(m.failUntil) || (m.downAfter > 0 && m.inserts >= m.downAfter) {
		return errors.New("clickhouse down")
	}
	for _, e := range events {
		if m.refuseAll || m.poison[e.ID] {
			return &Error{Status: 400, Code: "41", Text: "Cannot parse datetime"}
		}
	}
	m.inserts++
	for _, e := range events {
		m.rows = append(m.rows, e.ID)
	}
	return nil
}

func (m *memSink) distinct() (rows, distinct int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[int64]bool{}
	for _, id := range m.rows {
		seen[id] = true
	}
	return len(m.rows), len(seen)
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestShipOnceMarksOnlyAfterTheSinkHasTheBatch(t *testing.T) {
	src, sink := newMemSource(5), &memSink{failUntil: time.Now().Add(time.Hour)}
	s := &Shipper{Source: src, Sink: sink, Batch: 3, Logger: quiet()}
	if n, err := s.ShipOnce(context.Background()); err == nil || n != 0 || src.unshipped() != 5 {
		t.Fatalf("sink down: shipped %d err %v unshipped %d", n, err, src.unshipped())
	}
	sink.failUntil = time.Time{}
	if n, err := s.ShipOnce(context.Background()); err != nil || n != 3 || src.unshipped() != 2 {
		t.Fatalf("batch: %d %v %d", n, err, src.unshipped())
	}
}

func TestAFailedMarkResendsAndTheSinkCountsEachEventOnce(t *testing.T) {
	src, sink := newMemSource(4), &memSink{}
	src.markErr = errors.New("postgres blip")
	s := &Shipper{Source: src, Sink: sink, Batch: 10, Logger: quiet()}
	if _, err := s.ShipOnce(context.Background()); err == nil {
		t.Fatal("mark failure not reported")
	}
	if n, err := s.ShipOnce(context.Background()); err != nil || n != 4 {
		t.Fatalf("resend %d %v", n, err)
	}
	rows, distinct := sink.distinct()
	if rows != 8 || distinct != 4 || src.unshipped() != 0 {
		t.Fatalf("rows %d distinct %d unshipped %d", rows, distinct, src.unshipped())
	}
}

func TestRunRidesOutASinkOutageWithoutLosingEvents(t *testing.T) {
	src := newMemSource(1200)
	src.readErrs = 1
	sink := &memSink{failUntil: time.Now().Add(150 * time.Millisecond), schemaErr: 2}
	s := &Shipper{Source: src, Sink: sink, Batch: 500, Idle: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Logger: quiet()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for src.unshipped() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop with its context")
	}
	if _, distinct := sink.distinct(); distinct != 1200 || src.unshipped() != 0 {
		t.Fatalf("distinct %d unshipped %d", distinct, src.unshipped())
	}
	if src.prunes == 0 {
		t.Fatal("Run never pruned")
	}
}

func TestRunWithoutASinkOnlyPrunes(t *testing.T) {
	src := newMemSource(3)
	s := &Shipper{Source: src, Idle: time.Millisecond, PruneEvery: time.Millisecond, Logger: quiet()}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	if src.unshipped() != 3 || src.prunes < 2 {
		t.Fatalf("unshipped %d prunes %d", src.unshipped(), src.prunes)
	}
}

func TestAPoisonRowIsQuarantinedAndTheRestShip(t *testing.T) {
	src, sink := newMemSource(6), &memSink{poison: map[int64]bool{3: true, 5: true}}
	s := &Shipper{Source: src, Sink: sink, Batch: 10, Logger: quiet()}
	if n, err := s.ShipOnce(context.Background()); err != nil || n != 4 {
		t.Fatalf("shipped %d %v", n, err)
	}
	if len(src.quarant) != 2 || src.quarant[3] == "" || src.quarant[5] == "" || src.unshipped() != 0 {
		t.Fatalf("quarantined %v unshipped %d", src.quarant, src.unshipped())
	}
	if _, distinct := sink.distinct(); distinct != 4 {
		t.Fatalf("sink has %d events", distinct)
	}
}

func TestAWhollyRefusedBatchSetsNothingAside(t *testing.T) {
	src, sink := newMemSource(3), &memSink{refuseAll: true}
	s := &Shipper{Source: src, Sink: sink, Batch: 10, Logger: quiet()}
	if _, err := s.ShipOnce(context.Background()); err == nil || !Rejected(err) {
		t.Fatalf("err %v", err)
	}
	if len(src.quarant) != 0 || src.unshipped() != 3 {
		t.Fatalf("quarantined %v", src.quarant)
	}
}

func TestAnOutageIsNeverMistakenForBadData(t *testing.T) {
	// Refused as bad data, but the sink does not answer a ping: wait, set nothing aside.
	src, sink := newMemSource(2), &memSink{poison: map[int64]bool{1: true}, pingDown: true}
	s := &Shipper{Source: src, Sink: sink, Batch: 10, Logger: quiet()}
	if _, err := s.ShipOnce(context.Background()); err == nil || len(src.quarant) != 0 || src.unshipped() != 2 {
		t.Fatalf("err %v quarantined %v", err, src.quarant)
	}
	// The sink goes down part way through the row-by-row pass: keep what landed, stop there.
	src, sink = newMemSource(5), &memSink{poison: map[int64]bool{1: true}, downAfter: 2}
	s = &Shipper{Source: src, Sink: sink, Batch: 10, Logger: quiet()}
	n, err := s.ShipOnce(context.Background())
	if err == nil || n != 2 || len(src.quarant) != 0 || src.unshipped() != 3 {
		t.Fatalf("shipped %d err %v quarantined %v unshipped %d", n, err, src.quarant, src.unshipped())
	}
}
