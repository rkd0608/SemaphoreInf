package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// partServer serves one multi-part file. Each grant URL carries the signing generation in its
// signature; a generation below minGen is refused with 403, the way an expired presigned GET is.
type partServer struct {
	t      *testing.T
	data   []byte
	server *httptest.Server
	minGen atomic.Int64
	served atomic.Int64
	// expireAfter, when set, expires generation 1 for parts from that index on, once that many
	// parts were served: those fetches wait for it and are then refused.
	expireAfter atomic.Int64
	failMu      sync.Mutex
	fail        func(part int) bool

	mu   sync.Mutex
	hits map[int]int
}

func newPartServer(t *testing.T, parts int) *partServer {
	t.Helper()
	data := make([]byte, (parts-1)*ObjectChunkBytes+4321)
	for i := range data {
		data[i] = byte(i*31 + i/ObjectChunkBytes)
	}
	s := &partServer{t: t, data: data, hits: map[int]int{}}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var part int
		var gen int64
		if _, err := fmt.Sscanf(r.URL.Path, "/part/%d", &part); err != nil {
			http.NotFound(w, r)
			return
		}
		_, scanErr := fmt.Sscanf(r.URL.Query().Get("X-Amz-Signature"), "gen%d", &gen)
		if scanErr == nil && s.expireAfter.Load() > 0 && gen < 2 && int64(part) >= s.expireAfter.Load() {
			for s.served.Load() < s.expireAfter.Load() {
				time.Sleep(time.Millisecond)
			}
			http.Error(w, "Request has expired", http.StatusForbidden)
			return
		}
		if scanErr != nil || gen < s.minGen.Load() {
			http.Error(w, "Request has expired", http.StatusForbidden)
			return
		}
		s.mu.Lock()
		s.hits[part]++
		s.mu.Unlock()
		s.failMu.Lock()
		fail := s.fail
		s.failMu.Unlock()
		if fail != nil && fail(part) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		size := objectPartSize(int64(len(data)), part)
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(size))
		_, _ = w.Write(data[int64(part)*ObjectChunkBytes : int64(part)*ObjectChunkBytes+size])
		s.served.Add(1)
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *partServer) file() appspec.ArtifactFile {
	return appspec.ArtifactFile{Path: "model/weights.safetensors", Size: int64(len(s.data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(s.data))}
}

func (s *partServer) grants(gen int64) []ObjectGrant {
	grant := ObjectGrant{}
	for i := range objectPartCount(int64(len(s.data))) {
		grant.Parts = append(grant.Parts, ObjectGrant{
			URL:     fmt.Sprintf("%s/part/%d?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=gen%d&versionId=v1", s.server.URL, i, gen),
			Version: "v1",
		})
	}
	return []ObjectGrant{grant}
}

func (s *partServer) setFail(fail func(int) bool) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	s.fail = fail
}

func (s *partServer) partHits(part int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[part]
}

func fastPartRetries(t *testing.T, attempts int) {
	t.Helper()
	oldAttempts, oldBackoff := partAttempts, partRetryBackoff
	partAttempts, partRetryBackoff = attempts, time.Millisecond
	t.Cleanup(func() { partAttempts, partRetryBackoff = oldAttempts, oldBackoff })
}

