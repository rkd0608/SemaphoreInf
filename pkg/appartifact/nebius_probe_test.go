package appartifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// The Nebius placement copy probe (R6 run s5-20261122-1526-cecc refused every copy and lost the
// cause). It runs only when an operator supplies a real placement bucket and a short-lived key
// in the process environment; the driver is infra/validation/nebius_copy_probe.py. Each S3
// behaviour the copy relies on is tried on its own, then the real CopyBundle, so the report
// names the step that fails. Everything is written under a random organization prefix that is
// deleted, and verified empty, before the test ends.

const probeEnv = "SEMA_NEBIUS_PROBE"

type probeStep struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type probeReport struct {
	Endpoint string      `json:"endpoint"`
	Bucket   string      `json:"bucket"`
	Prefix   string      `json:"prefix"`
	Steps    []probeStep `json:"steps"`
	Cleaned  bool        `json:"cleaned"`
	Leftover int         `json:"leftover_versions"`
}

func (r *probeReport) record(name string, err error) {
	step := probeStep{Name: name, OK: err == nil}
	if err != nil {
		step.Error = err.Error()
	}
	r.Steps = append(r.Steps, step)
}

// probePlacementClient builds the placement client exactly as cmd/sema-app's s3ArtifactStore
// does; extra options isolate one candidate fix at a time.
func probePlacementClient(endpoint, region, key, secret string, extra ...func(*s3.Options)) *s3.Client {
	return s3.New(s3.Options{
		Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: key, SecretAccessKey: secret}, nil
		}),
	}, extra...)
}

func whenRequired(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
}

func TestNebiusPlacementCopyProbe(t *testing.T) {
	prefix := os.Getenv(probeEnv)
	endpoint, region, bucket := os.Getenv(prefix+"_ENDPOINT"), os.Getenv(prefix+"_REGION"), os.Getenv(prefix+"_BUCKET")
	key, secret, reportPath := os.Getenv(prefix+"_ACCESS_KEY"), os.Getenv(prefix+"_SECRET_KEY"), os.Getenv(prefix+"_REPORT")
	minio := os.Getenv("SEMA_TEST_MINIO")
	if prefix == "" || minio == "" {
		t.Skip("operator probe: run infra/validation/nebius_copy_probe.py")
	}
	if endpoint == "minio" { // the driver's dry run: the run's own MinIO stands in for Nebius
		endpoint, key, secret = minio, os.Getenv("MINIO_ROOT_USER"), os.Getenv("MINIO_ROOT_PASSWORD")
		bucket = probeMinIOSource(t, t.Context(), minio).bucket
	}
	// HTTPS for a real placement; a numeric loopback HTTP endpoint only for the driver's dry run.
	u, err := objectURL(endpoint)
	if err != nil || (u.Scheme != "https" && !net.ParseIP(u.Hostname()).IsLoopback()) || region == "" || bucket == "" ||
		key == "" || secret == "" || reportPath == "" {
		t.Fatal("probe needs an HTTPS endpoint, region, bucket, access key, secret and report path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	org := "org_" + hex.EncodeToString(raw)
	root := "release-artifacts/" + org + "/"
	report := &probeReport{Endpoint: endpoint, Bucket: bucket, Prefix: root}
	client := probePlacementClient(endpoint, region, key, secret)
	t.Cleanup(func() { probeCleanup(t, client, bucket, root, report, reportPath) })

	put := func(c *s3.Client, name string, in *s3.PutObjectInput) {
		in.Bucket, in.Key = aws.String(bucket), aws.String(root+"probe/"+name)
		out, err := c.PutObject(ctx, in)
		if err == nil && !immutableVersion(aws.ToString(out.VersionId)) {
			err = fmt.Errorf("no immutable version id (got %q)", aws.ToString(out.VersionId))
		}
		report.record(name, err)
	}
	data := []byte("semaphore placement probe")
	digest := sha256.Sum256(data)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	strict := probePlacementClient(endpoint, region, key, secret, whenRequired)

	// 1. Plain write, default SDK checksum behaviour over HTTPS.
	put(client, "put-default", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data)))})
	// 2. As putPart writes every part: an explicit SHA-256 content checksum.
	put(client, "put-sha256", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), ChecksumSHA256: aws.String(checksum)})
	// 3. As receipts are published: a conditional create.
	put(client, "put-if-none-match", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), IfNoneMatch: aws.String("*")})
	// 4-6. The same three with checksums only when required (the candidate client fix).
	put(strict, "put-default-when-required", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data)))})
	put(strict, "put-sha256-when-required", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), ChecksumSHA256: aws.String(checksum)})
	put(strict, "put-if-none-match-when-required", &s3.PutObjectInput{Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), IfNoneMatch: aws.String("*")})
	// 7. A second conditional create of the same key must be refused (412), as receipts rely on.
	_, err = client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(root + "probe/put-if-none-match"),
		Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), IfNoneMatch: aws.String("*"),
	})
	if err == nil {
		err = errors.New("a second conditional create was accepted")
	} else if strings.Contains(err.Error(), "PreconditionFailed") || strings.Contains(err.Error(), "412") {
		err = nil
	}
	report.record("if-none-match-refuses-overwrite", err)

	// 8-9. The real copy from a local MinIO platform store, with each client.
	source := probeMinIOSource(t, ctx, minio)
	spec, manifest, files := placementFixture(t)
	probePublish(t, ctx, source, org, spec.Name, manifest, files)
	for _, c := range []struct {
		name   string
		client *s3.Client
	}{{"copy-bundle-default", client}, {"copy-bundle-when-required", strict}} {
		target, err := NewObjectStore(c.client, bucket)
		if err == nil {
			_, err = source.CopyBundle(ctx, target, org, spec.Name, manifest)
		}
		report.record(c.name, err)
		if err == nil { // the second copy must start from nothing to exercise the writes again
			err = target.deleteVersions(ctx, root)
			report.record(c.name+"-cleanup", err)
		}
	}
	for _, s := range report.Steps {
		t.Logf("%-36s ok=%v %s", s.Name, s.OK, s.Error)
	}
}

