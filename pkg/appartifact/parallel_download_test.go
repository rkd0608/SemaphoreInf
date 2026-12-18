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

// A multi-part weight file is fetched over several streams at once, lands byte for byte at the
// right offsets, reports every byte as progress, and is still refused if any part is corrupt.
func TestWeightPartsDownloadConcurrentlyAndVerify(t *testing.T) {
	data := make([]byte, 3*ObjectChunkBytes+12345)
	for i := range data {
		data[i] = byte(i*7 + i/ObjectChunkBytes)
	}
	var corrupt atomic.Bool
	var inFlight, peak atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(50 * time.Millisecond)
		var part int
		if _, err := fmt.Sscanf(r.URL.Path, "/part/%d", &part); err != nil {
			http.NotFound(w, r)
			return
		}
		body := bytes.Clone(data[part*ObjectChunkBytes : part*ObjectChunkBytes+int(objectPartSize(int64(len(data)), part))])
		if corrupt.Load() && part == 2 {
			body[0] ^= 0xff
		}
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	file := appspec.ArtifactFile{Path: "model/weights.safetensors", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}
	grant := ObjectGrant{}
	for i := range objectPartCount(file.Size) {
		grant.Parts = append(grant.Parts, ObjectGrant{
			URL:     fmt.Sprintf("%s/part/%d?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1", server.URL, i),
			Version: "v1",
		})
	}
	var progress atomic.Int64
	ctx := WithDownloadProgress(t.Context(), func(n int64) { progress.Add(n) })

	payload := t.TempDir()
	if err := downloadFile(ctx, http.DefaultClient, payload, file, grant, make(chan struct{}, 8)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(payload, "model", "weights.safetensors"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded file differs (%d bytes) %v", len(got), err)
	}
	if peak.Load() < 2 {
		t.Fatalf("parts were fetched one at a time (peak %d)", peak.Load())
	}
	if progress.Load() != file.Size {
		t.Fatalf("progress %d of %d", progress.Load(), file.Size)
	}

	corrupt.Store(true)
	if err := downloadFile(ctx, http.DefaultClient, t.TempDir(), file, grant, make(chan struct{}, 8)); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("corrupt part accepted: %v", err)
	}
}

// The first failure stops the remaining work and is the error returned.
func TestRunBoundedStopsAtFirstFailure(t *testing.T) {
	var started atomic.Int32
	var mu sync.Mutex
	ran := map[int]bool{}
	boom := errors.New("boom")
	err := runBounded(context.Background(), 50, 2, func(ctx context.Context, i int) error {
		started.Add(1)
		mu.Lock()
		ran[i] = true
		mu.Unlock()
		if i == 1 {
			return boom
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, boom) || started.Load() > 3 {
		t.Fatalf("err %v after %d calls", err, started.Load())
	}
	if !strings.Contains(fmt.Sprint(ran), "1:true") {
		t.Fatal("failing call never ran")
	}
}

// Parts are hashed in order whatever order they finish in, and a part that never finished
// fails the file.
func TestHashInOrderAcceptsAnyFinishOrderAndRefusesGaps(t *testing.T) {
	data := make([]byte, 2*ObjectChunkBytes+77)
	for i := range data {
		data[i] = byte(i * 13)
	}
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sizes := []int64{ObjectChunkBytes, ObjectChunkBytes, 77}
	run := func(order ...int) (string, error) {
		done := make(chan int, len(order))
		for _, i := range order {
			done <- i
		}
		close(done)
		h := sha256.New()
		err := hashInOrder(t.Context(), h, f, sizes, done)
		return fmt.Sprintf("%x", h.Sum(nil)), err
	}
	want := fmt.Sprintf("%x", sha256.Sum256(data))
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}} {
		if got, err := run(order...); err != nil || got != want {
			t.Fatalf("order %v: %s %v", order, got, err)
		}
	}
	if _, err := run(0, 2); err == nil {
		t.Fatal("a missing part was accepted")
	}
}

// Two bundle files with the same contents are downloaded once: the second links the first's
// stored copy.
func TestSameContentsDownloadOnce(t *testing.T) {
	data := []byte("identical weights")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	files := []appspec.ArtifactFile{
		{Path: "a/weights.bin", Size: int64(len(data)), SHA256: digest},
		{Path: "b/weights.bin", Size: int64(len(data)), SHA256: digest},
	}
	grant := ObjectGrant{URL: server.URL + "/obj?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1", Version: "v1"}
	store := blobStore{dir: t.TempDir()}
	report, err := store.materialize(t.Context(), http.DefaultClient, t.TempDir(), files, mustFixedGrants(t, files, []ObjectGrant{grant, grant}))
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 || report.Reused != 1 {
		t.Fatalf("requests %d, report %+v", requests.Load(), report)
	}
}
