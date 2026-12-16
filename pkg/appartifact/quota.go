//go:build wip_storage_quota

// Unfinished artifact storage quota work (Codex, 2026-12-15); excluded from builds until complete.

package appartifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrStorageQuota     = errors.New("organization artifact storage quota exceeded")
	ErrStorageInventory = errors.New("artifact storage inventory must be reconciled before writes")
)

// ObjectQuota reserves physical object payloads before writes/grants. Reservations
// survive failures and are released only around a confirmed, serialized deletion.
type ObjectQuota interface {
	ReserveArtifactObject(context.Context, string, string, string, int64, time.Time) error
	SelectArtifactUpload(context.Context, string, string, string, string, int64, time.Time) (string, error)
	ArtifactUploadKeys(context.Context, string, string, string) (map[string]string, error)
	DeleteArtifactObjects(context.Context, string, string, string, func() error) error
}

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
