package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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
	storeErr error
}

func newMemorySource() *memoryCacheSource {
	return &memoryCacheSource{records: map[string]StartupCacheRecord{}, objects: map[string][]byte{}}
}

func (s *memoryCacheSource) Lookup(_ context.Context, _ string, key string) (StartupCacheRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	return rec, ok, s.lookErr
}

func (s *memoryCacheSource) Fetch(_ context.Context, _ string, rec StartupCacheRecord, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	body := append([]byte(nil), s.objects[rec.ArchiveSHA256]...)
	if s.corrupt && len(body) > 0 {
		body[len(body)/2] ^= 0xff
	}
	return os.WriteFile(path, body, 0o600)
}

func (s *memoryCacheSource) Store(_ context.Context, _ string, rec StartupCacheRecord, path string) error {
	if s.storeErr != nil {
		return s.storeErr
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[rec.ArchiveSHA256] = body
	s.records[rec.Key] = rec
	s.stored = append(s.stored, rec)
	return nil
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
		src.corrupt = true
		fresh := &StartupCaches{Root: t.TempDir(), Source: src}
		got, err := fresh.Prepare(context.Background(), "sema-app-x", spec, testKey)
		if err != nil || got.Outcome != StartupCacheMiss || got.Reason != "restore_failed" || got.ShouldCapture() {
			t.Fatalf("%+v %v", got, err)
		}
		if entries, _ := os.ReadDir(got.Source); len(entries) != 0 {
			t.Fatal("a failed restore must leave an empty cache")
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
