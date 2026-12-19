package appartifact

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPublicImportOverlapsWritesAndPreservesVersionOrder(t *testing.T) {
	data := append(bytes.Repeat([]byte{31}, int(ObjectChunkBytes)), 42)
	file := appspec.ArtifactFile{Path: "custom.bin", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, file.Path), data, 0600); err != nil {
		t.Fatal(err)
	}
	org := "org_" + strings.Repeat("a", 64)
	fake, _ := newVersionedS3(t)
	second := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			switch r.URL.Path {
			case "/target/" + blobPartKey(org, file.SHA256, 0):
				select {
				case <-second:
				case <-time.After(5 * time.Second):
					t.Error("part 0 blocked later uploads")
				}
			case "/target/" + blobPartKey(org, file.SHA256, 1):
				defer close(second)
			}
		}
		fake.ServeHTTP(w, r)
	}))
	defer server.Close()
	store, _ := fakeObjectStore(t, server.URL, "target", "test")
	versions, err := store.publishPublicFile(t.Context(), org, dir, file)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatal(versions)
	}
	for i, v := range versions {
		stored := fake.objects["target/"+blobPartKey(org, file.SHA256, i)]
		if len(stored) != 1 || stored[0].id != v {
			t.Fatalf("part %d points to wrong version", i)
		}
	}
}
