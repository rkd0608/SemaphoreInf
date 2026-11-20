package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestMinIOVersionedArtifactPreparation(t *testing.T) {
	endpoint := os.Getenv("SEMA_TEST_MINIO")
	if endpoint == "" {
		t.Skip("set SEMA_TEST_MINIO to a disposable MinIO endpoint")
	}
	u, err := objectURL(endpoint)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "" || u.RawQuery != "" {
		t.Fatal("MinIO fixture requires an explicit numeric loopback origin")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: os.Getenv("MINIO_ROOT_USER"), SecretAccessKey: os.Getenv("MINIO_ROOT_PASSWORD")}, nil
		}),
	})
	bucket := aws.String(fmt.Sprintf("artifact-test-%d", time.Now().UnixNano()))
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		t.Fatal(err)
	}
	objects, err := NewObjectStore(client, *bucket)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("fixture weights")
	digest := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights/data", Size: int64(len(payload)), SHA256: digest(payload)},
		{Path: "empty", SHA256: digest(nil)},
	}}
	spec.Artifacts = &manifest
	org := "org_" + strings.Repeat("1", 64)
	foreign := "org_" + strings.Repeat("2", 64)
	prefix, err := ObjectPrefix(org, spec.Name, manifest)
	if err != nil {
		t.Fatal(err)
	}
	put := func(path string, body []byte) string {
		t.Helper()
		out, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(body)})
		if err != nil || !immutableVersion(aws.ToString(out.VersionId)) {
			t.Fatalf("fixture put %s: %v", path, err)
		}
		return *out.VersionId
	}
	if _, err := objects.DownloadGrants(ctx, org, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("issued grants before completion: %v", err)
	}
	put("empty", nil)
	corrupt := bytes.Clone(payload)
	corrupt[0] ^= 1
	put("weights/data", corrupt)
	if err := objects.Complete(ctx, org, spec.Name, manifest); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("completed incorrect object: %v", err)
	}
	if _, err := objects.DownloadGrants(ctx, org, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("wrong bytes left a completion receipt: %v", err)
	}
	exact := put("weights/data", payload)
	var publishers sync.WaitGroup
	for range 2 {
		publishers.Go(func() {
			if err := objects.Complete(ctx, org, spec.Name, manifest); err != nil {
				t.Errorf("complete exact bundle: %v", err)
			}
		})
	}
	publishers.Wait()
	versions, err := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: bucket, Prefix: aws.String(prefix + "complete.json")})
	if err != nil || len(versions.Versions) != 1 {
		t.Fatalf("expected one completion receipt version: %v", err)
	}
	put("weights/data", corrupt)
	if err := objects.Complete(ctx, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := objects.DownloadGrants(ctx, foreign, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("issued grants for a foreign bundle: %v", err)
	}
	grants, err := objects.DownloadGrants(ctx, org, spec.Name, manifest)
	if err != nil || len(grants) != 2 || grants[1].Version != exact {
		t.Fatalf("grants did not pin the verified versions: %v", err)
	}
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	// Change the signed version to a different real version. MinIO must refuse the signature.
	tampered := append([]ObjectGrant(nil), grants...)
	badURL, err := url.Parse(tampered[1].URL)
	if err != nil {
		t.Fatal("invalid signed fixture URL")
	}
	q := badURL.Query()
	q.Set("versionId", tampered[0].Version)
	badURL.RawQuery = q.Encode()
	tampered[1].Version = tampered[0].Version
	tampered[1].URL = badURL.String()
	if _, err := local.PrepareFromObjects(ctx, org, spec, tampered); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("tampered grant was accepted or failed unexpectedly: %v", err)
	}
	if _, err := local.Verify(ctx, org, spec); err == nil {
		t.Fatal("failed preparation left a mountable bundle")
	}
	want, _ := manifest.Digest()
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		specPath := filepath.Join(t.TempDir(), "app.json")
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(specPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		signed, err := json.Marshal(grants)
		if err != nil {
			t.Fatal("could not encode signed grants")
		}
		command := exec.CommandContext(ctx, binary, "prepare-artifacts", "--org", org, "--spec", specPath,
			"--artifact-root", root, "--object-grants-stdin")
		command.Stdin = bytes.NewReader(signed)
		raw, err = command.Output()
		var result struct {
			Digest string `json:"artifact_manifest_sha256"`
		}
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Digest != want {
			t.Fatalf("CPU preparation command did not publish the expected digest: %v", err)
		}
	} else if id, err := local.PrepareFromObjects(ctx, org, spec, grants); err != nil || id != want {
		t.Fatalf("prepare exact bundle: %v", err)
	}
	mount, err := local.Verify(ctx, org, spec)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(mount, "weights/data"))
	if err != nil || !bytes.Equal(content, payload) {
		t.Fatalf("worker read the wrong bytes: %v", err)
	}
}