// A worker download that outlives its first grants re-signs them and finishes: a 403 on an
// expired grant renews the set once, however many streams saw it, and the file still verifies.
func TestWorkerDownloadOutlivesItsGrant(t *testing.T) {
	fastPartRetries(t, 3)
	s := newPartServer(t, 6)
	file := s.file()
	var signings atomic.Int64
	source := func(context.Context) ([]ObjectGrant, error) {
		return s.grants(signings.Add(1)), nil
	}
	grants, err := newGrantSet(t.Context(), []appspec.ArtifactFile{file}, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The first generation expires after two parts are served.
	s.expireAfter.Store(2)
	store := blobStore{dir: t.TempDir()}
	payload := t.TempDir()
	report, err := store.materialize(t.Context(), http.DefaultClient, payload, []appspec.ArtifactFile{file}, grants)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(payload, "model", "weights.safetensors"))
	if err != nil || !bytes.Equal(got, s.data) {
		t.Fatalf("downloaded file differs: %v", err)
	}
	if report.Downloaded != 1 {
		t.Fatalf("report %+v", report)
	}
	if n := signings.Load(); n != 2 {
		t.Fatalf("grants signed %d times, want 2 (one renewal shared by every stream)", n)
	}
	// Grants older than the refresh age are re-signed before the next fetch starts.
	signings.Store(0)
	s.expireAfter.Store(0)
	aged, err := newGrantSet(t.Context(), []appspec.ArtifactFile{file}, source, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (blobStore{dir: t.TempDir()}).materialize(t.Context(), http.DefaultClient, t.TempDir(), []appspec.ArtifactFile{file}, aged); err != nil {
		t.Fatal(err)
	}
	if signings.Load() < 2 {
		t.Fatalf("aged grants were not re-signed (%d signings)", signings.Load())
	}
}

// A grant that cannot be renewed fails the download as a grant failure, not an integrity one.
func TestWorkerDownloadGrantRenewalFailure(t *testing.T) {
	fastPartRetries(t, 3)
	s := newPartServer(t, 2)
	file := s.file()
	calls := 0
	source := func(context.Context) ([]ObjectGrant, error) {
		calls++
		if calls > 1 {
			return nil, errors.New("enrollment expired")
		}
		return s.grants(1), nil
	}
	grants, err := newGrantSet(t.Context(), []appspec.ArtifactFile{file}, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.minGen.Store(2)
	_, err = (blobStore{dir: t.TempDir()}).materialize(t.Context(), http.DefaultClient, t.TempDir(), []appspec.ArtifactFile{file}, grants)
	if !errors.Is(err, ErrArtifactGrants) {
		t.Fatalf("want a grant failure, got %v", err)
	}
}

// A failed download keeps the parts that landed: the next attempt fetches only what is missing,
// re-hashes the whole file and still refuses it unless it matches the manifest digest.
func TestWorkerDownloadResumesPartialFile(t *testing.T) {
	fastPartRetries(t, 2)
	s := newPartServer(t, 5)
	file := s.file()
	source := func(context.Context) ([]ObjectGrant, error) { return s.grants(1), nil }
	store := blobStore{dir: t.TempDir()}
	files := []appspec.ArtifactFile{file}
	run := func() (PrepareReport, string, error) {
		grants, err := newGrantSet(t.Context(), files, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		payload := t.TempDir()
		report, err := store.materialize(t.Context(), http.DefaultClient, payload, files, grants)
		return report, payload, err
	}

	s.setFail(slowFailure(2))
	if _, _, err := run(); err == nil {
		t.Fatal("a download with a failing part succeeded")
	}
	if hits := s.partHits(2); hits != 2 {
		t.Fatalf("failing part fetched %d times, want %d attempts", hits, 2)
	}
	marked := partMarks(t, store, file)
	if !marked[0] || marked[2] {
		t.Fatalf("marks after the failed attempt: %v", marked)
	}
	before := map[int]int{}
	for i := range 5 {
		before[i] = s.partHits(i)
	}

	s.setFail(nil)
	_, payload, err := run()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		want := before[i]
		if !marked[i] {
			want++
		}
		if s.partHits(i) != want {
			t.Fatalf("part %d fetched again on resume (%d -> %d)", i, before[i], s.partHits(i))
		}
	}
	got, err := os.ReadFile(filepath.Join(payload, "model", "weights.safetensors"))
	if err != nil || !bytes.Equal(got, s.data) {
		t.Fatalf("resumed file differs: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(store.dir, partialDirectory)); len(entries) != 0 {
		t.Fatalf("partial download left behind: %v", entries)
	}
}

// A resumed partial whose kept bytes are corrupt fails the digest check, is discarded, and the
// next attempt downloads the whole file again.
func TestWorkerDownloadDiscardsCorruptPartial(t *testing.T) {
	fastPartRetries(t, 2)
	s := newPartServer(t, 3)
	file := s.file()
	source := func(context.Context) ([]ObjectGrant, error) { return s.grants(1), nil }
	store := blobStore{dir: t.TempDir()}
	files := []appspec.ArtifactFile{file}
	s.setFail(slowFailure(1))
	grants, _ := newGrantSet(t.Context(), files, source, 0)
	if _, err := store.materialize(t.Context(), http.DefaultClient, t.TempDir(), files, grants); err == nil {
		t.Fatal("expected failure")
	}
	partial := filepath.Join(store.dir, partialDirectory, strings.TrimPrefix(file.SHA256, "sha256:"))
	f, err := os.OpenFile(partial, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !partMarks(t, store, file)[0] {
		t.Fatal("part 0 did not land before the failure")
	}
	if _, err := f.WriteAt([]byte("corrupt"), 10); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	s.setFail(nil)
	grants, _ = newGrantSet(t.Context(), files, source, 0)
	if _, err := store.materialize(t.Context(), http.DefaultClient, t.TempDir(), files, grants); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("corrupt partial accepted: %v", err)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt partial kept: %v", err)
	}
	grants, _ = newGrantSet(t.Context(), files, source, 0)
	payload := t.TempDir()
	if _, err := store.materialize(t.Context(), http.DefaultClient, payload, files, grants); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(payload, "model", "weights.safetensors"))
	if !bytes.Equal(got, s.data) {
		t.Fatal("fresh download differs")
	}
}

// Partial downloads of files no current manifest names are reaped, unless another preparer
// holds them.
func TestStalePartialsAreReaped(t *testing.T) {
	store := blobStore{dir: t.TempDir()}
	dir := filepath.Join(store.dir, partialDirectory)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale, keep := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, name := range []string{stale, stale + partMarksSuffix, keep, keep + partMarksSuffix} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.reapPartials(map[string]bool{keep: true}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || !strings.HasPrefix(names[0], keep) {
		t.Fatalf("left %v", names)
	}
}

func mustFixedGrants(t *testing.T, files []appspec.ArtifactFile, grants []ObjectGrant) *grantSet {
	t.Helper()
	g, err := newGrantSet(t.Context(), files, func(context.Context) ([]ObjectGrant, error) { return grants, nil }, 0)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// slowFailure fails one part after the others had time to land.
func slowFailure(failing int) func(int) bool {
	return func(part int) bool {
		if part != failing {
			return false
		}
		time.Sleep(300 * time.Millisecond)
		return true
	}
}

func partMarks(t *testing.T, store blobStore, file appspec.ArtifactFile) map[int]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(store.dir, partialDirectory, strings.TrimPrefix(file.SHA256, "sha256:")+partMarksSuffix))
	if err != nil {
		t.Fatal(err)
	}
	marked := map[int]bool{}
	for i, b := range raw {
		marked[i] = b == 1
	}
	return marked
}
