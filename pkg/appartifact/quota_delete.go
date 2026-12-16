package appartifact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const maxInventoryVersions = 100000

type storedVersion struct {
	key, version string
	size         int64
}

// allVersions refuses incomplete/looping inventories. No deletion or quota refund
// follows a partial scan. This bounds maintenance memory and work per invocation.
func (s *ObjectStore) allVersions(ctx context.Context, prefix string) ([]storedVersion, error) {
	in := &s3.ListObjectVersionsInput{Bucket: &s.bucket, Prefix: &prefix, MaxKeys: aws.Int32(1000)}
	var out []storedVersion
	seen := map[string]bool{}
	for {
		page, err := s.client.ListObjectVersions(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Versions {
			if !strings.HasPrefix(aws.ToString(v.Key), prefix) || v.Key == nil || v.Size == nil || *v.Size < 0 || !immutableVersion(aws.ToString(v.VersionId)) {
				return nil, errors.New("artifact inventory has invalid object version")
			}
			out = append(out, storedVersion{aws.ToString(v.Key), aws.ToString(v.VersionId), *v.Size})
		}
		for _, v := range page.DeleteMarkers {
			if !strings.HasPrefix(aws.ToString(v.Key), prefix) || v.Key == nil || !immutableVersion(aws.ToString(v.VersionId)) {
				return nil, errors.New("artifact inventory has invalid delete marker")
			}
			out = append(out, storedVersion{aws.ToString(v.Key), aws.ToString(v.VersionId), 0})
		}
		if len(out) > maxInventoryVersions {
			return nil, errors.New("artifact inventory exceeds bounded version scan")
		}
		if !aws.ToBool(page.IsTruncated) {
			return out, nil
		}
		cursor := aws.ToString(page.NextKeyMarker) + "\x00" + aws.ToString(page.NextVersionIdMarker)
		if page.NextKeyMarker == nil || cursor == "\x00" || seen[cursor] {
			return nil, errors.New("artifact inventory cursor did not advance")
		}
		seen[cursor] = true
		in.KeyMarker = page.NextKeyMarker
		in.VersionIdMarker = page.NextVersionIdMarker
	}
}

// tombstone is an ordinary zero-byte object, NEVER an S3 delete marker. Conditional
// writes fail while it is current. CAS handles a request which finishes between
// HEAD and tombstone publication without opening an empty-key window.
func (s *ObjectStore) tombstone(ctx context.Context, key string) (string, error) {
	for range 4 {
		head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
		in := &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(nil), ContentLength: aws.Int64(0), Metadata: map[string]string{"sema-retired": "true"}}
		if err == nil {
			if head.Metadata["sema-retired"] == "true" && head.ContentLength != nil && *head.ContentLength == 0 && immutableVersion(aws.ToString(head.VersionId)) {
				return aws.ToString(head.VersionId), nil
			}
			if aws.ToString(head.ETag) == "" {
				return "", errors.New("artifact deletion requires a conditional object fence")
			}
			in.IfMatch = head.ETag
		} else if errors.Is(objectError(err), ErrUploadNotFound) {
			in.IfNoneMatch = aws.String("*")
		} else {
			return "", err
		}
		out, err := s.client.PutObject(ctx, in)
		if err == nil && immutableVersion(aws.ToString(out.VersionId)) {
			return aws.ToString(out.VersionId), nil
		}
		// A lost response can have committed the tombstone; read it on the next pass.
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	return "", errors.New("artifact deletion could not establish the object fence")
}

func (s *ObjectStore) deleteWithQuota(ctx context.Context, prefix string) (int, error) {
	if s.quota == nil {
		return s.deleteVersionsCount(ctx, prefix)
	}
	if err := s.VerifyQuotaStorage(ctx); err != nil {
		return 0, err
	}
	org, err := BundleOrganization(prefix)
	if err != nil {
		return 0, err
	}
	removed := 0
	err = s.quota.DeleteArtifactObjects(ctx, s.quotaScope, org, prefix, func(reserved []string) error {
		keys := map[string]bool{}
		for _, key := range reserved {
			keys[key] = true
		}
		// A receipt is fenced first so interrupted maintenance cannot leave a bundle
		// appearing complete while its parts have already been removed.
		ordered := make([]string, 0, len(keys))
		for key := range keys {
			ordered = append(ordered, key)
		}
		sort.Slice(ordered, func(i, j int) bool {
			a, b := receiptObject(ordered[i]), receiptObject(ordered[j])
			if a != b {
				return a
			}
			return ordered[i] < ordered[j]
		})
		keep := map[string]string{}
		for _, key := range ordered {
			version, err := s.tombstone(ctx, key)
			if err != nil {
				return err
			}
			keep[key] = version
		}
		// Include payload versions which won a race before their tombstone committed.
		versions, err := s.allVersions(ctx, prefix)
		if err != nil {
			return err
		}
		for _, v := range versions {
			if keep[v.key] == v.version {
				continue
			}
			if _, ok := keep[v.key]; !ok {
				continue
			} // belongs to another, newer operation
			if _, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &v.key, VersionId: &v.version}); err != nil {
				return err
			}
			removed++
		}
		remaining, err := s.allVersions(ctx, prefix)
		if err != nil {
			return err
		}
		for _, v := range remaining {
			if _, known := keep[v.key]; !known {
				continue
			}
			if keep[v.key] != v.version || v.size != 0 {
				return errors.New("artifact payload removal remains uncertain")
			}
		}
		return nil
	})
	return removed, err
}
func receiptObject(key string) bool { return strings.Contains(key, "/complete.json") }

// InventoryPayloads counts all retained versions, including unpublished writes.
// It is intended only as a callback under the durable reconciliation write fence.
func (s *ObjectStore) InventoryPayloads(ctx context.Context, org string) (map[string]int64, error) {
	if !organizationID.MatchString(org) {
		return nil, errors.New("invalid artifact organization")
	}
	versions, err := s.allVersions(ctx, "release-artifacts/"+org+"/")
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, v := range versions {
		if v.size > int64(^uint64(0)>>1)-out[v.key] {
			return nil, fmt.Errorf("artifact inventory size overflow")
		}
		out[v.key] += v.size
	}
	return out, nil
}
