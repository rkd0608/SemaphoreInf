package appartifact

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Upload through the ordinary resumable protocol, omitting only verified cached files.
func completeFixtureUpload(t *testing.T, store *ObjectStore, org, app string, manifest appspec.ArtifactManifest, contents map[string]string) UploadStatus {
	t.Helper()
	status, err := store.StartUpload(t.Context(), org, app, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if status.Complete {
		return status
	}
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		t.Fatal(err)
	}
	for i, file := range status.Files {
		if file.Size > 0 && file.Offset == file.Size {
			continue
		}
		data := []byte(contents[file.Path])
		for part := range objectPartCount(file.Size) {
			offset := int64(part) * ObjectChunkBytes
			size := objectPartSize(file.Size, part)
			if _, err := placementS3Put(t.Context(), store, objectChunkKey(prefix, i, part), data[offset:offset+size]); err != nil {
				t.Fatal(err)
			}
		}
	}
	complete, err := store.CompleteUpload(t.Context(), org, app, status.ID)
	if err != nil {
		t.Fatal(err)
	}
	return complete
}
func TestUploadBlobReuseAcrossManifestsAndPublicImports(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	contents := map[string]string{"weights": "private-local-weights", "config": "one", "empty": ""}
	spec := importSpec(t, contents)
	first := completeFixtureUpload(t, store, org, spec.Name, *spec.Artifacts, contents)
	if !first.Complete {
		t.Fatal("upload incomplete")
	}
	contents["config"] = "two"
	next := importSpec(t, contents)
	status, err := store.StartUpload(t.Context(), org, next.Name, *next.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range status.Files {
		if file.Path == "weights" && file.Offset != file.Size || file.Path == "config" && file.Offset != 0 {
			t.Fatalf("reuse progress %+v", file)
		}
	}
	prefix, _ := ObjectPrefix(org, next.Name, *next.Artifacts)
	completeFixtureUpload(t, store, org, next.Name, *next.Artifacts, contents)
	if fixture.count("source/"+prefix+"chunks/2/") != 0 {
		t.Fatal("unchanged weights were retransmitted")
	}
	// An equivalent public import reuses uploaded blobs even under a new manifest.
	contents["config"] = "three"
	remote := importSpec(t, contents)
	sources := map[string]string{}
	for _, file := range remote.Artifacts.Files {
		sources[file.Path] = "https://models.example/" + file.Path
	}
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	fetched := []string{}
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		fetched = append(fetched, name)
		body := contents[name]
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	_, report, err := store.PreparePublic(t.Context(), org, remote, sources, p)
	if err != nil || report.Reused != 2 || report.Downloaded != 1 || len(fetched) != 1 || fetched[0] != "config" {
		t.Fatalf("public reuse %+v %v fetched=%v", report, err, fetched)
	}
	// The reverse direction skips all identical public-imported files in a different app/manifest.
	contents["extra"] = "additional"
	localAgain := importSpec(t, contents)
	localAgain.Name = "another-app"
	status, err = store.StartUpload(t.Context(), org, localAgain.Name, *localAgain.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range status.Files {
		if file.Path != "extra" && file.Offset != file.Size {
			t.Fatalf("public-to-upload reuse %+v", file)
		}
	}
	completeFixtureUpload(t, store, org, localAgain.Name, *localAgain.Artifacts, contents)
	foreign := "org_" + strings.Repeat("2", 64)
	status, err = store.StartUpload(t.Context(), foreign, localAgain.Name, *localAgain.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range status.Files {
		if file.Offset != 0 {
			t.Fatalf("foreign blob reused %+v", file)
		}
	}
	if _, err := store.CompleteUpload(t.Context(), foreign, localAgain.Name, status.ID); !errors.Is(err, ErrUploadConflict) {
		t.Fatal("foreign completion", err)
	}
}
func TestUploadBlobReuseRefusesCorruptionBeforePublication(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	spec := importSpec(t, map[string]string{"file": "good"})
	status, err := store.StartUpload(t.Context(), org, spec.Name, *spec.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	prefix, _ := ObjectPrefix(org, spec.Name, *spec.Artifacts)
	if _, err := placementS3Put(t.Context(), store, objectChunkKey(prefix, 0, 0), []byte("evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteUpload(t.Context(), org, spec.Name, status.ID); !errors.Is(err, ErrObjectUploadIntegrity) {
		t.Fatal(err)
	}
	if err := store.VerifyCompleted(t.Context(), org, spec); !errors.Is(err, ErrUploadNotFound) {
		t.Fatal("corrupt upload published", err)
	}
	if fixture.count("source/release-artifacts/"+org+"/_blobs/") != 0 {
		t.Fatal("corrupt upload promoted")
	}
}
