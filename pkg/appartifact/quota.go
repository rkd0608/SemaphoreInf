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
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"io"
	"strings"
	"time"
)

// UseQuota is configured before serving; it applies to this exact storage endpoint/bucket.
func (s *ObjectStore) UseQuota(q ObjectQuota) error {
	if q == nil {
		return errors.New("artifacts: durable storage quota required")
	}
	s.quota = q
	options := s.client.Options()
	endpoint := ""
	if options.BaseEndpoint != nil {
		endpoint = *options.BaseEndpoint
	}
	sum := sha256.Sum256([]byte(s.bucket + "\x00" + options.Region + "\x00" + endpoint))
	s.quotaScope = hex.EncodeToString(sum[:])
	return nil
}

func (s *ObjectStore) reserveObject(ctx context.Context, key string, size int64) error {
	if s.quota == nil {
		return nil
	}
	org, err := BundleOrganization(key)
	if err != nil {
		return err
	}
	return s.quota.ReserveArtifactObject(ctx, s.quotaScope, org, key, size, time.Now().Add(objectUploadTTL))
}

func (s *ObjectStore) uploadKeys(ctx context.Context, org, prefix string) (map[string]string, error) {
	if s.quota == nil {
		return nil, nil
	}
	return s.quota.ArtifactUploadKeys(ctx, s.quotaScope, org, prefix)
}

func uploadContentKey(canonical, checksum string) (string, error) {
	// Keep repair attempts separate: replaying the same checksum can only create
	// one object; a corrected chunk gets another reserved, write-once object.
	raw, err := decodeUploadChecksum(checksum)
	if err != nil {
		return "", err
	}
	return strings.Replace(canonical, "/chunks/", "/upload-attempts/", 1) + "/" + fmt.Sprintf("%x", raw), nil
}

func decodeUploadChecksum(checksum string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(checksum)
	if err != nil || len(raw) != sha256.Size || base64.StdEncoding.EncodeToString(raw) != checksum {
		return nil, ErrUploadConflict
	}
	return raw, nil
}

// StorageScope identifies the exact configured bucket and endpoint, not a
// credential identity. All processes accessing it must share the same ledger.
func (s *ObjectStore) StorageScope() string { return s.quotaScope }

func (s *ObjectStore) physicalKey(ctx context.Context, key string) (string, error) {
	if s.quota == nil {
		return key, nil
	}
	org, err := BundleOrganization(key)
	if err != nil {
		return "", err
	}
	return s.quota.ArtifactObjectKey(ctx, s.quotaScope, org, key)
}

func (s *ObjectStore) getObject(ctx context.Context, in *s3.GetObjectInput) (*s3.GetObjectOutput, error) {
	key, err := s.physicalKey(ctx, aws.ToString(in.Key))
	if err != nil {
		return nil, err
	}
	copy := *in
	copy.Key = &key
	out, err := s.client.GetObject(ctx, &copy)
	if err == nil && out.Metadata["sema-retired"] == "true" {
		_ = out.Body.Close()
		return nil, ErrUploadNotFound
	}
	return out, err
}
func (s *ObjectStore) headObject(ctx context.Context, in *s3.HeadObjectInput) (*s3.HeadObjectOutput, error) {
	key, err := s.physicalKey(ctx, aws.ToString(in.Key))
	if err != nil {
		return nil, err
	}
	copy := *in
	copy.Key = &key
	out, err := s.client.HeadObject(ctx, &copy)
	if err == nil && out.Metadata["sema-retired"] == "true" {
		return nil, ErrUploadNotFound
	}
	return out, err
}

// putOnce reserves BEFORE sending any bytes. A distinct physical generation
// permits recreating a deleted canonical key without ever reopening an old URL.
func (s *ObjectStore) putOnce(ctx context.Context, key string, data []byte, reserved int64) (string, error) {
	if int64(len(data)) > reserved {
		return "", errArtifactMismatch
	}
	org, err := BundleOrganization(key)
	if err != nil {
		return "", err
	}
	if s.quota != nil {
		if err := s.VerifyQuotaStorage(ctx); err != nil {
			return "", err
		}
		nonce := make([]byte, 16)
		if _, err = rand.Read(nonce); err != nil {
			return "", err
		}
		key, err = s.quota.SelectArtifactObject(ctx, s.quotaScope, org, key, key+"/_writes/"+hex.EncodeToString(nonce), reserved)
		if err != nil {
			return "", err
		}
	}
	digest := sha256.Sum256(data)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	var version string
	write := func() error {
		out, writeErr := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))), ChecksumSHA256: &checksum, IfNoneMatch: aws.String("*")})
		if writeErr == nil {
			version = aws.ToString(out.VersionId)
			if !immutableVersion(version) {
				return errors.New("artifact store has no immutable version")
			}
			return nil
		}
		// Covers conditional races and responses lost after storage committed. Read
		// back the exact bytes, not merely Content-Length or an untrusted ETag.
		obj, readErr := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
		if readErr != nil {
			return writeErr
		}
		defer obj.Body.Close()
		if obj.Metadata["sema-retired"] == "true" || obj.ContentLength == nil || *obj.ContentLength != int64(len(data)) || !immutableVersion(aws.ToString(obj.VersionId)) {
			return writeErr
		}
		sum := sha256.New()
		n, readErr := io.Copy(sum, io.LimitReader(contextReader{ctx, obj.Body}, int64(len(data))+1))
		if readErr != nil || n != int64(len(data)) || !bytes.Equal(sum.Sum(nil), digest[:]) {
			return writeErr
		}
		version = aws.ToString(obj.VersionId)
		return nil
	}
	if s.quota == nil {
		err = write()
	} else {
		err = s.quota.WriteArtifactObject(ctx, s.quotaScope, org, key, reserved, write)
	}
	return version, err
}
