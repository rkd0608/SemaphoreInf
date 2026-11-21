package appdir

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func emptyObjectStore(t *testing.T, key string, calls *atomic.Int32) *appartifact.ObjectStore {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
	}))
	t.Cleanup(server.Close)
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: key, SecretAccessKey: key}, nil
		}),
	})
	store, err := appartifact.NewObjectStore(client, "bucket")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestBundlePlacementStoreChecksTargetBeforeCopying(t *testing.T) {
	data := []byte("weights")
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "w", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
	}}
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	store := BundlePlacementStore{
		Provider: "nebius",
		Source:   emptyObjectStore(t, "PLATFORMKEY", &calls),
		Target:   emptyObjectStore(t, "PLACEMENTKEY", &calls),
	}
	image := "sha256:" + strings.Repeat("a", 64)
	good := PlacementTarget{
		Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:" + digest, ImageDigest: image,
		Organization: "org_" + strings.Repeat("5", 64), App: "voice", Manifest: manifest,
	}
	refused := map[string]func(PlacementTarget) PlacementTarget{
		"other provider": func(p PlacementTarget) PlacementTarget { p.Provider = "aws"; return p },
		"unpinned image": func(p PlacementTarget) PlacementTarget { p.ImageDigest = "registry/voice:latest"; return p },
		"other artifact": func(p PlacementTarget) PlacementTarget { p.ArtifactSHA256 = strings.Repeat("b", 64); return p },
		"invalid bundle": func(p PlacementTarget) PlacementTarget { p.Manifest = appspec.ArtifactManifest{}; return p },
	}
	for name, change := range refused {
		if _, err := store.Copy(t.Context(), change(good)); err == nil {
			t.Fatalf("%s: copy was attempted", name)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("a refused target reached a store (%d requests)", calls.Load())
	}
	// A matching target reaches the copy, which refuses an incomplete source bundle.
	if _, err := store.Copy(t.Context(), good); !errors.Is(err, appartifact.ErrUploadNotFound) {
		t.Fatalf("matching target: %v", err)
	}
	if _, err := (BundlePlacementStore{Provider: "nebius"}).Copy(t.Context(), good); err == nil {
		t.Fatal("an unconfigured placement store copied")
	}
}

type recordingMirror struct {
	sources []string
	result  string
}

func (m *recordingMirror) Mirror(_ context.Context, source string) (string, error) {
	m.sources = append(m.sources, source)
	return m.result, nil
}

func TestBundlePlacementStoreMirrorsTheExactImage(t *testing.T) {
	data := []byte("weights")
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "w", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
	}}
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	image := "sha256:" + strings.Repeat("a", 64)
	var calls atomic.Int32
	mirror := &recordingMirror{result: "cr.nebius.example.test/reg/voice@" + image}
	store := BundlePlacementStore{
		Provider: "nebius", Images: mirror,
		Source: emptyObjectStore(t, "PLATFORMKEY", &calls), Target: emptyObjectStore(t, "PLACEMENTKEY", &calls),
	}
	target := PlacementTarget{
		Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: digest, ImageDigest: image,
		Organization: "org_" + strings.Repeat("5", 64), App: "voice", Manifest: manifest,
		SourceImage: "registry.example.test/team/voice@" + image,
	}
	// A source image with another digest is refused before the mirror is asked.
	other := target
	other.SourceImage = "registry.example.test/team/voice@sha256:" + strings.Repeat("b", 64)
	if _, err := store.Copy(t.Context(), other); !errors.Is(err, ErrPlacementTargetMismatch) || len(mirror.sources) != 0 {
		t.Fatalf("foreign source image: %v (mirror calls %d)", err, len(mirror.sources))
	}
	// The mirror gets the exact source; the bundle copy then proceeds (and here finds no bundle).
	if _, err := store.Copy(t.Context(), target); !errors.Is(err, appartifact.ErrUploadNotFound) {
		t.Fatalf("copy after mirror: %v", err)
	}
	if len(mirror.sources) != 1 || mirror.sources[0] != target.SourceImage {
		t.Fatalf("mirror sources %v", mirror.sources)
	}
	// A mirror that answers with another digest is refused.
	mirror.result = "cr.nebius.example.test/reg/voice@sha256:" + strings.Repeat("c", 64)
	if _, err := store.Copy(t.Context(), target); !errors.Is(err, ErrPlacementTargetMismatch) {
		t.Fatalf("mirror with another digest: %v", err)
	}
}

type deletingMirror struct {
	recordingMirror
	deleted []string
}

func (m *deletingMirror) Delete(_ context.Context, mirrored string) error {
	m.deleted = append(m.deleted, mirrored)
	return nil
}

func TestBundlePlacementStoreDeleteKeepsSharedParts(t *testing.T) {
	var calls atomic.Int32
	copied := PlacementArtifact{
		RevisionID: "rev_old", Placement: "nebius-l40s", Provider: "nebius",
		ObjectRef: "release-artifacts/x", ImageRef: "cr.nebius.example.test/reg/voice@sha256:" + strings.Repeat("a", 64),
	}
	mirror := &deletingMirror{}
	store := BundlePlacementStore{
		Provider: "nebius", Images: mirror,
		Source: emptyObjectStore(t, "PLATFORMKEY", &calls), Target: emptyObjectStore(t, "PLACEMENTKEY", &calls),
	}
	// Both shared: nothing is deleted.
	if err := store.Delete(t.Context(), copied, PlacementDeletion{KeepObjects: true, KeepImage: true}); err != nil || len(mirror.deleted) != 0 || calls.Load() != 0 {
		t.Fatalf("shared copy: %v deleted=%v calls=%d", err, mirror.deleted, calls.Load())
	}
	// Image no longer shared: only the mirror is deleted.
	if err := store.Delete(t.Context(), copied, PlacementDeletion{KeepObjects: true}); err != nil || len(mirror.deleted) != 1 || calls.Load() != 0 {
		t.Fatalf("image delete: %v deleted=%v calls=%d", err, mirror.deleted, calls.Load())
	}
	// A placement without a registry deleter cannot silently leak the image.
	noDeleter := store
	noDeleter.Images = &recordingMirror{}
	if err := noDeleter.Delete(t.Context(), copied, PlacementDeletion{KeepObjects: true}); err == nil {
		t.Fatal("image delete without a registry was reported done")
	}
	// Another provider's copy is refused.
	other := copied
	other.Provider = "aws"
	if err := store.Delete(t.Context(), other, PlacementDeletion{KeepObjects: true, KeepImage: true}); !errors.Is(err, ErrPlacementTargetMismatch) {
		t.Fatalf("other provider: %v", err)
	}
}
