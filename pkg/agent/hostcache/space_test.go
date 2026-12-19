package hostcache

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestNoSpaceEvictsNothing(t *testing.T) {
	ctx := context.Background()
	t.Run("free space unreadable", func(t *testing.T) {
		c, _ := newCache(t, 1000)
		put(t, c, KindWeights, "a", 900)
		c.cfg.MinFreeBytes = 1
		c.cfg.FreeBytes = func(string) (int64, error) { return 0, errors.New("statfs failed") }
		if _, err := c.Reserve(ctx, KindWeights, "b", 200); !errors.Is(err, ErrNoSpace) {
			t.Fatalf("reserve: %v", err)
		}
		if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"a"}) {
			t.Errorf("evicted on unreadable free space: %v", got)
		}
	})
	t.Run("eviction cannot make room", func(t *testing.T) {
		c, _ := newCache(t, 1000)
		put(t, c, KindWeights, "a", 300)
		put(t, c, KindWeights, "pinned", 600)
		_, release, err := c.Acquire(KindWeights, "pinned")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := c.Reserve(ctx, KindWeights, "b", 500); !errors.Is(err, ErrNoSpace) {
			t.Fatalf("reserve: %v", err)
		}
		if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"a", "pinned"}) {
			t.Errorf("evicted though it could not help: %v", got)
		}
	})
}

func TestOpenReservationsCountAgainstFreeSpace(t *testing.T) {
	c, err := Open(Config{Root: t.TempDir(), MaxBytes: 10_000, MinFreeBytes: 100,
		FreeBytes: func(string) (int64, error) { return 1000, nil }})
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Reserve(context.Background(), KindWeights, "a", 500)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is written yet, so the filesystem still reports 1000 free; 500 is spoken for.
	if _, err := c.Reserve(context.Background(), KindWeights, "b", 500); !errors.Is(err, ErrNoSpace) {
		t.Errorf("second reservation overcommitted the disk: %v", err)
	}
	if got := c.Stats().UsedBytes; got != 500 {
		t.Errorf("open reservation not counted: used %d", got)
	}
	first.Abort()
	if _, err := c.Reserve(context.Background(), KindWeights, "b", 500); err != nil {
		t.Errorf("released reservation still counted: %v", err)
	}
}

func TestWritersAreBoundedToTheirReservation(t *testing.T) {
	c, _ := newCache(t, 1000)
	s, err := c.Reserve(context.Background(), KindSnapshot, "snap", 100)
	if err != nil {
		t.Fatal(err)
	}
	w1, err := s.Create("pages/1.img")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := w1.Write(make([]byte, 60)); n != 60 || err != nil {
		t.Fatalf("write within reservation: %d %v", n, err)
	}
	w2, err := s.Create("pages/2.img")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w2.Write(make([]byte, 41)); !errors.Is(err, ErrNoSpace) {
		t.Errorf("write past the reservation: %v", err)
	}
	if n, err := w2.Write(make([]byte, 40)); n != 40 || err != nil {
		t.Errorf("write up to the reservation: %d %v", n, err)
	}
	_ = w1.Close()
	_ = w2.Close()
	if _, err := s.Create("../escape"); err == nil {
		t.Error("a file outside the staging directory was created")
	}
	if e, err := s.Commit(); err != nil || e.Bytes != 100 {
		t.Errorf("commit %+v %v", e, err)
	}
	if _, err := s.Create("late"); err == nil {
		t.Error("create after commit")
	}
}

func TestEvictionSkipsUnevictableAndRunsOutsideTheLock(t *testing.T) {
	ctx := context.Background()
	t.Run("no external evictor", func(t *testing.T) {
		c, _ := newCache(t, 1000)
		if _, err := c.Record(ctx, KindImage, "img", 400); err != nil {
			t.Fatal(err)
		}
		put(t, c, KindWeights, "w", 400)
		put(t, c, KindWeights, "new", 500) // the older image cannot go, so the weights do
		if got := c.Holdings(KindImage); !slices.Equal(got, []string{"img"}) {
			t.Errorf("images %v", got)
		}
		if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"new"}) {
			t.Errorf("weights %v", got)
		}
	})
	t.Run("evictor may use the cache", func(t *testing.T) {
		clk := &clock{t: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
		var c *Cache
		var during Stats
		c, err := Open(Config{Root: t.TempDir(), MaxBytes: 1000, Now: clk.now, EvictExternal: func(context.Context, Entry) error {
			during = c.Stats()                                        // deadlocks if the lock is held
			if _, _, err := c.Acquire(KindImage, "img"); err == nil { // a victim is no longer handed out
				t.Error("evicting entry acquired")
			}
			return nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Record(ctx, KindImage, "img", 600); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			put(t, c, KindWeights, "w", 500)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("eviction held the cache lock while calling the evictor")
		}
		if during.UsedBytes != 1100 {
			t.Errorf("stats during eviction %+v", during)
		}
	})
	t.Run("failed eviction keeps the entry and the claim is returned", func(t *testing.T) {
		clk := &clock{t: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
		c, err := Open(Config{Root: t.TempDir(), MaxBytes: 1000, Now: clk.now,
			EvictExternal: func(context.Context, Entry) error { return errors.New("image in use") }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Record(ctx, KindImage, "img", 600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Reserve(ctx, KindWeights, "w", 500); err == nil {
			t.Fatal("reserve succeeded though eviction failed")
		}
		if _, release, err := c.Acquire(KindImage, "img"); err != nil {
			t.Errorf("entry lost after a failed eviction: %v", err)
		} else {
			release()
		}
		if got := c.Stats().UsedBytes; got != 600 {
			t.Errorf("claim not returned: used %d", got)
		}
	})
}
