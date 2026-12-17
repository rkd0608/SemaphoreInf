package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// verifyFixture serves a two-file bundle over signed-looking loopback URLs: one multi-part file
// and one whole object. corrupt flips a byte in the named object path.
func verifyFixture(t *testing.T) (appspec.Spec, []ObjectGrant, *atomic.Value) {
	t.Helper()
	big := make([]byte, 2*ObjectChunkBytes+777)
	for i := range big {
		big[i] = byte(i*13 + i/ObjectChunkBytes)
	}
	small := []byte(`{"architectures":["Qwen3OmniMoeForConditionalGeneration"]}`)
	var corrupt atomic.Value
	corrupt.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		var part int
		switch {
		case r.URL.Path == "/config.json":
			body = bytes.Clone(small)
		case strings.HasPrefix(r.URL.Path, "/weights/"):
			if _, err := fmt.Sscanf(r.URL.Path, "/weights/%d", &part); err != nil {
				http.NotFound(w, r)
				return
			}
			start := part * ObjectChunkBytes
			body = bytes.Clone(big[start : start+int(objectPartSize(int64(len(big)), part))])
		default:
			http.NotFound(w, r)
			return
		}
		if corrupt.Load() == r.URL.Path {
			body[0] ^= 0xff
		}
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	signed := func(path string) ObjectGrant {
		return ObjectGrant{URL: server.URL + path + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1", Version: "v1"}
	}
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "config.json", Size: int64(len(small)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(small))},
		{Path: "model-00001-of-00001.safetensors", Size: int64(len(big)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(big))},
	}}
	weights := ObjectGrant{}
	for i := range objectPartCount(int64(len(big))) {
		weights.Parts = append(weights.Parts, signed(fmt.Sprintf("/weights/%d", i)))
	}
	return spec, []ObjectGrant{signed("/config.json"), weights}, &corrupt
}

// B4 (Plan 39): the API host verifies a revision's weights by hashing them as they stream, with
// nothing written to its disk, so its 80 GB root volume no longer bounds a model's size.
func TestVerifyObjectsHashesWithoutDisk(t *testing.T) {
	tests := []struct {
		name    string
		corrupt string
		wantErr error
	}{
		{name: "intact bundle yields the manifest digest"},
		{name: "a corrupt whole object is refused", corrupt: "/config.json", wantErr: ErrArtifactIntegrity},
		{name: "a corrupt middle part is refused", corrupt: "/weights/1", wantErr: ErrArtifactIntegrity},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec, grants, corrupt := verifyFixture(t)
			corrupt.Store(tc.corrupt)
			// Any disk write would land in TMPDIR; make that unusable for the duration.
			t.Setenv("TMPDIR", "/nonexistent-semafore-verify")
			var progress atomic.Int64
			ctx := WithDownloadProgress(t.Context(), func(n int64) { progress.Add(n) })
			digest, err := VerifyObjects(ctx, spec, grants)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				return
			}
			want, _ := spec.Artifacts.Digest()
			if err != nil || digest != want {
				t.Fatalf("digest %q, %v; want %q", digest, err, want)
			}
			var total int64
			for _, f := range spec.Artifacts.Files {
				total += f.Size
			}
			if progress.Load() != total {
				t.Fatalf("progress %d of %d", progress.Load(), total)
			}
		})
	}
}

func TestVerifyObjectsRefusesMismatchedGrants(t *testing.T) {
	spec, grants, _ := verifyFixture(t)
	if _, err := VerifyObjects(t.Context(), spec, grants[:1]); err == nil {
		t.Fatal("a grant list shorter than the manifest was accepted")
	}
	wrongParts := append([]ObjectGrant(nil), grants...)
	wrongParts[1] = ObjectGrant{Parts: wrongParts[1].Parts[:1]}
	if _, err := VerifyObjects(t.Context(), spec, wrongParts); err == nil {
		t.Fatal("a part list that does not cover the file was accepted")
	}
	if _, err := os.Stat("/nonexistent-semafore-verify"); err == nil {
		t.Fatal("fixture path unexpectedly exists")
	}
}

