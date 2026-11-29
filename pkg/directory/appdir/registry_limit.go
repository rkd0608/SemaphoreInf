package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// OrgRegistryStorage is an organization's platform-registry storage cap and the apps whose
// repositories count toward it (ADR-118 §6).
type OrgRegistryStorage struct {
	// MaxBytes is the operator's cap, or 0 when the platform default applies.
	MaxBytes int64
	// Apps are the organization's apps whose repository may still exist: every app not yet
	// confirmed removed from the registry.
	Apps []string
}

// OrgRegistryStorage reads the cap and the apps that count toward it.
func (s *Store) OrgRegistryStorage(ctx context.Context, org string) (OrgRegistryStorage, error) {
	var out OrgRegistryStorage
	err := s.pool.QueryRow(ctx, `SELECT max_bytes FROM app_org_registry_limits WHERE org_id=$1`, org).Scan(&out.MaxBytes)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OrgRegistryStorage{}, err
	}
	rows, err := s.pool.Query(ctx, `
SELECT g.app FROM app_registry g
LEFT JOIN app_org_revision_state st ON st.org_id=g.tenant_id AND st.app=g.app
WHERE g.tenant_id=$1 AND (g.state='active' OR (st.deleted_at IS NOT NULL AND st.repository_deleted_at IS NULL))
ORDER BY g.app`, org)
	if err != nil {
		return OrgRegistryStorage{}, err
	}
	out.Apps, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return out, err
}

// SetOrgRegistryLimit sets an organization's cap; maxBytes 0 returns it to the platform default.
func (s *Store) SetOrgRegistryLimit(ctx context.Context, org string, maxBytes int64) error {
	if maxBytes < 0 {
		return ErrOrgConflict
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_organizations WHERE org_id=$1)`, org).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if maxBytes == 0 {
		_, err := s.pool.Exec(ctx, `DELETE FROM app_org_registry_limits WHERE org_id=$1`, org)
		return err
	}
	_, err := s.pool.Exec(ctx, `
INSERT INTO app_org_registry_limits (org_id,max_bytes) VALUES ($1,$2)
ON CONFLICT (org_id) DO UPDATE SET max_bytes=EXCLUDED.max_bytes,updated_at=now()`, org, maxBytes)
	return err
}
