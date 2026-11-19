package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type fakeBatchDir struct {
	mu      sync.Mutex
	got     []LogBatch
	fail    int
	off     bool
	invalid bool
}

func (d *fakeBatchDir) PutLogBatch(ctx context.Context, _ Member, b LogBatch) (LogBatchResult, error) {
	if err := ctx.Err(); err != nil {
		return LogBatchResult{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.invalid:
		return LogBatchResult{}, ErrInvalid
	case d.fail > 0:
		d.fail--
		return LogBatchResult{}, errors.New("api unreachable")
	case d.off:
		return LogBatchResult{Off: true}, nil
	}
	d.got = append(d.got, b)
	return LogBatchResult{}, nil
}

func (d *fakeBatchDir) batches() []LogBatch {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]LogBatch(nil), d.got...)
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

var fastOutput = outputTiming{flush: 2 * time.Millisecond, retry: time.Millisecond, offPause: time.Hour, restart: 2 * time.Millisecond, attempts: 3, queue: 2000}

func newTestFollower(dir LogBatchDirectory) *outputFollower {
	return &outputFollower{replicaID: "r1", dir: dir, timing: fastOutput, log: quietLog(), seq: map[string]int64{}}
}

func line(i int) LogLine {
	return LogLine{At: time.Unix(1_700_000_000, int64(i)), Stream: "stdout", Text: fmt.Sprintf("line %d", i)}
}

func drain(t *testing.T, f *outputFollower) {
	t.Helper()
	for {
		b, ok := f.next()
		if !ok {
			return
		}
		if !f.send(context.Background(), b) {
			t.Fatal("send stopped")
		}
	}
}

func TestFollowerBatchesWithinBoundsInOrder(t *testing.T) {
	dir := &fakeBatchDir{}
	f := newTestFollower(dir)
	for i := range 600 {
		f.emit("c1", line(i))
	}
	big := strings.Repeat("x", 20<<10)
	for range 6 {
		f.emit("c1", LogLine{At: time.Now(), Stream: "stderr", Text: big}) // cut to 8 KiB each
	}
	drain(t, f)
	got := dir.batches()
	n := 0
	for i, b := range got {
		size := 0
		for _, l := range b.Lines {
			size += len(l.Text)
		}
		if b.Seq != int64(i+1) || len(b.Lines) > MaxLogBatchLines || size > MaxLogBatchBytes || b.Incarnation != "c1" {
			t.Fatalf("batch %d: seq %d lines %d bytes %d", i, b.Seq, len(b.Lines), size)
		}
		for _, l := range b.Lines {
			if n < 600 && l.Text != fmt.Sprintf("line %d", n) {
				t.Fatalf("order: got %q at %d", l.Text, n)
			}
			n++
		}
	}
	if n != 606 {
		t.Fatalf("delivered %d lines", n)
	}
}

func TestFollowerCountsWhatItCannotKeep(t *testing.T) {
	dir := &fakeBatchDir{}
	f := newTestFollower(dir)
	for i := range 2500 { // the queue holds 2,000
		f.emit("c1", line(i))
	}
	drain(t, f)
	lines, dropped := 0, 0
	for _, b := range dir.batches() {
		lines += len(b.Lines)
		dropped += b.Dropped
	}
	if lines != 2000 || dropped != 500 {
		t.Fatalf("kept %d dropped %d", lines, dropped)
	}
	// A batch the API never takes is counted as lost in the next one.
	dir.fail = 100
	f.emit("c1", line(1))
	f.emit("c1", line(2))
	b, _ := f.next()
	f.send(context.Background(), b)
	dir.fail = 0
	f.emit("c1", line(3))
	drain(t, f)
	last := dir.batches()[len(dir.batches())-1]
	if last.Dropped != 2 || len(last.Lines) != 1 || last.Seq != b.Seq+1 {
		t.Fatalf("after a lost batch: %+v", last)
	}
	// A batch the API refuses as invalid is not retried.
	dir.invalid = true
	f.emit("c1", line(4))
	b, _ = f.next()
	if !f.send(context.Background(), b) {
		t.Fatal("invalid batch stopped the follower")
	}
	if f.dropped != 1 {
		t.Fatalf("invalid batch not counted: %d", f.dropped)
	}
}

func TestFollowerRetriesTheSameNumberAndStartsOverPerIncarnation(t *testing.T) {
	dir := &fakeBatchDir{fail: 2}
	f := newTestFollower(dir)
	f.emit("c1", line(1))
	f.emit("c2", line(2)) // the process restarted
	f.emit("c2", line(3))
	drain(t, f)
	got := dir.batches()
	if len(got) != 2 || got[0].Incarnation != "c1" || got[0].Seq != 1 || got[1].Incarnation != "c2" || got[1].Seq != 1 || len(got[1].Lines) != 2 {
		t.Fatalf("batches %+v", got)
	}
}

func TestFollowerPausesWhileOutputIsOff(t *testing.T) {
	dir := &fakeBatchDir{off: true}
	f := newTestFollower(dir)
	f.emit("c1", line(1))
	f.emit("c1", line(2))
	drain(t, f)
	f.emit("c1", line(3)) // during the pause: never collected, not lost
	if b, ok := f.next(); ok {
		t.Fatalf("collected while off: %+v", b)
	}
}

func TestFollowerReadsAgainWithoutRepeatingAndStopsWithItsReplica(t *testing.T) {
	dir := &fakeBatchDir{}
	var calls sync.Map
	follow := func(ctx context.Context, _ appcontrol.ManagedReplica, since time.Time, emit func(string, LogLine)) error {
		n, _ := calls.LoadOrStore("n", new(int))
		*n.(*int)++
		// The runtime replays from "since" inclusively, as docker logs --since does.
		for i := 1; i <= 3; i++ {
			if l := line(i); since.IsZero() || !l.At.Before(since) {
				emit("c1", l)
			}
		}
		if *n.(*int) >= 2 {
			emit("c1", line(4))
			<-ctx.Done()
		}
		return nil
	}
	o := newOutputFollowers(dir, Member{ID: "a"}, follow, quietLog())
	o.timing = fastOutput
	ctx := t.Context()
	o.reconcile(ctx, map[string]appcontrol.ManagedReplica{"r1": nil})
	deadline := time.Now().Add(2 * time.Second)
	var texts []string
	for time.Now().Before(deadline) {
		texts = texts[:0]
		for _, b := range dir.batches() {
			for _, l := range b.Lines {
				texts = append(texts, l.Text)
			}
		}
		if len(texts) >= 4 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if strings.Join(texts, ",") != "line 1,line 2,line 3,line 4" {
		t.Fatalf("lines %v", texts)
	}
	o.reconcile(ctx, map[string]appcontrol.ManagedReplica{}) // the replica is gone
	if len(o.running) != 0 {
		t.Fatal("follower kept running for a gone replica")
	}
	o.stop()
}
