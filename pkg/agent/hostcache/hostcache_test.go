package hostcache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Minute)
	return c.t
}

func newCache(t *testing.T, max int64) (*Cache, *clock) {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
	c, err := Open(Config{Root: t.TempDir(), MaxBytes: max, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	return c, clk
}

func put(t *testing.T, c *Cache, kind Kind, key string, size int) Entry {
	t.Helper()
	s, err := c.Reserve(context.Background(), kind, key, int64(size))
	if err != nil {
		t.Fatalf("reserve %s/%s: %v", kind, key, err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "data"), make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := s.Commit()
	if err != nil {
		t.Fatalf("commit %s/%s: %v", kind, key, err)
	}
	return e
}

func TestReserveCommitAcquire(t *testing.T) {
	c, _ := newCache(t, 1000)
	e := put(t, c, KindWeights, "sha256-aaa", 300)
	if e.Bytes != 300 || c.Stats().UsedBytes != 300 {
		t.Fatalf("entry %+v stats %+v", e, c.Stats())
	}
	path, release, err := c.Acquire(KindWeights, "sha256-aaa")
	if err != nil || filepath.Base(path) != "sha256-aaa" {
		t.Fatalf("acquire %q %v", path, err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "data")); err != nil || len(data) != 300 {
		t.Errorf("content %d %v", len(data), err)
	}
	if c.Stats().Pinned != 1 {
		t.Error("acquire did not pin")
	}
	if err := c.Remove(context.Background(), KindWeights, "sha256-aaa"); !errors.Is(err, ErrPinned) {
		t.Errorf("removing a pinned entry: %v", err)
	}
	release()
	release()
	if c.Stats().Pinned != 0 {
		t.Error("double release broke the pin count")
	}
	if _, err := c.Reserve(context.Background(), KindWeights, "sha256-aaa", 10); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate reserve: %v", err)
	}
	if err := c.Remove(context.Background(), KindWeights, "sha256-aaa"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Acquire(KindWeights, "sha256-aaa"); !errors.Is(err, ErrNotFound) {
		t.Errorf("acquire after remove: %v", err)
	}
	if c.Stats().UsedBytes != 0 {
		t.Errorf("used after remove: %d", c.Stats().UsedBytes)
	}
}

func TestEvictsLeastRecentlyUsedAndSkipsPinned(t *testing.T) {
	c, _ := newCache(t, 1000)
	put(t, c, KindWeights, "old", 400)
	put(t, c, KindSnapshot, "pinned", 400)
	_, release, err := c.Acquire(KindSnapshot, "pinned") // pinned and most recent
	if err != nil {
		t.Fatal(err)
	}
	put(t, c, KindStartupCache, "new", 150)
	// 950 used; 300 more must evict "old" (least recent, unpinned), never "pinned".
	put(t, c, KindWeights, "next", 300)
	if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"next"}) {
		t.Errorf("weights held %v", got)
	}
	if got := c.Holdings(KindSnapshot); !slices.Equal(got, []string{"pinned"}) {
		t.Errorf("pinned snapshot evicted: %v", got)
	}
	// Only "new" (150) and "next" (300) are evictable: 600 more cannot fit beside the pin.
	if _, err := c.Reserve(context.Background(), KindWeights, "huge", 700); !errors.Is(err, ErrNoSpace) {
		t.Errorf("reserve past pinned space: %v", err)
	}
	release()
	if _, err := c.Reserve(context.Background(), KindWeights, "too-big", 1001); !errors.Is(err, ErrNoSpace) {
		t.Errorf("reserve larger than the cache: %v", err)
	}
}

func TestAcquireRefreshesRecency(t *testing.T) {
	c, _ := newCache(t, 1000)
	put(t, c, KindWeights, "a", 400)
	put(t, c, KindWeights, "b", 400)
	_, release, _ := c.Acquire(KindWeights, "a")
	release()
	put(t, c, KindWeights, "c", 400) // evicts b, the least recent after a was used
	if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("held %v", got)
	}
}

func TestCommitRefusesOverrunAndAbortReleases(t *testing.T) {
	c, _ := newCache(t, 1000)
	s, err := c.Reserve(context.Background(), KindSnapshot, "snap", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "pages.img"), make([]byte, 101), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(); err == nil {
		t.Error("overrun committed")
	}
	if c.Stats().UsedBytes != 0 || len(c.Holdings(KindSnapshot)) != 0 {
		t.Errorf("overrun left state: %+v", c.Stats())
	}
	s2, _ := c.Reserve(context.Background(), KindSnapshot, "snap", 100)
	if c.Stats().UsedBytes != 100 {
		t.Error("reservation not counted")
	}
	s2.Abort()
	s2.Abort()
	if c.Stats().UsedBytes != 0 {
		t.Errorf("abort left %d bytes reserved", c.Stats().UsedBytes)
	}
	if _, err := os.Stat(s2.Dir); !os.IsNotExist(err) {
		t.Error("abort left the staging directory")
	}
	if _, err := s2.Commit(); err == nil {
		t.Error("commit after abort accepted")
	}
}

