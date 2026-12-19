package appartifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func objectFileServer(t *testing.T, body []byte) (*httptest.Server, func(string) ObjectGrant) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := body
		if strings.HasPrefix(r.URL.Path, "/part/") {
			i, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/part/"))
			start := int64(i) * ObjectChunkBytes
			data = body[start:min(start+ObjectChunkBytes, int64(len(body)))]
		}
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	grant := func(path string) ObjectGrant {
		return ObjectGrant{URL: server.URL + path + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1", Version: "v1"}
	}
	return server, grant
}

func TestFetchObjectFileVerifiesWholeAndPartedObjects(t *testing.T) {
	small := []byte("startup cache archive")
	big := bytes.Repeat([]byte("0123456789abcdef"), int(ObjectChunkBytes/16)*2+7) // three parts
	for _, tc := range []struct {
		name  string
		body  []byte
		parts int
	}{{"whole", small, 0}, {"parts", big, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			_, grant := objectFileServer(t, tc.body)
			g := grant("/obj")
			if tc.parts != 0 {
				g = ObjectGrant{}
				for i := range tc.parts {
					g.Parts = append(g.Parts, grant(fmt.Sprintf("/part/%d", i)))
				}
			}
			sum := sha256.Sum256(tc.body)
			path := filepath.Join(t.TempDir(), "a.tar.zst")
			if err := FetchObjectFile(t.Context(), g, int64(len(tc.body)), hex.EncodeToString(sum[:]), path); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(path)
			if !bytes.Equal(got, tc.body) {
				t.Fatal("fetched bytes differ")
			}
			// A wrong digest is refused and leaves no file behind.
			if err := FetchObjectFile(t.Context(), g, int64(len(tc.body)), strings.Repeat("0", 64), path); err == nil {
				t.Fatal("a wrong digest was accepted")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("a refused file was kept: %v", err)
			}
		})
	}
}

func TestFetchObjectFileRefusesBadGrants(t *testing.T) {
	body := []byte("x")
	sum := sha256.Sum256(body)
	_, grant := objectFileServer(t, body)
	path := filepath.Join(t.TempDir(), "a")
	unsigned := ObjectGrant{URL: "http://127.0.0.1:1/obj", Version: "v1"}
	external := ObjectGrant{URL: "http://example.com/obj?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=t&versionId=v1", Version: "v1"}
	wrongParts := ObjectGrant{Parts: []ObjectGrant{grant("/part/0"), grant("/part/1")}}
	for name, g := range map[string]ObjectGrant{"unsigned": unsigned, "plain http off loopback": external, "part count": wrongParts} {
		if err := FetchObjectFile(t.Context(), g, 1, hex.EncodeToString(sum[:]), path); err == nil {
			t.Fatalf("%s grant accepted", name)
		}
	}
}

func TestPutObjectChunkSendsSignedHeadersAndAcceptsReplays(t *testing.T) {
	var mu sync.Mutex
	var got []byte
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPut || r.Header.Get("X-Amz-Checksum-Sha256") == "" || r.Header.Get("If-None-Match") != "*" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer server.Close()
	chunk := []byte("chunk")
	grant := UploadGrant{URL: server.URL + "/c?X-Amz-Signature=s", Headers: http.Header{
		"X-Amz-Checksum-Sha256": {ChunkChecksum(chunk)}, "If-None-Match": {"*"},
	}}
	if err := PutObjectChunk(t.Context(), grant, chunk); err != nil || string(got) != "chunk" {
		t.Fatalf("put: %v %q", err, got)
	}
	mu.Lock()
	status = http.StatusPreconditionFailed
	mu.Unlock()
	if err := PutObjectChunk(t.Context(), grant, chunk); err != nil {
		t.Fatalf("a conditional replay is done: %v", err)
	}
	mu.Lock()
	status = http.StatusForbidden
	mu.Unlock()
	if err := PutObjectChunk(t.Context(), grant, chunk); err == nil {
		t.Fatal("a refused put succeeded")
	}
	if err := PutObjectChunk(t.Context(), UploadGrant{URL: server.URL + "/c"}, chunk); err == nil {
		t.Fatal("an unsigned grant was used")
	}
}
