package appartifact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Content-addressed blobs (P22-B4, ADR-112). On a placement store each file is kept once per
// organization under its SHA-256, so a new revision copies only the files the placement does not
// already hold. Blobs are never shared across organizations. "_blobs" cannot be an app name, so
// blob keys never collide with a bundle prefix.

const blobLayout = "blobs"

var fileDigest = regexp.MustCompile(`^sha256:([0-9a-f]{64})$`)

// blobPrefix is the key prefix of one organization's blob for a file digest.
func blobPrefix(org, digest string) (string, error) {
	m := fileDigest.FindStringSubmatch(digest)
	if !organizationID.MatchString(org) || m == nil {
		return "", errors.New("artifacts: invalid organization or file digest")
	}
	return "release-artifacts/" + org + "/_blobs/" + m[1] + "/", nil
}

func blobPartKey(org, digest string, part int) string {
	prefix, _ := blobPrefix(org, digest) // inputs are validated by the receipt or the manifest
	return fmt.Sprintf("%s%d", prefix, part)
}

type blobReceipt struct {
	SHA256   string   `json:"sha256"`
	Size     int64    `json:"size"`
	Versions []string `json:"versions"`
}

// reuseBlob returns the part versions of a published blob for the file, after checking every part
// version still exists with its exact size. Any mismatch means the file is copied again.
func (s *ObjectStore) reuseBlob(ctx context.Context, org string, file appspec.ArtifactFile) ([]string, error) {
	prefix, err := blobPrefix(org, file.SHA256)
	if err != nil {
		return nil, err
	}
	obj, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(prefix + "complete.json")})
	if err != nil {
		return nil, objectError(err)
	}
	defer func() { _ = obj.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(obj.Body, maxObjectReceipt+1))
	var receipt blobReceipt
	if err != nil || len(raw) > maxObjectReceipt || json.Unmarshal(raw, &receipt) != nil ||
		receipt.SHA256 != file.SHA256 || receipt.Size != file.Size || len(receipt.Versions) != objectPartCount(file.Size) {
		return nil, errors.New("artifacts: invalid blob receipt")
	}
	for part, version := range receipt.Versions {
		head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(s.bucket), Key: aws.String(blobPartKey(org, file.SHA256, part)), VersionId: aws.String(version),
		})
		if err != nil || !immutableVersion(version) || head.ContentLength == nil || *head.ContentLength != objectPartSize(file.Size, part) {
			return nil, errors.New("artifacts: blob part is missing or changed")
		}
	}
	return receipt.Versions, nil
}

// publishBlob writes the blob receipt once. If another copy published it first, that receipt's
// versions are used, so every bundle names one set of parts per blob.
func (s *ObjectStore) publishBlob(ctx context.Context, org string, file appspec.ArtifactFile, versions []string) ([]string, error) {
	prefix, err := blobPrefix(org, file.SHA256)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(blobReceipt{SHA256: file.SHA256, Size: file.Size, Versions: versions})
	if err != nil {
		return nil, err
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(prefix + "complete.json"), Body: bytes.NewReader(raw),
		ContentLength: aws.Int64(int64(len(raw))), ContentType: aws.String("application/json"), IfNoneMatch: aws.String("*"),
	})
	if err == nil {
		return versions, nil
	}
	if existing, reuseErr := s.reuseBlob(ctx, org, file); reuseErr == nil {
		return existing, nil
	}
	return nil, fmt.Errorf("publish blob receipt: %w", err)
}

// DeleteBlob removes one organization's blob for a file digest: the receipt first, so a partly
// deleted blob is never reused, then every part version. A missing blob is a no-op.
func (s *ObjectStore) DeleteBlob(ctx context.Context, org, digest string) error {
	prefix, err := blobPrefix(org, digest)
	if err != nil {
		return err
	}
	if err := s.deleteVersions(ctx, prefix+"complete.json"); err != nil {
		return fmt.Errorf("delete blob receipt: %w", err)
	}
	return s.deleteVersions(ctx, prefix)
}

// BundleOrganization returns the organization a release bundle prefix belongs to.
func BundleOrganization(prefix string) (string, error) {
	parts := strings.Split(prefix, "/")
	if len(parts) < 3 || parts[0] != "release-artifacts" || !organizationID.MatchString(parts[1]) {
		return "", errors.New("artifacts: not a release bundle prefix")
	}
	return parts[1], nil
}
