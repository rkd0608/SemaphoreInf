package appdir

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Followed app output on the worker (ADR-103, P22-A6): each live replica's output is read line
// by line, queued with a bound, and sent in numbered batches that are retried until stored.

// FollowFunc follows a replica's output from since until ctx ends or the process stops,
// passing each line with the process incarnation that wrote it.
type FollowFunc func(ctx context.Context, replica appcontrol.ManagedReplica, since time.Time, emit func(incarnation string, line LogLine)) error

type outputTiming struct {
	flush, retry, offPause, restart time.Duration
	attempts, queue                 int
}

var defaultOutputTiming = outputTiming{
	flush: 500 * time.Millisecond, retry: 500 * time.Millisecond, offPause: time.Minute,
	restart: time.Second, attempts: 5, queue: 2000,
}

type queuedLine struct {
	incarnation string
	line        LogLine
}

// outputFollower follows one replica.
type outputFollower struct {
	replicaID string
	dir       LogBatchDirectory
	member    Member
	timing    outputTiming
	log       *slog.Logger

	mu       sync.Mutex
	queue    []queuedLine
	dropped  int
	offUntil time.Time
	lastInc  string
	seq      map[string]int64
}

func (f *outputFollower) emit(incarnation string, line LogLine) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if time.Now().Before(f.offUntil) {
		return // collection is off for this app: not lost, never collected
	}
	if len(f.queue) >= f.timing.queue {
		f.dropped++
		return
	}
	f.queue = append(f.queue, queuedLine{incarnation, line})
}

// next takes the next batch: one incarnation, at most MaxLogBatchLines and MaxLogBatchBytes,
// with the dropped count so far. ok is false when there is nothing to send.
func (f *outputFollower) next() (LogBatch, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) == 0 && (f.dropped == 0 || f.lastInc == "") {
		return LogBatch{}, false
	}
	inc := f.lastInc
	if len(f.queue) > 0 {
		inc = f.queue[0].incarnation
	}
	b := LogBatch{ReplicaID: f.replicaID, Incarnation: inc, Dropped: f.dropped}
	size, n := 0, 0
	for n < len(f.queue) && n < MaxLogBatchLines && f.queue[n].incarnation == inc {
		text := f.queue[n].line.Text
		if len(text) > MaxLogLineBytes {
			text = text[:MaxLogLineBytes]
		}
		if n > 0 && size+len(text) > MaxLogBatchBytes {
			break
		}
		line := f.queue[n].line
		line.Text = text
		b.Lines = append(b.Lines, line)
		size += len(text)
		n++
	}
	f.queue = f.queue[n:]
	f.dropped = 0
	f.lastInc = inc
	f.seq[inc]++
	b.Seq = f.seq[inc]
	return b, true
}

// requeueLost records a batch that could not be stored as lost lines in the next one.
func (f *outputFollower) requeueLost(b LogBatch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped += len(b.Lines) + b.Dropped
}

func (f *outputFollower) turnedOff() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offUntil = time.Now().Add(f.timing.offPause)
	f.queue, f.dropped = nil, 0
}

// send delivers one batch, retrying the same number. It reports whether to keep going.
func (f *outputFollower) send(ctx context.Context, b LogBatch) bool {
	wait := f.timing.retry
	for attempt := 1; ; attempt++ {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := f.dir.PutLogBatch(call, f.member, b)
		cancel()
		switch {
		case err == nil && res.Off:
			f.turnedOff()
			return true
		case err == nil:
			return true
		case errors.Is(err, ErrFenced) || ctx.Err() != nil:
			return false
		case errors.Is(err, ErrInvalid) || attempt >= f.timing.attempts:
			f.log.Warn("app output batch not stored; counted as lost", "replica", f.replicaID, "lines", len(b.Lines), "error", err)
			f.requeueLost(b)
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (f *outputFollower) sendLoop(ctx context.Context) {
	ticker := time.NewTicker(f.timing.flush)
	defer ticker.Stop()
	for {
		for {
			b, ok := f.next()
			if !ok {
				break
			}
			if !f.send(ctx, b) {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// readLoop follows output, restarting after the process stops, from the last line seen so a
// restart does not repeat lines.
func (f *outputFollower) readLoop(ctx context.Context, replica appcontrol.ManagedReplica, follow FollowFunc) {
	var since time.Time
	for ctx.Err() == nil {
		err := follow(ctx, replica, since, func(inc string, line LogLine) {
			if !since.IsZero() && !line.At.After(since) {
				return
			}
			since = line.At
			f.emit(inc, line)
		})
		if err != nil && ctx.Err() == nil {
			f.log.Debug("app output follow ended", "replica", f.replicaID, "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(f.timing.restart):
		}
	}
}

// outputFollowers keeps one follower per live replica.
type outputFollowers struct {
	dir     LogBatchDirectory
	member  Member
	follow  FollowFunc
	timing  outputTiming
	log     *slog.Logger
	running map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func newOutputFollowers(dir LogBatchDirectory, member Member, follow FollowFunc, log *slog.Logger) *outputFollowers {
	return &outputFollowers{dir: dir, member: member, follow: follow, timing: defaultOutputTiming, log: log, running: map[string]context.CancelFunc{}}
}

// reconcile starts followers for new replicas and stops those for replicas that are gone.
func (o *outputFollowers) reconcile(ctx context.Context, live map[string]appcontrol.ManagedReplica) {
	for id, stop := range o.running {
		if _, ok := live[id]; !ok {
			stop()
			delete(o.running, id)
		}
	}
	for id, replica := range live {
		if _, ok := o.running[id]; ok {
			continue
		}
		fctx, stop := context.WithCancel(ctx)
		o.running[id] = stop
		f := &outputFollower{replicaID: id, dir: o.dir, member: o.member, timing: o.timing, log: o.log, seq: map[string]int64{}}
		o.wg.Add(2)
		go func() { defer o.wg.Done(); f.readLoop(fctx, replica, o.follow) }()
		go func() { defer o.wg.Done(); f.sendLoop(fctx) }()
	}
}

// stop ends every follower and waits for them.
func (o *outputFollowers) stop() {
	for id, stop := range o.running {
		stop()
		delete(o.running, id)
	}
	o.wg.Wait()
}
