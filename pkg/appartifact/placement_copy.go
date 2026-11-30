package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Placement copies (P22-B4, ADR-112). Preparation copies a completed bundle from the platform's
// store into each allowed placement's own versioned bucket. The target store is constructed with
// only that placement's endpoint and credentials, so a worker on the placement is later signed a
// grant from its own store and never sees the platform store's endpoint or keys.

// CopyBundle copies the completed bundle for org/app/manifest into target and returns the target
// prefix. It reads exactly the source versions the completion receipt names, verifies each file's
// SHA-256 across all its parts, writes every 16 MiB part with a SHA-256 content checksum, and
// publishes the target's own receipt only after every file verified. A target that already holds
// a completed copy is only verified.
func (s *ObjectStore) CopyBundle(ctx context.Context, target *ObjectStore, org, app string, manifest appspec.ArtifactManifest) (string, error) {
	if target == nil || target == s {
		return "", errors.New("artifacts: a distinct placement store is required")
	}
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		return "", err
	}
	if _, err := target.readReceipt(ctx, prefix, manifest); err == nil {
		return prefix, nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return "", err
	}
	source, err := s.readReceipt(ctx, prefix, manifest)
	if err != nil {
		return "", err
	}
	files := manifest.Canonical().Files
	copied := objectReceipt{Prefix: prefix, Parts: make([][]string, len(files)), Layout: blobLayout}
	for i, file := range files {
		versions, err := target.reuseBlob(ctx, org, file)
		if err != nil {
			versions, err = s.copyBlob(ctx, target, org, prefix, source, i, file)
		}
		if err != nil {
			return "", fmt.Errorf("copy artifact %s: %w", file.Path, err)
		}
		copied.Parts[i] = versions
	}
	if err := target.publishReceipt(ctx, copied, manifest); err != nil {
		return "", err
	}
	return prefix, nil
}

// copyBlob streams one file part by part into the organization's blob for its SHA-256, publishes
// the blob receipt after the whole file verified, and returns the part versions.
func (s *ObjectStore) copyBlob(ctx context.Context, target *ObjectStore, org, prefix string, source objectReceipt, index int, file appspec.ArtifactFile) ([]string, error) {
	sum := sha256.New()
	versions := make([]string, 0, objectPartCount(file.Size))
	emit := func(part int, data []byte) error {
		version, err := target.putPart(ctx, blobPartKey(org, file.SHA256, part), data, sum)
		if err == nil {
			versions = append(versions, version)
		}
		return err
	}
	var err error
	if len(source.Parts) == 0 {
		err = s.readWholeObject(ctx, prefix+"files/"+file.Path, source.Versions[index], file.Size, emit)
	} else {
		err = s.readChunks(ctx, source, index, file, emit)
	}
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("sha256:%x", sum.Sum(nil)) != file.SHA256 {
		return nil, errArtifactMismatch
	}
	return target.publishBlob(ctx, org, file, versions)
}

func (s *ObjectStore) openVersion(ctx context.Context, key, version string, size int64) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), VersionId: aws.String(version)})
	if err != nil {
		return nil, objectError(err)
	}
	if aws.ToString(obj.VersionId) != version || obj.ContentLength == nil || *obj.ContentLength != size {
		_ = obj.Body.Close()
		return nil, errArtifactMismatch
	}
	return obj.Body, nil
}

// readWholeObject splits one verified single-object file into upload-sized parts.
func (s *ObjectStore) readWholeObject(ctx context.Context, key, version string, size int64, emit func(int, []byte) error) error {
	body, err := s.openVersion(ctx, key, version, size)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	reader := contextReader{ctx, body}
	for part := range objectPartCount(size) {
		data := make([]byte, objectPartSize(size, part))
		if _, err := io.ReadFull(reader, data); err != nil {
			return errArtifactMismatch
		}
		if err := emit(part, data); err != nil {
			return err
		}
	}
	return expectEOF(reader)
}

// readChunks reads a chunked file's exact part versions in order, from the receipt's layout.
func (s *ObjectStore) readChunks(ctx context.Context, source objectReceipt, index int, file appspec.ArtifactFile, emit func(int, []byte) error) error {
	versions, size := source.Parts[index], file.Size
	if len(versions) != objectPartCount(size) {
		return errArtifactMismatch
	}
	for part, version := range versions {
		partSize := objectPartSize(size, part)
		body, err := s.openVersion(ctx, source.partKey(index, file, part), version, partSize)
		if err != nil {
			return err
		}
		data := make([]byte, partSize)
		reader := contextReader{ctx, body}
		_, err = io.ReadFull(reader, data)
		if err == nil {
			err = expectEOF(reader)
		} else {
			err = errArtifactMismatch
		}
		_ = body.Close()
		if err != nil {
			return err
		}
		if err := emit(part, data); err != nil {
			return err
		}
	}
	return nil
}

func expectEOF(r io.Reader) error {
	var extra [1]byte
	if n, err := r.Read(extra[:]); n != 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return errArtifactMismatch
	}
	return nil
}

// putPart writes one part with its SHA-256 checksum, so the store refuses altered bytes, and
// adds the bytes to the running file hash.
func (s *ObjectStore) putPart(ctx context.Context, key string, data []byte, sum hash.Hash) (string, error) {
	digest := sha256.Sum256(data)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	out, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))), ChecksumSHA256: aws.String(checksum),
	})
	if err != nil {
		return "", err
	}
	version := aws.ToString(out.VersionId)
	if !immutableVersion(version) {
		return "", errors.New("placement store has no immutable object version")
	}
	_, _ = sum.Write(data)
	return version, nil
}

// DeleteBundle removes every object version of one copied bundle (a placement copy being cleaned
// up). The completion receipt goes first, so an interrupted delete never leaves a bundle that
// still looks complete. Deleting a missing bundle is a no-op.
func (s *ObjectStore) DeleteBundle(ctx context.Context, prefix string) error {
	// Only an exact release bundle prefix, rebuilt from its validated parts, can be deleted.
	parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
	if len(parts) != 4 || !strings.HasSuffix(prefix, "/") {
		return errors.New("artifacts: not a release bundle prefix")
	}
	if want, err := objectPrefix(parts[1], parts[2], parts[3]); err != nil || want != prefix {
		return errors.New("artifacts: not a release bundle prefix")
	}
	receipt := prefix + "complete.json"
	if err := s.deleteVersions(ctx, receipt); err != nil {
		return fmt.Errorf("delete bundle receipt: %w", err)
	}
	return s.deleteVersions(ctx, prefix)
}

// deleteVersions deletes every version of every object whose key starts with prefix.
func (s *ObjectStore) deleteVersions(ctx context.Context, prefix string) error {
	_, err := s.deleteVersionsCount(ctx, prefix)
	return err
}

func (s *ObjectStore) deleteVersionsCount(ctx context.Context, prefix string) (int, error) {
	removed := 0
	pages := s3.NewListObjectVersionsPaginator(s.client, &s3.ListObjectVersionsInput{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return removed, err
		}
		for _, v := range page.Versions {
			if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: v.Key, VersionId: v.VersionId}); err != nil {
				return removed, err
			}
			removed++
		}
		for _, m := range page.DeleteMarkers {
			if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: m.Key, VersionId: m.VersionId}); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}
