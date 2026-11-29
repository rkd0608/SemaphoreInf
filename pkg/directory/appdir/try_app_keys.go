package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// TryAppKeySeconds is the longest session key a developer may mint to try an app (Plan 26 J5,
// user decision 2026-11-29): the 5-minute, single-app key `sema-app connect` and the console
// test page mint and revoke.
const TryAppKeySeconds = 300

// orgTryApp lets a human owner, admin or developer mint a TryAppKeySeconds session key for one
// app and revoke the keys they minted. Service keys never hold it.
const orgTryApp = "try_app"

// orgRevokeTryKey lets the same humans revoke a try key they minted, also while the
// organization is archiving (like orgRevokeKey).
const orgRevokeTryKey = "revoke_try_key"

// issueTryAppKey mints a session key of at most TryAppKeySeconds for one active app, recording
// the human who minted it.
func (s *Store) issueTryAppKey(ctx context.Context, token, org, app, name string, ttlSeconds int) (OrgServiceKey, error) {
	if ttlSeconds < 1 || ttlSeconds > TryAppKeySeconds {
		return OrgServiceKey{}, ErrForbidden
	}
	var key OrgServiceKey
	err := s.orgTx(ctx, token, org, orgTryApp, true, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "human" {
			return ErrForbidden
		}
		var err error
		key, err = insertOrgServiceKey(ctx, tx, org, OrgServiceKey{App: app, Name: name, Scopes: []string{OrgMintSessions}}, ttlSeconds)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_service_keys SET created_by=$2 WHERE key_id=$1`, key.ID, actor.id); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "service_key.create_try", key.ID)
	})
	if err != nil {
		return OrgServiceKey{}, err
	}
	return key, nil
}

// revokeOwnTryKey revokes a session key the calling human minted through issueTryAppKey.
func (s *Store) revokeOwnTryKey(ctx context.Context, token, org, keyID string) error {
	return s.orgTx(ctx, token, org, orgRevokeTryKey, true, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "human" {
			return ErrForbidden
		}
		tag, err := tx.Exec(ctx, `
UPDATE app_org_service_keys SET revoked_at=COALESCE(revoked_at,now())
WHERE org_id=$1 AND key_id=$2 AND created_by=$3`, org, keyID, actor.id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrForbidden
		}
		return auditOrg(ctx, tx, org, actor, "service_key.revoke", keyID)
	})
}

// fallsBackToTry reports whether a manage-level refusal may be retried as a try_app action.
func fallsBackToTry(err error) bool { return errors.Is(err, ErrForbidden) }
