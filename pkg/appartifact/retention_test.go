package appartifact

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func ageFixtureReceipt(t *testing.T, store *ObjectStore, org string, specName string, artifactID string, when time.Time) {
	t.Helper()
	prefix, _ := objectPrefix(org, specName, artifactID)
	manifest, err := store.uploadManifest(t.Context(), prefix, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := store.readReceipt(t.Context(), prefix, manifest)
	if err != nil {
		t.Fatal(err)
	}
	receipt.PublishedAt = when
	raw, _ := json.Marshal(receipt)
	if _, err := placementS3Put(t.Context(), store, prefix+"complete.json", raw); err != nil {
		t.Fatal(err)
	}
}
func TestArtifactRetentionDeletesOnlyRedundantChunksAcrossPages(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	contents := map[string]string{"weights": "shared weights", "config": "first"}
	first := importSpec(t, contents)
	firstStatus := completeFixtureUpload(t, store, org, first.Name, *first.Artifacts, contents)
	contents["config"] = "second"
	second := importSpec(t, contents)
	completeFixtureUpload(t, store, org, second.Name, *second.Artifacts, contents)
	firstPrefix, _ := ObjectPrefix(org, first.Name, *first.Artifacts)
	secondPrefix, _ := ObjectPrefix(org, second.Name, *second.Artifacts)
	ageFixtureReceipt(t, store, org, first.Name, firstStatus.ID, time.Now().Add(-48*time.Hour))
	// Unfinished uploads retain resumable chunks even when unrelated receipts are old.
	incomplete := importSpec(t, map[string]string{"weights": "unfinished"})
	partial, err := store.StartUpload(t.Context(), org, incomplete.Name, *incomplete.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	partialPrefix, _ := ObjectPrefix(org, incomplete.Name, *incomplete.Artifacts)
	if _, err := placementS3Put(t.Context(), store, objectChunkKey(partialPrefix, 0, 0), []byte("unfinished")); err != nil {
		t.Fatal(err)
	}
	_ = partial
	blobsBefore := fixture.count("source/release-artifacts/" + org + "/_blobs/")
	deleted, pages := 0, 0
	cursor := ""
	for {
		report, err := store.CleanRedundantUploadChunks(t.Context(), 24*time.Hour, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		if report.ScannedKeys > 2 {
			t.Fatal("page bound ignored")
		}
		pages++
		deleted += report.DeletedChunkVersions
		cursor = report.NextCursor
		if cursor == "" {
			break
		}
		if pages > 50 {
			t.Fatal("pagination didn't finish")
		}
	}
	if pages < 2 || deleted != 2 || fixture.count("source/"+firstPrefix+"chunks/") != 0 {
		t.Fatalf("pages %d deleted %d", pages, deleted)
	}
	if fixture.count("source/"+secondPrefix+"chunks/") == 0 {
		t.Fatal("recent bundle chunks removed")
	}
	if fixture.count("source/"+partialPrefix+"chunks/") == 0 {
		t.Fatal("unfinished upload removed")
	}
	if fixture.count("source/release-artifacts/"+org+"/_blobs/") != blobsBefore {
		t.Fatal("shared blobs removed")
	}
	for _, spec := range []struct {
		name string
		id   string
	}{{first.Name, firstStatus.ID}} {
		status, err := store.UploadStatus(t.Context(), org, spec.name, spec.id)
		if err != nil || !status.Complete {
			t.Fatal("bundle no longer complete", err)
		}
	}
	if err := store.VerifyCompleted(t.Context(), org, second); err != nil {
		t.Fatal("other manifest damaged", err)
	}
}
func TestArtifactRetentionPreservesUnknownAgeAndMissingBlob(t *testing.T) {
	for _, test := range []string{"unknown-age", "missing-blob"} {
		t.Run(test, func(t *testing.T) {
			fixture := importVersionedFixture()
			store := importObjectStore(t, fixture, "source")
			org := "org_" + strings.Repeat("1", 64)
			spec := importSpec(t, map[string]string{"weights": "data"})
			status := completeFixtureUpload(t, store, org, spec.Name, *spec.Artifacts, map[string]string{"weights": "data"})
			age := time.Time{}
			if test == "missing-blob" {
				age = time.Now().Add(-48 * time.Hour)
			}
			ageFixtureReceipt(t, store, org, spec.Name, status.ID, age)
			if test == "missing-blob" {
				fixture.mu.Lock()
				delete(fixture.objects, "source/"+blobPartKey(org, spec.Artifacts.Files[0].SHA256, 0))
				fixture.mu.Unlock()
			}
			_, err := store.CleanRedundantUploadChunks(t.Context(), 24*time.Hour, "", 1000)
			if test == "missing-blob" && err == nil {
				t.Fatal("uncertain blob accepted")
			}
			if test == "unknown-age" && err != nil {
				t.Fatal(err)
			}
			prefix, _ := ObjectPrefix(org, spec.Name, *spec.Artifacts)
			if fixture.count("source/"+prefix+"chunks/") == 0 {
				t.Fatal("only recovery copy deleted")
			}
		})
	}
}

func TestArtifactRetentionNeverDeletesLegacyBundleChunks(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	spec := importSpec(t, map[string]string{"weights": "data"})
	status := completeFixtureUpload(t, store, org, spec.Name, *spec.Artifacts, map[string]string{"weights": "data"})
	prefix, _ := ObjectPrefix(org, spec.Name, *spec.Artifacts)
	receipt, err := store.readReceipt(t.Context(), prefix, *spec.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	versions := fixture.objects["source/"+objectChunkKey(prefix, 0, 0)]
	id := versions[0].id
	fixture.mu.Unlock()
	receipt.Layout = ""
	receipt.Parts = [][]string{{id}}
	receipt.PublishedAt = time.Now().Add(-48 * time.Hour)
	raw, _ := json.Marshal(receipt)
	if _, err := placementS3Put(t.Context(), store, prefix+"complete.json", raw); err != nil {
		t.Fatal(err)
	}
	report, err := store.CleanRedundantUploadChunks(t.Context(), 24*time.Hour, "", 1000)
	if err != nil || report.DeletedChunkVersions != 0 {
		t.Fatal(report, err)
	}
	if fixture.count("source/"+prefix+"chunks/") == 0 {
		t.Fatal("legacy consumer lost its data")
	}
	if _, err := store.CleanRedundantUploadChunks(t.Context(), time.Hour, "", 1000); err == nil {
		t.Fatal("unsafe retention accepted")
	}
	_ = status
}
