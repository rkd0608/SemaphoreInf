package appartifact

import (
	"context"
	"errors"
	"time"
)

var (
	ErrStorageQuota     = errors.New("organization artifact storage quota exceeded")
	ErrStorageInventory = errors.New("artifact storage inventory must be reconciled before writes")
)

// ObjectQuota reserves physical object payloads before writes/grants. Reservations
// survive failures and are released only after a durable deletion operation has
// fenced and removed its captured physical object generations.
type ObjectQuota interface {
	ReserveArtifactObject(context.Context, string, string, string, int64, time.Time) error
	SelectArtifactObject(context.Context, string, string, string, string, int64) (string, error)
	ArtifactObjectKey(context.Context, string, string, string) (string, error)
	WriteArtifactObject(context.Context, string, string, string, int64, func() error) error
	SelectArtifactUpload(context.Context, string, string, string, string, int64, time.Time) (string, error)
	ArtifactUploadKeys(context.Context, string, string, string) (map[string]string, error)
	DeleteArtifactObjects(context.Context, string, string, string, func([]string) error) error
}
