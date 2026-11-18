package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/checkpoint"
)

// This environment is intentionally emulator-only. Never run fixture credentials or
// destructive test operations against a cloud endpoint.
func TestPgEncryptedS3CheckpointAcrossProcesses(t *testing.T) {
	endpoint, python := os.Getenv("SEMA_TEST_S3"), os.Getenv("SEMA_TEST_PYTHON")
	if endpoint == "" || python == "" {
		t.Skip("local S3/KMS emulator and Python required")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("SEMA_TEST_S3 must be an explicit loopback HTTP emulator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, o, record := checkpointLedger(t)
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "local-emulator", SecretAccessKey: "local-emulator"}, nil
	})
	s3client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Credentials: creds, RetryMaxAttempts: 1})
	kmsclient := kms.New(kms.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint), Credentials: creds, RetryMaxAttempts: 1})
	bucket := "checkpoint-" + strings.ToLower(time.Now().Format("150405000000000"))
	if _, err := s3client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		out, err := s3client.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
		if err == nil {
			for _, item := range out.Contents {
				_, _ = s3client.DeleteObject(context.Background(), &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: item.Key})
			}
		}
		_, _ = s3client.DeleteBucket(context.Background(), &s3.DeleteBucketInput{Bucket: aws.String(bucket)})
	})
	key, err := kmsclient.CreateKey(ctx, &kms.CreateKeyInput{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = kmsclient.ScheduleKeyDeletion(context.Background(), &kms.ScheduleKeyDeletionInput{KeyId: key.KeyMetadata.KeyId, PendingWindowInDays: aws.Int32(7)})
	})
	objects := checkpoint.S3{Client: s3client, Bucket: bucket}
	store := &checkpoint.Store{Objects: objects, Keys: checkpoint.KMS{Client: kmsclient, KeyARN: aws.ToString(key.KeyMetadata.Arn)}, Index: p, MaxBytes: 4096, Timeout: 5 * time.Second}
	// Process A exits before publishing; the only state given to B comes through storage.
	cmd := exec.CommandContext(ctx, python, "../../internal/checkpointtest/fake_engine.py", "export")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("export: %s %v", raw, err)
	}
	var fixture struct {
		Manifest json.RawMessage `json:"manifest"`
		Blob     []byte          `json:"blob"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	first, err := store.Save(ctx, o, record.Scope, fixture.Blob)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{first.BlobKey, first.ManifestKey} {
		ciphertext, err := objects.Get(ctx, key, 16384)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(ciphertext, []byte("private-test")) || bytes.Contains(ciphertext, []byte("engine_hex")) {
			t.Fatal("plaintext in S3")
		}
	}
	if err := objects.Put(ctx, first.BlobKey, []byte("overwrite")); err == nil {
		t.Fatal("conditional create was not enforced")
	}
	if _, err := p.TryBump(ctx, o.SessionID, 1, ReasonReassign, "replacement", "replacement", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, o, record.Scope, fixture.Blob); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal("old owner published", err)
	}
	o.LeaseEpoch = 2
	o.AgentID = "replacement"
	o.RunnerID = "replacement"
	// Fresh clients, no local store/cache retained by replacement.
	replacement := &checkpoint.Store{Objects: checkpoint.S3{Client: s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Credentials: creds, RetryMaxAttempts: 1}), Bucket: bucket}, Keys: store.Keys, Index: p, MaxBytes: 4096, Timeout: 5 * time.Second}
	blob, restored, err := replacement.Restore(ctx, o, record.Scope.Pins)
	if err != nil || restored.ID != first.ID || !bytes.Equal(blob, fixture.Blob) {
		t.Fatal("shared restore", err)
	}
	fixture.Blob = blob
	input, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(ctx, python, "../../internal/checkpointtest/fake_engine.py", "restore")
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "restored-pending-output" {
		t.Fatalf("restore process: %s %v", output, err)
	}
	// Delete newest committed state to exercise verified previous-record fallback over S3.
	newScope := record.Scope
	newScope.LeaseEpoch = 2
	newScope.StateEpoch++
	newest, err := replacement.Save(ctx, o, newScope, fixture.Blob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s3client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(newest.BlobKey)}); err != nil {
		t.Fatal(err)
	}
	_, restored, err = replacement.Restore(ctx, o, newScope.Pins)
	if err != nil || restored.ID != first.ID {
		t.Fatal("missing newest did not fall back", err)
	}
}