func TestExternalImages(t *testing.T) {
	var evicted []string
	clk := &clock{t: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
	c, err := Open(Config{Root: t.TempDir(), MaxBytes: 1000, Now: clk.now, EvictExternal: func(_ context.Context, e Entry) error {
		evicted = append(evicted, e.Key)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Record(context.Background(), KindImage, "sha256-img1", 600); err != nil {
		t.Fatal(err)
	}
	path, release, err := c.Acquire(KindImage, "sha256-img1")
	if err != nil || path != "" {
		t.Errorf("external acquire %q %v", path, err)
	}
	release()
	put(t, c, KindWeights, "w", 500)
	if !slices.Equal(evicted, []string{"sha256-img1"}) {
		t.Errorf("image not evicted through the callback: %v", evicted)
	}
	if _, err := c.Reserve(context.Background(), KindImage, "x", 1); !errors.Is(err, ErrInvalid) {
		t.Error("image reserved as a directory entry")
	}
	if _, err := c.Record(context.Background(), KindWeights, "x", 1); !errors.Is(err, ErrInvalid) {
		t.Error("weights recorded as external")
	}

	noEvictor, _ := newCache(t, 100)
	if _, err := noEvictor.Record(context.Background(), KindImage, "img", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := noEvictor.Record(context.Background(), KindImage, "img2", 50); err == nil {
		t.Error("an image was evicted without an evictor")
	}
}

func TestOpenRebuildsIndexAndCleans(t *testing.T) {
	root := t.TempDir()
	c, err := Open(Config{Root: root, MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	put(t, c, KindWeights, "keep", 100)
	if _, err := c.Record(context.Background(), KindImage, "sha256-img", 200); err != nil {
		t.Fatal(err)
	}
	leftover, _ := c.Reserve(context.Background(), KindSnapshot, "crashed", 50)
	_ = leftover // simulate a crash: never committed or aborted
	if err := os.MkdirAll(filepath.Join(root, "weights", "no-meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "weights", "Bad Key"), 0o700); err != nil {
		t.Fatal(err)
	}
	re, err := Open(Config{Root: root, MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := re.Holdings(KindWeights); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("weights after reopen %v", got)
	}
	if got := re.Holdings(KindImage); !slices.Equal(got, []string{"sha256-img"}) {
		t.Errorf("images after reopen %v", got)
	}
	if re.Stats().UsedBytes != 300 {
		t.Errorf("used after reopen %d", re.Stats().UsedBytes)
	}
	for _, gone := range []string{leftover.Dir, filepath.Join(root, "weights", "no-meta"), filepath.Join(root, "weights", "Bad Key")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s survived reopen", gone)
		}
	}
}

func TestFreeSpaceFloor(t *testing.T) {
	free := int64(500)
	c, err := Open(Config{Root: t.TempDir(), MaxBytes: 10_000, MinFreeBytes: 200,
		FreeBytes: func(string) (int64, error) { return free, nil }})
	if err != nil {
		t.Fatal(err)
	}
	put(t, c, KindWeights, "a", 250)
	free = 250 // the filesystem filled from elsewhere
	// 200 more would leave 50 free: evict "a" (assume its 250 bytes come back).
	c.cfg.FreeBytes = func(string) (int64, error) {
		if len(c.entries) == 0 {
			return 500, nil
		}
		return free, nil
	}
	put(t, c, KindWeights, "b", 200)
	if got := c.Holdings(KindWeights); !slices.Equal(got, []string{"b"}) {
		t.Errorf("held %v", got)
	}
	c.cfg.FreeBytes = func(string) (int64, error) { return 0, errors.New("statfs failed") }
	if _, err := c.Reserve(context.Background(), KindWeights, "c", 1); !errors.Is(err, ErrNoSpace) {
		t.Errorf("unknown free space must not be treated as room: %v", err)
	}
}

func TestValidationAndFlag(t *testing.T) {
	if _, err := Open(Config{Root: "relative", MaxBytes: 1}); err == nil {
		t.Error("relative root accepted")
	}
	if _, err := Open(Config{Root: t.TempDir()}); err == nil {
		t.Error("zero size accepted")
	}
	c, _ := newCache(t, 100)
	for _, bad := range []struct {
		kind Kind
		key  string
	}{{"other", "k"}, {KindWeights, "../x"}, {KindWeights, ""}, {KindWeights, "UPPER"}} {
		if _, err := c.Reserve(context.Background(), bad.kind, bad.key, 1); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v accepted", bad)
		}
	}
	if _, err := c.Reserve(context.Background(), KindWeights, "k", 0); !errors.Is(err, ErrInvalid) {
		t.Error("zero-size reservation accepted")
	}
	for v, want := range map[string]bool{"1": true, "true": true, "": false, "0": false} {
		t.Setenv(FlagEnv, v)
		if EnabledFromEnv() != want {
			t.Errorf("%q: want %v", v, want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	c, _ := newCache(t, 10_000)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := string(rune('a' + i))
			s, err := c.Reserve(context.Background(), KindWeights, key, 100)
			if err != nil {
				t.Error(err)
				return
			}
			_ = os.WriteFile(filepath.Join(s.Dir, "d"), make([]byte, 100), 0o600)
			if _, err := s.Commit(); err != nil {
				t.Error(err)
				return
			}
			_, release, err := c.Acquire(KindWeights, key)
			if err == nil {
				release()
			}
		}()
	}
	wg.Wait()
	if st := c.Stats(); st.Entries != 16 || st.UsedBytes != 1600 || st.Pinned != 0 {
		t.Errorf("stats %+v", st)
	}
}
