package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Placement copies with content-addressed blobs against real MinIO: versioned parts, conditional
// receipts, HEAD by version, signed downloads of blob keys, and versioned deletes.
func TestMinIOPlacementCopyReusesBlobsAndDeletes(t *testing.T) {
	endpoint := os.Getenv("SEMA_TEST_MINIO")
	if endpoint == "" {
		t.Skip("set SEMA_TEST_MINIO to a disposable MinIO endpoint")
	}
	u, err := objectURL(endpoint)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("MinIO fixture requires a numeric loopback origin")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: os.Getenv("MINIO_ROOT_USER"), SecretAccessKey: os.Getenv("MINIO_ROOT_PASSWORD")}, nil
		}),
	})
	bucket := func(name string) *ObjectStore {
		t.Helper()
		b := aws.String(fmt.Sprintf("%s-%d", name, time.Now().UnixNano()))
		if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
			Bucket: b, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
		}); err != nil {
			t.Fatal(err)
		}
		store, err := NewObjectStore(client, *b)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	platform, placement := bucket("platform"), bucket("placement")
	spec, manifest, files := placementFixture(t)
	org := "org_" + strings.Repeat("9", 64)
	publish := func(m appspec.ArtifactManifest, contents map[string][]byte) {
		t.Helper()
		prefix, _ := ObjectPrefix(org, spec.Name, m)
		for path, data := range contents {
			if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(platform.bucket), Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(data)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := platform.Complete(ctx, org, spec.Name, m); err != nil {
			t.Fatal(err)
		}
		if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, m); err != nil {
			t.Fatal(err)
		}
	}
	versions := func(prefix string) int {
		t.Helper()
		out, err := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(placement.bucket), Prefix: aws.String(prefix)})
		if err != nil {
			t.Fatal(err)
		}
		return len(out.Versions) + len(out.DeleteMarkers)
	}
	publish(manifest, files)
	prefix, err := ObjectPrefix(org, spec.Name, manifest)
	if err != nil {
		t.Fatal(err)
	}
	orgPrefix := "release-artifacts/" + org + "/"
	initialVersions := versions(orgPrefix)
	if initialVersions == 0 {
		t.Fatal("initial placement copy wrote no objects")
	}
	if copied, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest); err != nil || copied != prefix {
		t.Fatalf("repeat placement copy: %s %v", copied, err)
	}
	if repeated := versions(orgPrefix); repeated != initialVersions {
		t.Fatalf("repeat placement copy changed object versions: %d -> %d", initialVersions, repeated)
	}
	blobs := "release-artifacts/" + org + "/_blobs/"
	before := versions(blobs)
	changed := map[string][]byte{}
	for path, data := range files {
		changed[path] = data
	}
	changed["config.json"] = []byte(`{"layers":4}`)
	next := appspec.ArtifactManifest{MountPath: manifest.MountPath}
	for _, f := range manifest.Files {
		data := changed[f.Path]
		next.Files = append(next.Files, appspec.ArtifactFile{Path: f.Path, Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))})
	}
	next = next.Canonical()
	publish(next, changed)
	// Only the changed file's one part and its blob receipt were added to the blobs.
	if got := versions(blobs) - before; got != 2 {
		t.Fatalf("second revision added %d blob objects, want 2", got)
	}
	// A worker downloads revision two from real signed blob URLs.
	grants, err := placement.DownloadGrants(ctx, org, spec.Name, next)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	s := spec
	s.Artifacts = &next
	if _, err := local.PrepareFromObjects(ctx, org, s, grants); err != nil {
		t.Fatal(err)
	}
	mount, err := local.Verify(ctx, org, s)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(mount, "config.json")); err != nil || string(got) != `{"layers":4}` {
		t.Fatalf("worker read %q %v", got, err)
	}
	// Deletes remove every version of the bundle and of an unshared blob.
	firstPrefix, _ := ObjectPrefix(org, spec.Name, manifest)
	if err := placement.DeleteBundle(ctx, firstPrefix); err != nil {
		t.Fatal(err)
	}
	if n := versions(firstPrefix); n != 0 {
		t.Fatalf("%d bundle versions survived", n)
	}
	var oldConfig string
	for _, f := range manifest.Files {
		if f.Path == "config.json" {
			oldConfig = f.SHA256
		}
	}
	if err := placement.DeleteBlob(ctx, org, oldConfig); err != nil {
		t.Fatal(err)
	}
	blob, _ := blobPrefix(org, oldConfig)
	if n := versions(blob); n != 0 {
		t.Fatalf("%d blob versions survived", n)
	}
	if _, err := placement.DownloadGrants(ctx, org, spec.Name, next); err != nil {
		t.Fatalf("revision two lost its files: %v", err)
	}
}
