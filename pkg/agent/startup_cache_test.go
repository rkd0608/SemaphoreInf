package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// memoryCacheSource is a registry and object store in memory, bound to one organization.
type memoryCacheSource struct {
	mu       sync.Mutex
	records  map[string]StartupCacheRecord
	objects  map[string][]byte
	fetches  int
	corrupt  bool
	lookErr  error
	stored   []StartupCacheRecord
	replaced []string
	storeErr error
	// slowFetch writes each fetched archive in small pieces with pauses, as a network download
	// does, so concurrent fetches of one archive overlap. progress, when set, hears how much of
	// the archive the first such fetch has written.
	slowFetch bool
	progress  func(written, total int)
}

func newMemorySource() *memoryCacheSource {
	return &memoryCacheSource{records: map[string]StartupCacheRecord{}, objects: map[string][]byte{}}
}

func (s *memoryCacheSource) Lookup(_ context.Context, key string) (StartupCacheRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	return rec, ok, s.lookErr
}

func (s *memoryCacheSource) Fetch(_ context.Context, rec StartupCacheRecord, path string) error {
	s.mu.Lock()
	s.fetches++
	body := append([]byte(nil), s.objects[rec.ArchiveSHA256]...)
	if s.corrupt && len(body) > 0 {
		body[len(body)/2] ^= 0xff
	}
	slow, progress := s.slowFetch, s.progress
	if s.fetches > 1 {
		progress = nil
	}
	s.mu.Unlock()
	if !slow {
		return os.WriteFile(path, body, 0o600)
	}
	out, err := os.Create(path) // truncates, as a download into a shared path would
	if err != nil {
		return err
	}
	total := len(body)
	for len(body) > 0 {
		n := min(len(body), 16<<10)
		if _, err := out.Write(body[:n]); err != nil {
			_ = out.Close()
			return err
		}
		body = body[n:]
		if progress != nil {
			progress(total-len(body), total)
		}
		time.Sleep(time.Millisecond)
	}
	return out.Close()
}

