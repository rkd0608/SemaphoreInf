package appdir

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestAdmissionLimiterCapsConcurrentCalls(t *testing.T) {
	l := newAdmissionLimiter(3, 100)
	var running, peak atomic.Int64
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, err := l.acquire(context.Background(), true, time.Now().Add(5*time.Second))
			if err != nil {
				t.Error(err)
				return
			}
			now := running.Add(1)
			for {
				p := peak.Load()
				if now <= p || peak.CompareAndSwap(p, now) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			running.Add(-1)
			done()
		}()
	}
	wg.Wait()
	if peak.Load() > 3 {
		t.Fatalf("%d admission calls ran at once, cap 3", peak.Load())
	}
}

func TestAdmissionLimiterShedsOnlyNewArrivalsWhenTheQueueIsFull(t *testing.T) {
	l := newAdmissionLimiter(1, 1)
	hold, err := l.acquire(context.Background(), true, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	queued := make(chan error, 1)
	go func() {
		done, err := l.acquire(context.Background(), true, time.Now().Add(5*time.Second))
		if err == nil {
			done()
		}
		queued <- err
	}()
	for l.queued.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	if _, err := l.acquire(context.Background(), true, time.Now().Add(time.Second)); !errors.Is(err, appcontrol.ErrOverloaded) {
		t.Fatalf("new arrival with a full queue: %v, want ErrOverloaded", err)
	}
	if l.shed.Load() != 1 {
		t.Fatalf("shed count %d, want 1", l.shed.Load())
	}
	// A session already waiting in line re-polls past the full queue and is not shed.
	waiting := make(chan error, 1)
	go func() {
		done, err := l.acquire(context.Background(), false, time.Now().Add(5*time.Second))
		if err == nil {
			done()
		}
		waiting <- err
	}()
	time.Sleep(20 * time.Millisecond)
	hold()
	if err := <-queued; err != nil {
		t.Fatalf("queued arrival: %v", err)
	}
	if err := <-waiting; err != nil {
		t.Fatalf("waiting session was refused: %v", err)
	}
}

func TestAdmissionLimiterWaitEndsAtItsLimit(t *testing.T) {
	l := newAdmissionLimiter(1, 10)
	hold, _ := l.acquire(context.Background(), true, time.Time{})
	defer hold()
	began := time.Now()
	if _, err := l.acquire(context.Background(), true, time.Now().Add(30*time.Millisecond)); !errors.Is(err, errAdmissionSlotTimeout) {
		t.Fatalf("timed out wait: %v", err)
	}
	if time.Since(began) > time.Second {
		t.Fatal("the wait outlived its limit")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.acquire(ctx, false, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
	if l.queued.Load() != 0 {
		t.Fatalf("queue count leaked: %d", l.queued.Load())
	}
}

func TestAdmissionLimitsDefaults(t *testing.T) {
	if c, q := admissionLimits(GatewayConfig{}); c != 1 || q != defaultQueuePerSlot {
		t.Fatalf("no store: %d, %d", c, q)
	}
	if c, q := admissionLimits(GatewayConfig{AdmissionConcurrency: 4, AdmissionQueue: 9}); c != 4 || q != 9 {
		t.Fatalf("configured: %d, %d", c, q)
	}
}

func TestAdmissionLimiterBurstReservesQueueAtomicallyAndCleansCancellation(t *testing.T) {
	for range 10 {
		l := newAdmissionLimiter(1, 4)
		hold, err := l.acquire(t.Context(), true, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		start := make(chan struct{})
		done := make(chan error, 64)
		var peak atomic.Int64
		var callers sync.WaitGroup
		for range 64 {
			callers.Add(1)
			go func() {
				defer callers.Done()
				<-start
				release, err := l.acquire(ctx, true, time.Time{})
				if err == nil {
					release()
				}
				done <- err
			}()
		}
		close(start)
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			now := l.queued.Load()
			if now > peak.Load() {
				peak.Store(now)
			}
			if len(done) >= 60 && now == 4 {
				break
			}
			time.Sleep(time.Microsecond)
		}
		cancel()
		callers.Wait()
		close(done)
		hold()
		if peak.Load() > 4 {
			t.Fatalf("burst exceeded queue cap: %d", peak.Load())
		}
		canceled, shed := 0, 0
		for err := range done {
			switch {
			case errors.Is(err, context.Canceled):
				canceled++
			case errors.Is(err, appcontrol.ErrOverloaded):
				shed++
			default:
				t.Fatalf("unexpected burst outcome: %v", err)
			}
		}
		if canceled != 4 || shed != 60 || l.queued.Load() != 0 {
			t.Fatalf("queue reservation/cleanup: canceled=%d shed=%d queued=%d", canceled, shed, l.queued.Load())
		}
		release, err := l.acquire(t.Context(), true, time.Time{})
		if err != nil {
			t.Fatal("slot leaked", err)
		}
		release()
	}
}
