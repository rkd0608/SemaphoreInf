package appapi

import (
	"context"
	"errors"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Placement-scoped worker grants (P22-B4, ADR-112). A worker on a placement with its own
// artifact store receives grants signed by that store for that placement's recorded copy, so it
// never sees the platform store's endpoint or a URL signed with the platform's keys.

type placementCopyLookup interface {
	WorkerPlacementCopy(context.Context, string) (string, *appdir.PlacementArtifact, error)
}

// EnablePlacementArtifactStores sets the stores, by catalog placement name, that sign grants
// for workers on those placements. Each is built from that placement's own credentials.
func (s *Server) EnablePlacementArtifactStores(stores map[string]*appartifact.ObjectStore) error {
	if s.objects == nil {
		return errors.New("appapi: placement artifact stores require the platform object store")
	}
	if _, ok := s.store.(placementCopyLookup); !ok {
		return errors.New("appapi: placement artifact stores require a placement copy lookup")
	}
	copied := make(map[string]*appartifact.ObjectStore, len(stores))
	for name, store := range stores {
		if name == "" || store == nil || store == s.objects {
			return errors.New("appapi: invalid placement artifact store")
		}
		q, ok := s.store.(appartifact.ObjectQuota)
		if !ok {
			return errors.New("appapi: placement artifacts require durable storage quotas")
		}
		if err := store.UseQuota(q); err != nil {
			return err
		}
		copied[name] = store
	}
	s.placementObjects = copied
	return nil
}

// workerArtifactStore picks the store that signs a worker's artifact grants. A worker whose
// placement has a store must use that placement's copy of its exact revision; a placement with
// a recorded copy this API cannot sign from is refused rather than served from the platform.
func (s *Server) workerArtifactStore(ctx context.Context, lookup placementCopyLookup, input appdir.WorkerArtifactInput) (*appartifact.ObjectStore, error) {
	if len(s.placementObjects) == 0 {
		return s.objects, nil
	}
	if lookup == nil {
		return nil, errors.New("appapi: placement artifact stores have no copy lookup")
	}
	placement, copied, err := lookup.WorkerPlacementCopy(ctx, input.Allocation)
	if err != nil {
		return nil, err
	}
	if placement == "" {
		return s.objects, nil
	}
	target, configured := s.placementObjects[placement]
	switch {
	case !configured && copied == nil:
		return s.objects, nil
	case !configured, copied == nil:
		return nil, appdir.ErrArtifactUnprepared
	case copied.RevisionID != input.Revision || copied.ArtifactSHA256 != input.ArtifactSHA256:
		return nil, appdir.ErrStateConflict
	}
	return target, nil
}
