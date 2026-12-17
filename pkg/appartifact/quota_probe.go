package appartifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// VerifyQuotaStorage refuses unsupported endpoints before granting any tenant
// write. A successful S3-compatible PUT is not proof that it honored a condition.
// Probes use a fresh operator-owned prefix, never customer content or URLs.
func (s *ObjectStore) VerifyQuotaStorage(ctx context.Context) error {
	s.quotaProbeOnce.Do(func() { s.quotaProbeErr = s.verifyQuotaStorage(ctx) })
	return s.quotaProbeErr
}
func (s *ObjectStore) verifyQuotaStorage(ctx context.Context) (result error) {
	versioning, err := s.client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &s.bucket})
	if err != nil {
		return err
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		return errors.New("artifact quota requires enabled bucket versioning")
	}
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	prefix := "quota-probes/" + hex.EncodeToString(nonce) + "/"
	key := prefix + "conditional"
	defer func() {
		if err := s.deleteVersions(ctx, prefix); err != nil && result == nil {
			result = errors.New("artifact quota capability probe cleanup failed")
		}
	}()
	put := func(data []byte, none, match *string) (*s3.PutObjectOutput, error) {
		return s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), IfNoneMatch: none, IfMatch: match})
	}
	// A zero-byte grant cannot rely on a signed Content-Length header, so
	// checksum enforcement is part of the storage quota boundary as well.
	checksumKey := prefix + "checksum"
	wrongDigest := sha256.Sum256([]byte("b"))
	wrongChecksum := base64.StdEncoding.EncodeToString(wrongDigest[:])
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &checksumKey, Body: bytes.NewReader([]byte("a")), ContentLength: aws.Int64(1), ChecksumSHA256: &wrongChecksum, IfNoneMatch: aws.String("*")})
	var checksumError smithy.APIError
	if !errors.As(err, &checksumError) || (checksumError.ErrorCode() != "BadDigest" && checksumError.ErrorCode() != "XAmzContentChecksumMismatch") {
		code := "no-service-error"
		if checksumError != nil {
			code = checksumError.ErrorCode()
		}
		return fmt.Errorf("artifact store did not prove SHA-256 checksum refusal (code %q)", code)
	}
	if _, err = s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &checksumKey}); !errors.Is(objectError(err), ErrUploadNotFound) {
		return errors.New("artifact store retained a payload after checksum refusal")
	}
	first, err := put([]byte("a"), aws.String("*"), nil)
	if err != nil {
		return err
	}
	if !immutableVersion(aws.ToString(first.VersionId)) {
		return errors.New("artifact quota probe has no immutable version")
	}
	refused := preconditionRefused
	if _, err = put([]byte("b"), aws.String("*"), nil); !refused(err) {
		return fmt.Errorf("artifact store did not enforce If-None-Match (%s)", probeOutcome(err))
	}
	if _, err = put(nil, nil, aws.String("\"not-the-current-etag\"")); !refused(err) {
		return fmt.Errorf("artifact store did not enforce If-Match (%s)", probeOutcome(err))
	}
	version, err := s.tombstone(ctx, key)
	if err != nil {
		return err
	}
	if _, err = put([]byte("c"), aws.String("*"), nil); !refused(err) {
		return fmt.Errorf("artifact store allowed a payload past its deletion fence (%s)", probeOutcome(err))
	}
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return err
	}
	if aws.ToString(head.VersionId) != version || head.ContentLength == nil || *head.ContentLength != 0 || head.Metadata["sema-retired"] != "true" {
		return errors.New("artifact deletion fence did not retain its immutable identity")
	}
	return nil
}

// preconditionRefused reports a conditional write the store refused. HTTP 412 is the refusal
// whatever the store calls it: S3 says PreconditionFailed, Nebius says KeyAlreadyExists. Any
// other answer, an accepted write above all, fails the probe.
func preconditionRefused(err error) bool {
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusPreconditionFailed {
		return true
	}
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "PreconditionFailed"
}

// probeOutcome describes what the store answered instead of a precondition refusal: an
// accepted write, a service error code with its HTTP status, or a transport failure. It never
// includes request content or credentials.
func probeOutcome(err error) string {
	if err == nil {
		return "write accepted"
	}
	status := 0
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &response) {
		status = response.HTTPStatusCode()
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		return fmt.Sprintf("code %q, HTTP %d", api.ErrorCode(), status)
	}
	if status != 0 {
		return fmt.Sprintf("HTTP %d without a service error code", status)
	}
	return "no HTTP response: " + truncateProbeError(err.Error())
}

func truncateProbeError(text string) string {
	if len(text) > 200 {
		return text[:200]
	}
	return text
}
