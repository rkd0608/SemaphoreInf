package appartifact

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// objectFixture serves immutable object versions the way the object store's signed URLs do,
// and counts the downloads of each object.
type objectFixture struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	bodies map[string][]byte
	hits   map[string]int
}

func newObjectFixture(t *testing.T) *objectFixture {
	t.Helper()
	f := &objectFixture{t: t, bodies: map[string][]byte{}, hits: map[string]int{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		body, ok := f.bodies[r.URL.Path]
		f.hits[r.URL.Path]++
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Amz-Version-Id", r.URL.Query().Get("versionId"))
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *objectFixture) downloads(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits["/"+name]
}

// manifest publishes the named contents and returns a spec for them with grants in canonical order.
func (f *objectFixture) manifest(contents map[string][]byte) (appspec.Spec, []ObjectGrant) {
	f.t.Helper()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		f.t.Fatal(err)
	}
	manifest := &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot}
	for path, data := range contents {
		manifest.Files = append(manifest.Files, appspec.ArtifactFile{Path: path, Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))})
	}
	spec.Artifacts = manifest
	var grants []ObjectGrant
	for _, file := range manifest.Canonical().Files {
		object := "/" + strings.TrimPrefix(file.SHA256, "sha256:")
		f.mu.Lock()
		f.bodies[object] = contents[file.Path]
		f.mu.Unlock()
		grants = append(grants, ObjectGrant{
			URL:     f.server.URL + object + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=test&versionId=v1",
			Version: "v1",
		})
	}
	return spec, grants
}

func objectName(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func TestObjectPreparationReusesUnchangedFilesWithinAnOrganization(t *testing.T) {
	if appspec.ValidName(blobDirectory) {
		t.Fatal("the blob directory name could collide with an app name")
	}
	f := newObjectFixture(t)
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	org, other := "org_"+strings.Repeat("1", 64), "org_"+strings.Repeat("2", 64)
	weights := []byte(strings.Repeat("large-model-weights ", 4096))
	configA, configB, configC := []byte("config-a"), []byte("config-b"), []byte("config-c")

	// The first manifest downloads everything.
	specA, grantsA := f.manifest(map[string][]byte{"model/weights": weights, "config": configA, "empty": nil})
	_, report, err := store.PrepareFromObjectsReport(ctx, org, specA, grantsA)
	if err != nil {
		t.Fatal(err)
	}
	if report.Downloaded != 3 || report.Reused != 0 || report.DownloadedBytes != int64(len(weights)+len(configA)) {
		t.Fatalf("first preparation = %+v", report)
	}

	// A new manifest with one changed file downloads only that file.
	specB, grantsB := f.manifest(map[string][]byte{"model/weights": weights, "config": configB, "empty": nil})
	_, report, err = store.PrepareFromObjectsReport(ctx, org, specB, grantsB)
	if err != nil {
		t.Fatal(err)
	}
	if report.Downloaded != 1 || report.Reused != 2 || report.ReusedBytes != int64(len(weights)) || report.DownloadedBytes != int64(len(configB)) {
		t.Fatalf("second preparation = %+v", report)
	}
	if got := f.downloads(objectName(weights)); got != 1 {
		t.Fatalf("unchanged weights were downloaded %d times", got)
	}
	sourceA, err := store.Verify(ctx, org, specA)
	if err != nil {
		t.Fatal(err)
	}
	sourceB, err := store.Verify(ctx, org, specB)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(sourceB, "model", "weights")); err != nil || string(data) != string(weights) {
		t.Fatalf("reused file has the wrong bytes: %v", err)
	}
	infoA, errA := os.Stat(filepath.Join(sourceA, "model", "weights"))
	infoB, errB := os.Stat(filepath.Join(sourceB, "model", "weights"))
	if errA != nil || errB != nil || !os.SameFile(infoA, infoB) || infoB.Mode().Perm() != 0o444 {
		t.Fatalf("reused file is not one read-only stored copy: %v %v", errA, errB)
	}

	// Another organization never reuses this organization's files.
	_, report, err = store.PrepareFromObjectsReport(ctx, other, specA, grantsA)
	if err != nil {
		t.Fatal(err)
	}
	if report.Reused != 0 || f.downloads(objectName(weights)) != 2 {
		t.Fatalf("a file crossed organizations: %+v", report)
	}

	// A corrupted stored copy is never linked into a new bundle: it is replaced by a fresh
	// download, and the bundles that shared the corrupt copy are refused rather than served.
	blob := filepath.Join(root, org, blobDirectory, objectName(weights))
	if err := os.Chmod(blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob, []byte(strings.Repeat("x", len(weights))), 0o600); err != nil {
		t.Fatal(err)
	}
	specC, grantsC := f.manifest(map[string][]byte{"model/weights": weights, "config": configC})
	_, report, err = store.PrepareFromObjectsReport(ctx, org, specC, grantsC)
	if err != nil {
		t.Fatal(err)
	}
	if report.Downloaded != 2 || report.Reused != 0 || f.downloads(objectName(weights)) != 3 {
		t.Fatalf("a corrupt stored copy was reused: %+v", report)
	}
	if _, err := store.Verify(ctx, org, specC); err != nil {
		t.Fatalf("bundle built after the repair does not verify: %v", err)
	}
	if _, err := store.Verify(ctx, org, specA); err == nil {
		t.Fatal("a bundle sharing the corrupted copy still verified")
	}
	// The repaired copy serves the next manifest without a download.
	specD, grantsD := f.manifest(map[string][]byte{"model/weights": weights})
	if _, report, err = store.PrepareFromObjectsReport(ctx, org, specD, grantsD); err != nil || report.Reused != 1 || f.downloads(objectName(weights)) != 3 {
		t.Fatalf("repaired copy was not reused: %+v %v", report, err)
	}
}