// Store registers like the directory: a new key, or a replacement of the named archive.
func (s *memoryCacheSource) Store(_ context.Context, rec StartupCacheRecord, replaces, path string) (bool, error) {
	if s.storeErr != nil {
		return false, s.storeErr
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.records[rec.Key]; ok && (replaces == "" || old.ArchiveSHA256 != replaces) {
		return false, nil
	}
	s.objects[rec.ArchiveSHA256] = body
	s.records[rec.Key] = rec
	s.stored = append(s.stored, rec)
	s.replaced = append(s.replaced, replaces)
	return true, nil
}

var testKey = strings.Repeat("f", 64)

func TestStartupCacheMissCaptureThenHit(t *testing.T) {
	src := newMemorySource()
	caches := &StartupCaches{Root: t.TempDir(), Source: src}
	spec := cacheSpec(t, 1)
	first, err := caches.Prepare(context.Background(), "sema-app-first", spec, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if first.Outcome != StartupCacheMiss || first.Reason != "absent" || !first.ShouldCapture() || first.Target != "/semaphore/cache" || len(first.Env) == 0 {
		t.Fatalf("first %+v", first)
	}
	info, _ := os.Stat(first.Source)
	if info.Mode().Perm() != 0o777 {
		t.Fatalf("cache dir must be writable by the container user: %v", info.Mode())
	}
	writeTree(t, first.Source, map[string]string{"triton/k.cubin": "kernel", "vllm/torch_compile/graph": "g"})
	captured, err := caches.Capture(context.Background(), first)
	if err != nil || !captured || first.Outcome != StartupCacheCaptured || len(src.stored) != 1 {
		t.Fatalf("capture %v %v %+v", captured, err, first)
	}
	if again, _ := caches.Capture(context.Background(), first); again {
		t.Fatal("a replica captures at most once")
	}
	second, err := caches.Prepare(context.Background(), "sema-app-second", spec, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != StartupCacheHit || second.ShouldCapture() {
		t.Fatalf("second %+v", second)
	}
	if body, _ := os.ReadFile(filepath.Join(second.Source, "triton/k.cubin")); string(body) != "kernel" {
		t.Fatalf("restored %q", body)
	}
	third, _ := caches.Prepare(context.Background(), "sema-app-third", spec, testKey)
	if third.Outcome != StartupCacheHit || src.fetches != 1 {
		t.Fatalf("host-local archive must be reused once verified: fetches=%d", src.fetches)
	}
	if err := caches.Release(second); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(second.Source); !os.IsNotExist(err) {
		t.Fatal("release must remove the replica's directory")
	}
}

func TestStartupCacheFailuresStartEmpty(t *testing.T) {
	spec := cacheSpec(t, 1)
	t.Run("corrupt fetch", func(t *testing.T) {
		src := newMemorySource()
		seed := &StartupCaches{Root: t.TempDir(), Source: src}
		m, _ := seed.Prepare(context.Background(), "sema-app-seed", spec, testKey)
		writeTree(t, m.Source, map[string]string{"a": "b"})
		if ok, err := seed.Capture(context.Background(), m); !ok || err != nil {
			t.Fatal(ok, err)
		}
		broken := src.records[testKey].ArchiveSHA256
		src.corrupt = true
		fresh := &StartupCaches{Root: t.TempDir(), Source: src}
		got, err := fresh.Prepare(context.Background(), "sema-app-x", spec, testKey)
		if err != nil || got.Outcome != StartupCacheMiss || got.Reason != "restore_failed" {
			t.Fatalf("%+v %v", got, err)
		}
		if entries, _ := os.ReadDir(got.Source); len(entries) != 0 {
			t.Fatal("a failed restore must leave an empty cache")
		}
		if leftovers, _ := filepath.Glob(filepath.Join(fresh.Root, "archives", "*")); len(leftovers) != 0 {
			t.Fatalf("a failed fetch must not leave an archive for reuse: %v", leftovers)
		}
		// The broken cache does not stick: this replica captures a replacement, registered
		// in place of exactly the archive that failed.
		if !got.ShouldCapture() {
			t.Fatal("a replica whose restore failed must be allowed to recapture")
		}
		writeTree(t, got.Source, map[string]string{"a": "fresh"})
		src.corrupt = false
		if ok, err := fresh.Capture(context.Background(), got); !ok || err != nil || got.Outcome != StartupCacheCaptured {
			t.Fatalf("recapture %v %v %+v", ok, err, got)
		}
		if src.replaced[len(src.replaced)-1] != broken || src.records[testKey].ArchiveSHA256 == broken {
			t.Fatalf("recapture must replace the broken archive: %v", src.replaced)
		}
	})
	t.Run("concurrent capture of one key", func(t *testing.T) {
		src := newMemorySource()
		caches := &StartupCaches{Root: t.TempDir(), Source: src}
		a, _ := caches.Prepare(context.Background(), "sema-app-a", spec, testKey)
		b, _ := caches.Prepare(context.Background(), "sema-app-b", spec, testKey)
		writeTree(t, a.Source, map[string]string{"k": "a"})
		writeTree(t, b.Source, map[string]string{"k": "b"})
		if ok, err := caches.Capture(context.Background(), a); !ok || err != nil {
			t.Fatal(ok, err)
		}
		// The second miss of the same key finds it registered: no false "captured".
		ok, err := caches.Capture(context.Background(), b)
		if ok || err != nil || b.Outcome != StartupCacheMiss || b.Reason != "already_registered" || len(src.stored) != 1 {
			t.Fatalf("%v %v %+v", ok, err, b)
		}
	})
	t.Run("lookup error", func(t *testing.T) {
		src := newMemorySource()
		src.lookErr = errors.New("registry down")
		got, err := (&StartupCaches{Root: t.TempDir(), Source: src}).Prepare(context.Background(), "sema-app-y", spec, testKey)
		if err != nil || got.Outcome != StartupCacheMiss || got.ShouldCapture() {
			t.Fatalf("%+v %v", got, err)
		}
	})
	t.Run("oversized record", func(t *testing.T) {
		src := newMemorySource()
		src.records[testKey] = StartupCacheRecord{Key: testKey, ArchiveSHA256: testKey, ArchiveBytes: 1,
			ContentBytes: spec.Startup.Cache.Limit() + 1, ManifestSHA256: testKey}
		got, _ := (&StartupCaches{Root: t.TempDir(), Source: src}).Prepare(context.Background(), "sema-app-z", spec, testKey)
		if got.Reason != "record_refused" || src.fetches != 0 {
			t.Fatalf("%+v fetches=%d", got, src.fetches)
		}
	})
	t.Run("unkeyed", func(t *testing.T) {
		got, _ := (&StartupCaches{Root: t.TempDir(), Source: newMemorySource()}).Prepare(context.Background(), "sema-app-u", spec, "")
		if got.Reason != "unkeyed" || got.ShouldCapture() {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("too large to capture", func(t *testing.T) {
		src := newMemorySource()
		s := spec
		cache := *s.Startup.Cache
		cache.MaxBytes = 1 << 20
		startup := *s.Startup
		startup.Cache = &cache
		s.Startup = &startup
		caches := &StartupCaches{Root: t.TempDir(), Source: src}
		m, _ := caches.Prepare(context.Background(), "sema-app-big", s, testKey)
		writeTree(t, m.Source, map[string]string{"big": strings.Repeat("x", 2<<20)})
		if ok, err := caches.Capture(context.Background(), m); ok || err != nil || m.Reason != "too_large" || len(src.stored) != 0 {
			t.Fatalf("%v %v %+v", ok, err, m)
		}
	})
	t.Run("no cache block", func(t *testing.T) {
		s := spec
		s.Startup = nil
		if m, err := (&StartupCaches{Root: t.TempDir()}).Prepare(context.Background(), "sema-app-n", s, testKey); m != nil || err != nil {
			t.Fatalf("%+v %v", m, err)
		}
	})
}

// Replicas restoring the same archive on one host at the same time each fetch into a file of
// their own: a shared download path would let the second fetch truncate the first.
func TestStartupCacheConcurrentRestoresOfOneArchive(t *testing.T) {
	src := newMemorySource()
	spec := cacheSpec(t, 1)
	seed := &StartupCaches{Root: t.TempDir(), Source: src}
	m, _ := seed.Prepare(context.Background(), "sema-app-seed", spec, testKey)
	// Incompressible content, so the archive is large enough for the downloads to overlap.
	kernel := make([]byte, 1<<20)
	if _, err := rand.Read(kernel); err != nil {
		t.Fatal(err)
	}
	writeTree(t, m.Source, map[string]string{"triton/k.cubin": string(kernel), "inductor/fx": "graph"})
	if ok, err := seed.Capture(context.Background(), m); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// The other replicas start once the first download is three quarters written: with one
	// shared download path their fetches would truncate it under the first replica.
	late := make(chan struct{})
	var once sync.Once
	src.slowFetch = true
	src.progress = func(written, total int) {
		if written*4 >= total*3 {
			once.Do(func() { close(late) })
		}
	}
	host := &StartupCaches{Root: t.TempDir(), Source: src}
	const replicas = 6
	var wg sync.WaitGroup
	mounts := make([]*StartupCacheMount, replicas)
	errs := make([]error, replicas)
	for i := range replicas {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i > 0 {
				<-late
			}
			mounts[i], errs[i] = host.Prepare(context.Background(), "sema-app-r"+string(rune('a'+i)), spec, testKey)
		}()
	}
	wg.Wait()
	for i, got := range mounts {
		if errs[i] != nil || got.Outcome != StartupCacheHit {
			t.Fatalf("replica %d: %+v %v", i, got, errs[i])
		}
		if body, _ := os.ReadFile(filepath.Join(got.Source, "triton/k.cubin")); !bytes.Equal(body, kernel) {
			t.Fatalf("replica %d restored a damaged cache", i)
		}
	}
	archives, _ := filepath.Glob(filepath.Join(host.Root, "archives", "*"))
	if len(archives) != 1 || !strings.HasSuffix(archives[0], src.records[testKey].ArchiveSHA256+".tar.zst") {
		t.Fatalf("archives left on the host: %v", archives)
	}
}

func TestStartupCacheArchivesArePruned(t *testing.T) {
	src := newMemorySource()
	spec := cacheSpec(t, 1)
	caches := &StartupCaches{Root: t.TempDir(), Source: src}
	m, _ := caches.Prepare(context.Background(), "sema-app-seed", spec, testKey)
	writeTree(t, m.Source, map[string]string{"a": "b"})
	if ok, err := caches.Capture(context.Background(), m); !ok || err != nil {
		t.Fatal(ok, err)
	}
	dir := filepath.Join(caches.Root, "archives")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	stale := filepath.Join(dir, strings.Repeat("0", 64)+".tar.zst")
	abandoned := filepath.Join(dir, "fetch-123.part")
	recent := filepath.Join(dir, strings.Repeat("1", 64)+".tar.zst")
	for _, p := range []string{stale, abandoned, recent} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(stale, old, old)
	_ = os.Chtimes(abandoned, old, old)
	if got, _ := caches.Prepare(context.Background(), "sema-app-hit", spec, testKey); got.Outcome != StartupCacheHit {
		t.Fatalf("%+v", got)
	}
	for p, want := range map[string]bool{stale: false, abandoned: false, recent: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s kept=%v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}

// blockingStoreSource holds Store until its context ends, as a long upload would.
type blockingStoreSource struct {
	memoryCacheSource
	storing chan struct{}
}

func (s *blockingStoreSource) Store(ctx context.Context, _ StartupCacheRecord, _, _ string) (bool, error) {
	close(s.storing)
	<-ctx.Done()
	return false, ctx.Err()
}

// Closing a replica cancels its capture before the cache directory the capture reads is removed.
func TestStartupCacheCaptureStopsWhenTheReplicaCloses(t *testing.T) {
	src := &blockingStoreSource{memoryCacheSource: *newMemorySource(), storing: make(chan struct{})}
	caches := &StartupCaches{Root: t.TempDir(), Source: src}
	mount, err := caches.Prepare(context.Background(), "sema-app-closing", cacheSpec(t, 1), testKey)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, mount.Source, map[string]string{"k": "v"})
	r := &AppReplica{opts: AppReplicaOptions{StartupCaches: caches}, ready: true, cache: mount}
	done := make(chan error, 1)
	go func() {
		_, err := r.CaptureStartupCache(context.Background())
		done <- err
	}()
	<-src.storing
	r.mu.Lock()
	r.stopCaptureLocked()
	r.mu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("capture ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("capture kept running after the replica closed")
	}
}
