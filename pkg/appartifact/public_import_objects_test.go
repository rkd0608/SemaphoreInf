package appartifact

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Run the real SDK through the existing versioned-store fixture without sockets.
func importObjectStore(t *testing.T, f *versionedS3, bucket string) *ObjectStore {
	t.Helper()
	endpoint := "https://store.example"
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture-only"}, nil
		}),
		HTTPClient: &http.Client{Transport: publicRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Body == nil {
				r = r.Clone(r.Context())
				r.Body = http.NoBody
			}
			recorder := httptest.NewRecorder()
			f.ServeHTTP(recorder, r)
			return recorder.Result(), nil
		})},
	})
	store, err := NewObjectStore(client, bucket)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
func importVersionedFixture() *versionedS3 {
	return &versionedS3{objects: map[string][]objectVersion{}, keys: map[string]bool{}}
}
func TestPublicImportObjectStoreRetryReuseAndPlacement(t *testing.T) {
	fake := importVersionedFixture()
	store := importObjectStore(t, fake, "source")
	target := importObjectStore(t, fake, "placement")
	contents := map[string]string{"a": "weights", "b": "config", "empty": ""}
	spec := importSpec(t, contents)
	sources := map[string]string{"a": "https://models.example/a", "b": "https://models.example/b", "empty": "https://models.example/empty"}
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	hits := map[string]int{}
	fail := true
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		hits[key]++
		if key == "b" && fail {
			return nil, errors.New("interrupted")
		}
		data := contents[key]
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data)), Request: r}, nil
	})
	org := "org_" + strings.Repeat("1", 64)
	prefix, _ := ObjectPrefix(org, spec.Name, *spec.Artifacts)
	if _, _, err := store.PreparePublic(t.Context(), org, spec, sources, p); !errors.Is(err, ErrPublicImport) {
		t.Fatal(err)
	}
	if _, err := store.readReceipt(t.Context(), prefix, *spec.Artifacts); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("partial bundle published: %v", err)
	}
	fail = false
	id, report, err := store.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.Reused != 1 || report.Downloaded != 2 || hits["a"] != 1 {
		t.Fatalf("%s %+v %v hits=%v", id, report, err, hits)
	}
	want, _ := spec.Artifacts.Digest()
	if id != want {
		t.Fatal("manifest identity differs")
	}
	// Ordinary upload/status/completion uses precisely the imported receipt.
	status, err := store.StartUpload(t.Context(), org, spec.Name, *spec.Artifacts)
	if err != nil || !status.Complete || status.ID != id {
		t.Fatalf("local upload status %+v %v", status, err)
	}
	if _, err := store.CompleteUpload(t.Context(), org, spec.Name, id); err != nil {
		t.Fatal(err)
	}
	before := hits["a"] + hits["b"] + hits["empty"]
	_, report, err = store.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.Reused != 3 || report.Downloaded != 0 || hits["a"]+hits["b"]+hits["empty"] != before {
		t.Fatalf("redeploy %+v %v", report, err)
	}
	// A fresh placement consumes the same version-pinned source receipt.
	if _, err := store.CopyBundle(t.Context(), target, org, spec.Name, *spec.Artifacts); err != nil {
		t.Fatal(err)
	}
	receipt, err := target.readReceipt(t.Context(), prefix, *spec.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	for i, file := range spec.Artifacts.Canonical().Files {
		var body strings.Builder
		for part := range receipt.Parts[i] {
			b, err := target.readChunk(t.Context(), receipt, i, file, part)
			if err != nil {
				t.Fatal(err)
			}
			body.Write(b)
		}
		if body.String() != contents[file.Path] {
			t.Fatal("placement bytes differ")
		}
	}
	_, puts := fake.stats()
	if _, err := store.CopyBundle(t.Context(), target, org, spec.Name, *spec.Artifacts); err != nil {
		t.Fatal(err)
	}
	_, after := fake.stats()
	if after != puts {
		t.Fatal("identical placement copied content again")
	}
	contents["b"] = "new config"
	spec = importSpec(t, contents)
	_, report, err = store.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.Reused != 2 || report.Downloaded != 1 {
		t.Fatalf("changed-file import %+v %v", report, err)
	}
	other := "org_" + strings.Repeat("2", 64)
	if err := store.VerifyCompleted(t.Context(), other, spec); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("foreign access %v", err)
	}
	_, report, err = store.PreparePublic(t.Context(), other, spec, sources, p)
	if err != nil || report.Reused != 0 || report.Downloaded != 3 {
		t.Fatalf("tenant cache %+v %v", report, err)
	}
}
func TestPublicImportObjectStoreCorruptionDoesNotPublish(t *testing.T) {
	fake := importVersionedFixture()
	store := importObjectStore(t, fake, "source")
	spec := importSpec(t, map[string]string{"file": "good"})
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("evil")), ContentLength: 4, Request: r}, nil
	})
	org := "org_" + strings.Repeat("1", 64)
	if _, _, err := store.PreparePublic(t.Context(), org, spec, map[string]string{"file": "https://models.example/file"}, p); !errors.Is(err, ErrPublicImport) {
		t.Fatal(err)
	}
	if err := store.VerifyCompleted(t.Context(), org, spec); !errors.Is(err, ErrUploadNotFound) {
		t.Fatal("corrupt bundle published", err)
	}
	if fake.count("source/release-artifacts/"+org+"/_blobs/") != 0 {
		t.Fatal("corrupt source became a blob")
	}
}

func TestPublicImportObjectStoreMultipartAndCancellation(t *testing.T) {
	fake := importVersionedFixture()
	store := importObjectStore(t, fake, "source")
	body := strings.Repeat("w", ObjectChunkBytes+3)
	spec := importSpec(t, map[string]string{"weights": body})
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	org := "org_" + strings.Repeat("1", 64)
	sources := map[string]string{"weights": "https://models.example/weights"}
	id, report, err := store.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.DownloadedBytes != int64(len(body)) {
		t.Fatalf("multipart %s %+v %v", id, report, err)
	}
	prefix, _ := ObjectPrefix(org, spec.Name, *spec.Artifacts)
	receipt, err := store.readReceipt(t.Context(), prefix, *spec.Artifacts)
	if err != nil || len(receipt.Parts) != 1 || len(receipt.Parts[0]) != 2 {
		t.Fatalf("parts %+v %v", receipt, err)
	}
	var got strings.Builder
	got.Write(readAllChunks(t, store, receipt, 0, spec.Artifacts.Files[0]))
	if got.String() != body {
		t.Fatal("multipart bytes changed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, puts := fake.stats()
	if _, _, err := store.PreparePublic(ctx, "org_"+strings.Repeat("2", 64), spec, sources, p); err == nil {
		t.Fatal("cancelled import succeeded")
	}
	_, after := fake.stats()
	if after != puts {
		t.Fatal("cancelled import wrote objects")
	}
}

// readAllChunks reads every part of one chunked file in order.
func readAllChunks(t *testing.T, store *ObjectStore, receipt objectReceipt, index int, file appspec.ArtifactFile) []byte {
	t.Helper()
	var out []byte
	for part := range receipt.Parts[index] {
		b, err := store.readChunk(t.Context(), receipt, index, file, part)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	return out
}
