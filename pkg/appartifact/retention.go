package appartifact

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// RetentionReport accounts only for this page in this configured bucket. Shared
// blobs, unfinished uploads, legacy chunk-layout bundles and unknown ages stay.
type RetentionReport struct {
	ScannedKeys          int    `json:"scanned_keys"`
	CleanedBundles       int    `json:"cleaned_bundles"`
	DeletedChunkVersions int    `json:"deleted_chunk_versions"`
	NextCursor           string `json:"next_cursor,omitempty"`
}

// CleanRedundantUploadChunks scans one bounded object-list page. A whole scan
// follows NextCursor until empty; no bucket-wide inventory claim follows one page.
// Only redundant chunks of a fully verified blob-layout bundle may be deleted.
func (s *ObjectStore) CleanRedundantUploadChunks(ctx context.Context, retention time.Duration, cursor string, limit int) (RetentionReport, error) {
	var report RetentionReport
	if retention < 24*time.Hour || limit < 1 || limit > 1000 {
		return report, errors.New("artifacts: retention requires at least 24 hours and a page size of 1-1000")
	}
	input := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String("release-artifacts/"), MaxKeys: aws.Int32(int32(limit))}
	if cursor != "" {
		input.ContinuationToken = &cursor
	}
	page, err := s.client.ListObjectsV2(ctx, input)
	if err != nil {
		return report, err
	}
	cutoff := time.Now().Add(-retention)
	for _, object := range page.Contents {
		report.ScannedKeys++
		key := aws.ToString(object.Key)
		if s.quota != nil {
			if i := strings.Index(key, "/_writes/"); i >= 0 {
				key = key[:i]
			}
		}
		parts := strings.Split(key, "/")
		if len(parts) != 5 || parts[0] != "release-artifacts" || parts[4] != "complete.json" {
			continue
		}
		prefix, err := objectPrefix(parts[1], parts[2], parts[3])
		if err != nil {
			continue
		} // excludes _blobs and foreign prefixes
		manifest, err := s.uploadManifest(ctx, prefix, parts[3])
		if errors.Is(err, ErrUploadNotFound) {
			continue
		}
		if err != nil {
			return report, err
		}
		receipt, err := s.readReceipt(ctx, prefix, manifest)
		if errors.Is(err, ErrUploadNotFound) {
			continue
		}
		if err != nil {
			return report, err
		}
		if receipt.Layout != blobLayout || receipt.PublishedAt.IsZero() || !receipt.PublishedAt.Before(cutoff) {
			continue
		}
		// The bundle must reference the canonical immutable blob versions still present.
		// Refuse cleanup when a part or its identity is uncertain.
		for i, file := range manifest.Files {
			versions, err := s.reuseBlob(ctx, parts[1], file)
			if err != nil {
				return report, err
			}
			if !slices.Equal(versions, receipt.Parts[i]) {
				return report, errors.New("artifacts: completion receipt differs from canonical blob versions")
			}
		}
		removed, err := s.deleteWithQuota(ctx, prefix+"chunks/")
		report.DeletedChunkVersions += removed
		if err == nil {
			attempts, attemptErr := s.deleteWithQuota(ctx, prefix+"upload-attempts/")
			report.DeletedChunkVersions += attempts
			removed += attempts
			err = attemptErr
		}
		if err != nil {
			return report, err
		}
		if removed > 0 {
			report.CleanedBundles++
		}
	}
	if aws.ToBool(page.IsTruncated) {
		report.NextCursor = aws.ToString(page.NextContinuationToken)
		if report.NextCursor == "" || report.NextCursor == cursor {
			return report, errors.New("artifacts: truncated retention page has no advancing cursor")
		}
	}
	return report, nil
}
