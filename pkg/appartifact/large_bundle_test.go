package appartifact

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestUploadStatusRefusesBrokenPaginationCursors(t *testing.T) {
	for _, token := range []string{"", "repeated"} {
		t.Run("token-"+token, func(t *testing.T) {
			fixture := importVersionedFixture()
			store := importObjectStore(t, fixture, "source")
			spec := importSpec(t, map[string]string{"file": "data"})
			org := "org_" + strings.Repeat("1", 64)
			status, err := store.StartUpload(t.Context(), org, spec.Name, *spec.Artifacts)
			if err != nil {
				t.Fatal(err)
			}
			options := store.client.Options()
			previous := options.HTTPClient
			calls := 0
			options.HTTPClient = &http.Client{Transport: publicRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Query().Get("list-type") != "2" {
					return previous.Do(r)
				}
				calls++
				body := "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>" + token + "</NextContinuationToken></ListBucketResult>"
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			store.client = s3.New(options)
			_, err = store.UploadStatus(t.Context(), org, spec.Name, status.ID)
			wantCalls := 1
			if token != "" {
				wantCalls = 2
			}
			if err == nil || !strings.Contains(err.Error(), "listing cursor") || calls != wantCalls {
				t.Fatalf("broken cursor calls=%d, want %d: %v", calls, wantCalls, err)
			}
		})
	}
}

// Exercise the real status/receipt path at the size bound using shared fixture
// buffers. No 128 GiB transfer or hosted storage is claimed by this metadata test.
func TestMaximumBundleUploadStatusAcrossPages(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot}
	for i := range 256 {
		file := appspec.ArtifactFile{Path: fmt.Sprintf("file-%03d", i), SHA256: "sha256:" + strings.Repeat("0", 64)}
		if i == 0 {
			file.Size = appspec.MaxArtifactBytes
		}
		manifest.Files = append(manifest.Files, file)
	}
	status, err := store.StartUpload(t.Context(), org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	prefix, _ := ObjectPrefix(org, "echo", manifest)
	data := make([]byte, ObjectChunkBytes)
	for i, file := range manifest.Files {
		for part := range objectPartCount(file.Size) {
			fixture.objects["source/"+objectChunkKey(prefix, i, part)] = []objectVersion{{id: "fixture-version", data: data[:objectPartSize(file.Size, part)]}}
		}
	}
	status, err = store.UploadStatus(t.Context(), org, "echo", status.ID)
	if err != nil || status.Complete || status.Files[0].Offset != appspec.MaxArtifactBytes {
		t.Fatalf("paged full upload status: %+v %v", status.Files, err)
	}
	// A short part on a later page must stop contiguous resume progress.
	key := "source/" + objectChunkKey(prefix, 0, 2047)
	fixture.objects[key][0].data = data[:ObjectChunkBytes-1]
	status, err = store.UploadStatus(t.Context(), org, "echo", status.ID)
	if err != nil || status.Files[0].Offset != int64(2047)*ObjectChunkBytes {
		t.Fatalf("short later-page part: %+v %v", status.Files, err)
	}
	// An impossible number of keys must still fail closed, including after paging.
	fixture.objects["source/"+prefix+"chunks/extra"] = []objectVersion{{id: "extra"}}
	if _, err := store.UploadStatus(t.Context(), org, "echo", status.ID); err == nil {
		t.Fatal("accepted more objects than the manifest permits")
	}
}

func TestMaximumBundleCompletionReceiptAndGrants(t *testing.T) {
	fixture := importVersionedFixture()
	store := importObjectStore(t, fixture, "source")
	org := "org_" + strings.Repeat("1", 64)
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: appspec.MaxArtifactBytes, SHA256: "sha256:" + strings.Repeat("0", 64)}}}
	prefix, _ := ObjectPrefix(org, "echo", manifest)
	// A supported version identifier can be 1024 bytes and require JSON escaping.
	// It must survive publication/readback rather than silently become unreadable.
	versions := make([]string, objectPartCount(appspec.MaxArtifactBytes))
	for i := range versions {
		versions[i] = strings.Repeat("\x01", 1024)
	}
	receipt := objectReceipt{Prefix: prefix, Parts: [][]string{versions}}
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) <= 2<<20 {
		t.Fatal("fixture did not exercise the old receipt cap", err)
	}
	if err := store.publishReceipt(t.Context(), receipt, manifest); err != nil {
		t.Fatal(err)
	}
	got, err := store.readReceipt(t.Context(), prefix, manifest)
	if err != nil || len(got.Parts[0]) != len(versions) {
		t.Fatal("maximum receipt readback", err)
	}
	grants, err := store.DownloadGrants(t.Context(), org, "echo", manifest)
	if err != nil || len(grants[0].Parts) != len(versions) {
		t.Fatal("maximum grants", err)
	}
	encoded, err := json.Marshal(grants)
	if err != nil || len(encoded) > ArtifactGrantJSONLimit {
		t.Fatalf("grant encoding bytes=%d: %v", len(encoded), err)
	}
	// Malformed or oversized receipts still refuse.
	fixture.objects["source/"+prefix+"complete.json"] = []objectVersion{{id: "bad", data: []byte(strings.Repeat(" ", maxObjectReceipt+1))}}
	if _, err := store.readReceipt(t.Context(), prefix, manifest); err == nil {
		t.Fatal("accepted oversized receipt")
	}
}
