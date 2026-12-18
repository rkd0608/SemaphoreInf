package appdir

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type OrgServiceKey struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	App              string     `json:"app,omitempty"`
	Scopes           []string   `json:"scopes"`
	ExpiresAt        time.Time  `json:"expires_at"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	RotatedTo        string     `json:"rotated_to,omitempty"`
	LastUsedAt       *time.Time `json:"last_used_at,omitempty"`
	LegacyReadAccess bool       `json:"legacy_read_access,omitempty"`
	Token            string     `json:"token,omitempty"`
}

func (s *Store) IssueOrgServiceKey(ctx context.Context, token, org, name string, scopes []string, ttlSeconds int) (OrgServiceKey, error) {
	if slices.Contains(scopes, OrgMintSessions) || slices.Contains(scopes, OrgEndSessions) {
		return OrgServiceKey{}, ErrForbidden
	}
	return s.issueOrgServiceKey(ctx, token, org, "", name, scopes, ttlSeconds)
}

func (s *Store) IssueOrgAppReadKey(ctx context.Context, token, org, app, name string, scopes []string, ttlSeconds int) (OrgServiceKey, error) {
	if app == "" || len(scopes) == 0 {
		return OrgServiceKey{}, ErrOrgConflict
	}
	for _, scope := range scopes {
		if scope != OrgReadLogs && scope != OrgReadUsage {
			return OrgServiceKey{}, ErrForbidden
		}
	}
	return s.issueOrgServiceKey(ctx, token, org, app, name, scopes, ttlSeconds)
}

func (s *Store) issueOrgServiceKey(ctx context.Context, token, org, app, name string, scopes []string, ttlSeconds int) (OrgServiceKey, error) {
	var key OrgServiceKey
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		var err error
		key, err = insertOrgServiceKey(ctx, tx, org, OrgServiceKey{App: app, Name: name, Scopes: scopes}, ttlSeconds)
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "service_key.create", key.ID)
	})
	if err != nil {
		return OrgServiceKey{}, err
	}
	return key, nil
}

func insertOrgServiceKey(ctx context.Context, tx pgx.Tx, org string, key OrgServiceKey, ttlSeconds int) (OrgServiceKey, error) {
	key.ID, key.Token = newOrgID("key_"), newOrgID("svc_")
	if slices.Equal(key.Scopes, []string{OrgRealtimeTest}) {
		// A test key is visibly not a live one (realtime.TestKeyPrefix).
		key.Token = newOrgID("svc_test_")
	}
	mint := slices.Contains(key.Scopes, OrgMintSessions)
	readApp := key.App
	if mint {
		readApp = ""
	}
	if readApp != "" {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_registry WHERE tenant_id=$1 AND app=$2 AND state='active')`,
			org, readApp).Scan(&exists); err != nil {
			return OrgServiceKey{}, err
		}
		if !exists {
			return OrgServiceKey{}, ErrNotFound
		}
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO app_org_service_keys (key_id,org_id,token_hash,name,scopes,expires_at,app,legacy_apps_read)
VALUES ($1,$2,$3,$4,$5,clock_timestamp()+$6::integer*interval '1 second',NULLIF($7,''),$8) RETURNING expires_at`,
		key.ID, org, hashKey(key.Token), key.Name, key.Scopes, ttlSeconds, readApp, key.LegacyReadAccess).Scan(&key.ExpiresAt); err != nil {
		return OrgServiceKey{}, err
	}
	if mint {
		tag, err := tx.Exec(ctx, `
INSERT INTO app_org_session_issuers (key_id,org_id,app)
SELECT $1,tenant_id,app FROM app_registry WHERE tenant_id=$2 AND app=$3 AND state='active'`, key.ID, org, key.App)
		if err != nil {
			return OrgServiceKey{}, err
		}
		if tag.RowsAffected() != 1 {
			return OrgServiceKey{}, ErrNotFound
		}
	}
	return key, nil
}

func (s *Store) OrgServiceKeys(ctx context.Context, token, org string) ([]OrgServiceKey, error) {
	var keys []OrgServiceKey
	err := s.orgTx(ctx, token, org, orgManage, false, func(tx pgx.Tx, _ orgActor) error {
		rows, err := tx.Query(ctx, `
