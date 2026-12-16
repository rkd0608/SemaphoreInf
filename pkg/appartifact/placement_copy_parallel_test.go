package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func partData(part int) []byte { return []byte(fmt.Sprintf("part-%03d|", part)) }

func TestCopyPartsHashesInOrderWhatFinishesOutOfOrder(t *testing.T) {
	const n, width = 40, 8
	var inFlight, peak atomic.Int32
	fetch := func(_ context.Context, part int) ([]byte, error) { return partData(part), nil }
	upload := func(_ context.Context, part int, data []byte) (string, error) {
		now := inFlight.Add(1)
		for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
		}
		time.Sleep(time.Duration(rand.IntN(3)) * time.Millisecond) // finish out of order
		inFlight.Add(-1)
		return fmt.Sprintf("v%d", part), nil
	}
	sum := sha256.New()
	versions, err := copyParts(t.Context(), n, width, false, fetch, upload, sum)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.New()
	for part := range n {
		want.Write(partData(part))
		if versions[part] != fmt.Sprintf("v%d", part) {
			t.Fatalf("version %d = %q", part, versions[part])
		}
	}
	if string(sum.Sum(nil)) != string(want.Sum(nil)) {
		t.Fatal("file hash is not over the parts in order")
	}
	if p := peak.Load(); p < 2 || p > width {
		t.Fatalf("peak parts in flight = %d, want 2..%d", p, width)
	}
}

func TestCopyPartsStopsOnFirstFailure(t *testing.T) {
	boom := errors.New("placement refused part")
	var started atomic.Int32
	fetch := func(_ context.Context, part int) ([]byte, error) { return partData(part), nil }
	upload := func(ctx context.Context, part int, _ []byte) (string, error) {
		started.Add(1)
		if part == 3 {
			return "", boom
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(5 * time.Millisecond):
			return "v", nil
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := copyParts(t.Context(), 1000, 4, false, fetch, upload, sha256.New())
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want the upload failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("copy hung after a failure")
	}
	if started.Load() >= 1000 {
		t.Fatal("copy kept uploading after the failure")
	}
}

func TestCopyPartsSequentialFetchIsInOrder(t *testing.T) {
	var mu sync.Mutex
	var order []int
	fetch := func(_ context.Context, part int) ([]byte, error) {
		mu.Lock()
		order = append(order, part)
		mu.Unlock()
		return partData(part), nil
	}
	upload := func(_ context.Context, part int, _ []byte) (string, error) {
		time.Sleep(time.Duration(rand.IntN(2)) * time.Millisecond)
		return "v", nil
	}
	if _, err := copyParts(t.Context(), 20, 4, true, fetch, upload, sha256.New()); err != nil {
		t.Fatal(err)
	}
	for i, part := range order {
		if part != i {
			t.Fatalf("fetch order %v", order)
		}
	}
}