// probeMinIOSource is a versioned platform bucket on the run's disposable loopback MinIO.
func probeMinIOSource(t *testing.T, ctx context.Context, endpoint string) *ObjectStore {
	t.Helper()
	u, err := objectURL(endpoint)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("the probe's source store must be a numeric loopback MinIO")
	}
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: os.Getenv("MINIO_ROOT_USER"), SecretAccessKey: os.Getenv("MINIO_ROOT_PASSWORD")}, nil
		}),
	})
	b := aws.String(fmt.Sprintf("probe-platform-%d", time.Now().UnixNano()))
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

func probePublish(t *testing.T, ctx context.Context, platform *ObjectStore, org, app string, m appspec.ArtifactManifest, files map[string][]byte) {
	t.Helper()
	prefix, err := ObjectPrefix(org, app, m)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range files {
		if _, err := platform.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(platform.bucket),
			Key:    aws.String(prefix + "files/" + path), Body: bytes.NewReader(data),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.Complete(ctx, org, app, m); err != nil {
		t.Fatal(err)
	}
}

// probeCleanup deletes every version under the probe's prefix, counts what is left, and writes
// the report. It runs even when a step failed.
func probeCleanup(t *testing.T, client *s3.Client, bucket, root string, report *probeReport, path string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	store, err := NewObjectStore(client, bucket)
	if err == nil {
		err = store.deleteVersions(ctx, root)
	}
	if err != nil {
		t.Errorf("probe cleanup: %v", err)
	}
	out, listErr := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(bucket), Prefix: aws.String(root)})
	if listErr != nil {
		t.Errorf("probe cleanup listing: %v", listErr)
		report.Leftover = -1
	} else {
		report.Leftover = len(out.Versions) + len(out.DeleteMarkers)
	}
	report.Cleaned = err == nil && listErr == nil && report.Leftover == 0
	if !report.Cleaned {
		t.Errorf("probe objects remain under %s (%d versions)", root, report.Leftover)
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		t.Errorf("probe report: %v", err)
	}
}