SELECT key_id,name,scopes,expires_at,revoked_at,COALESCE(rotated_to,''),last_used_at,COALESCE(app,''),
       legacy_apps_read AND 'apps:read'=ANY(scopes) FROM app_org_service_keys
WHERE org_id=$1 ORDER BY expires_at DESC,key_id LIMIT 100`, org)
		if err != nil {
			return err
		}
		keys, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgServiceKey, error) {
			var k OrgServiceKey
			err := row.Scan(&k.ID, &k.Name, &k.Scopes, &k.ExpiresAt, &k.RevokedAt, &k.RotatedTo, &k.LastUsedAt, &k.App, &k.LegacyReadAccess)
			return k, err
		})
		if err != nil {
			return err
		}
		for i := range keys {
			if slices.Contains(keys[i].Scopes, OrgMintSessions) {
				keys[i].App, err = orgSessionKeyApp(ctx, tx, org, keys[i].ID)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	return keys, err
}

func orgSessionKeyApp(ctx context.Context, tx pgx.Tx, org, keyID string) (string, error) {
	var app string
	err := tx.QueryRow(ctx, "SELECT app FROM app_org_session_issuers WHERE key_id=$1 AND org_id=$2", keyID, org).Scan(&app)
	return app, err
}

// RotateOrgServiceKey issues one successor for a live key. An overlap can shorten the
// previous key's lifetime, but can never extend it. A zero overlap revokes it immediately.
func (s *Store) RotateOrgServiceKey(ctx context.Context, token, org, keyID string, ttlSeconds, overlapSeconds int) (OrgServiceKey, error) {
	if ttlSeconds < 1 || ttlSeconds > 30*24*60*60 || overlapSeconds < 0 || overlapSeconds >= ttlSeconds {
		return OrgServiceKey{}, ErrOrgConflict
	}
	var replacement OrgServiceKey
	var conflict bool
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		var current OrgServiceKey
		var rotatable bool
		err := tx.QueryRow(ctx, `
SELECT name,scopes,COALESCE(app,''),legacy_apps_read AND 'apps:read'=ANY(scopes),
       revoked_at IS NULL AND rotated_to IS NULL AND expires_at>clock_timestamp()
FROM app_org_service_keys WHERE org_id=$1 AND key_id=$2`, org, keyID).
			Scan(&current.Name, &current.Scopes, &current.App, &current.LegacyReadAccess, &rotatable)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !rotatable {
			conflict = true
			return auditOrgResult(ctx, tx, org, actor, "service_key.rotate", keyID, "conflict")
		}
		if slices.Contains(current.Scopes, OrgMintSessions) {
			current.App, err = orgSessionKeyApp(ctx, tx, org, keyID)
			if err != nil {
				return err
			}
		}
		replacement, err = insertOrgServiceKey(ctx, tx, org, current, ttlSeconds)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_org_service_keys SET rotated_to=$3,
    expires_at=CASE WHEN $4::integer>0 THEN LEAST(expires_at,clock_timestamp()+$4::integer*interval '1 second') ELSE expires_at END,
    revoked_at=CASE WHEN $4::integer=0 THEN clock_timestamp() ELSE revoked_at END
WHERE org_id=$1 AND key_id=$2`, org, keyID, replacement.ID, overlapSeconds); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "service_key.rotate", keyID)
	})
	if err != nil {
		return OrgServiceKey{}, err
	}
	if conflict {
		return OrgServiceKey{}, ErrOrgConflict
	}
	return replacement, nil
}

// RevokeOrgServiceKey revokes any key for an owner or admin, and a developer's own try-app key.
func (s *Store) RevokeOrgServiceKey(ctx context.Context, token, org, keyID string) error {
	err := s.revokeOrgServiceKey(ctx, token, org, keyID)
	if fallsBackToTry(err) {
		return s.revokeOwnTryKey(ctx, token, org, keyID)
	}
	return err
}

func (s *Store) revokeOrgServiceKey(ctx context.Context, token, org, keyID string) error {
	return s.orgTx(ctx, token, org, orgRevokeKey, true, func(tx pgx.Tx, actor orgActor) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_org_service_keys SET revoked_at=COALESCE(revoked_at,now()) WHERE org_id=$1 AND key_id=$2`, org, keyID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return auditOrg(ctx, tx, org, actor, "service_key.revoke", keyID)
	})
}