// One large file still gets several streams, its parts are hashed in order whatever order they
// arrive in, and a failing part stops the file.
func TestVerifyObjectsFetchesOneFilesPartsConcurrently(t *testing.T) {
	data := make([]byte, 6*ObjectChunkBytes+99)
	for i := range data {
		data[i] = byte(i*31 + i/ObjectChunkBytes)
	}
	var inFlight, peak atomic.Int32
	var failPart atomic.Int32
	failPart.Store(-1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		var part int
		if _, err := fmt.Sscanf(r.URL.Path, "/part/%d", &part); err != nil {
			http.NotFound(w, r)
			return
		}
		// Earlier parts answer later, so arrival order is the reverse of hash order.
		time.Sleep(time.Duration(6-part) * 30 * time.Millisecond)
		if int32(part) == failPart.Load() {
			http.Error(w, "gone", http.StatusForbidden)
			return
		}
		body := data[part*ObjectChunkBytes : part*ObjectChunkBytes+int(objectPartSize(int64(len(data)), part))]
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "model.safetensors", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
	}}
	grant := ObjectGrant{}
	for i := range objectPartCount(int64(len(data))) {
		grant.Parts = append(grant.Parts, ObjectGrant{URL: fmt.Sprintf("%s/part/%d?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1", server.URL, i), Version: "v1"})
	}
	want, _ := spec.Artifacts.Digest()
	if digest, err := VerifyObjects(t.Context(), spec, []ObjectGrant{grant}); err != nil || digest != want {
		t.Fatalf("digest %q %v", digest, err)
	}
	if got := peak.Load(); got < 2 || got > verifyPartWindow {
		t.Fatalf("peak parts in flight %d, want 2..%d", got, verifyPartWindow)
	}
	failPart.Store(2)
	if _, err := VerifyObjects(t.Context(), spec, []ObjectGrant{grant}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a failing part was not reported: %v", err)
	}
}

// ADR-141 amendment 2: a revision that streams for longer than one grant lives is re-signed as it
// goes. The fake store refuses any fetch that starts after its grant's deadline, like S3.
func TestVerifyObjectsRenewingOutlivesOneGrant(t *testing.T) {
	data := make([]byte, 8*ObjectChunkBytes+7)
	for i := range data {
		data[i] = byte(i*13 + i/ObjectChunkBytes)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var part int
		if _, err := fmt.Sscanf(r.URL.Path, "/part/%d", &part); err != nil {
			http.NotFound(w, r)
			return
		}
		deadline, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("deadline"))
		if err != nil || time.Now().After(deadline) {
			http.Error(w, "Request has expired", http.StatusForbidden)
			return
		}
		time.Sleep(40 * time.Millisecond)
		body := data[part*ObjectChunkBytes : part*ObjectChunkBytes+int(objectPartSize(int64(len(data)), part))]
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "model.safetensors", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
	}}
	// Each signing lives 100 ms; nine parts at 40 ms, four at a time, take longer than that.
	var signings atomic.Int32
	source := func(context.Context) ([]ObjectGrant, error) {
		signings.Add(1)
		deadline := url.QueryEscape(time.Now().Add(100 * time.Millisecond).Format(time.RFC3339Nano))
		grant := ObjectGrant{}
		for i := range objectPartCount(int64(len(data))) {
			grant.Parts = append(grant.Parts, ObjectGrant{URL: fmt.Sprintf("%s/part/%d?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1&deadline=%s", server.URL, i, deadline), Version: "v1"})
		}
		return []ObjectGrant{grant}, nil
	}
	want, _ := spec.Artifacts.Digest()
	cases := []struct {
		name         string
		refreshAfter time.Duration
		ok           bool
	}{
		{"one signing expires mid-stream", 0, false},
		{"re-signed before expiry", 50 * time.Millisecond, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			signings.Store(0)
			digest, err := VerifyObjectsRenewing(t.Context(), spec, source, c.refreshAfter)
			if c.ok && (err != nil || digest != want) {
				t.Fatalf("digest %q %v after %d signings", digest, err, signings.Load())
			}
			if !c.ok && (err == nil || !strings.Contains(err.Error(), "403")) {
				t.Fatalf("expected an expired grant, got %v", err)
			}
			if c.ok && signings.Load() < 2 {
				t.Fatalf("signed %d times, want a re-signing", signings.Load())
			}
		})
	}
}
