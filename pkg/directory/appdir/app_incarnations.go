package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ADR-121: an app's name may be reused once its delete completes. Each creation of a name opens
// an incarnation with its own app_id. History tables keep keying by name; org-facing history
// reads only show rows from the current incarnation's start (incarnationStart), which cannot
// overlap an older incarnation because a delete completes only when nothing of the app remains.

// incarnationStart is SQL for where the current incarnation's history begins, for the app named
// by the two SQL parameters (for example "$1", "$2"): the end of the latest earlier incarnation
// of the same name, or -infinity for a name never reused. Rows at or after it belong to the
// current app. Using the predecessor's end (not the current start) keeps every row of an app that
// was never reused, whatever its timestamps.
func incarnationStart(org, app string) string {
	return `COALESCE((SELECT max(i.deleted_at) FROM app_incarnations i
  WHERE i.org_id=` + org + ` AND i.app=` + app + ` AND i.deleted_at IS NOT NULL
    AND i.app_id IS DISTINCT FROM (SELECT g0.app_id FROM app_registry g0 WHERE g0.tenant_id=` + org + ` AND g0.app=` + app + `)),
  '-infinity'::timestamptz)`
}

// historyAppID assigns a history row to the earliest incarnation that had not yet closed.
// The first incarnation owns history that predates its recorded creation during migration.
func historyAppID(org, app, at string) string {
	return `COALESCE((SELECT i.app_id FROM app_incarnations i
  WHERE i.org_id=` + org + ` AND i.app=` + app + ` AND (i.deleted_at IS NULL OR ` + at + `<i.deleted_at)
  ORDER BY i.deleted_at NULLS LAST LIMIT 1),'')`
}

func newAppID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "app_" + hex.EncodeToString(b[:])
}

// openIncarnation starts a new incarnation after the transaction has acquired the app's locks.
func openIncarnation(ctx context.Context, tx pgx.Tx, org, app string) (string, error) {
	id := newAppID()
	if _, err := tx.Exec(ctx, `INSERT INTO app_incarnations (app_id,org_id,app) VALUES ($1,$2,$3)`, id, org, app); err != nil {
		return "", err
	}
	_, err := tx.Exec(ctx, `UPDATE app_registry SET app_id=$3 WHERE tenant_id=$1 AND app=$2`, org, app, id)
	return id, err
}

// reclaimDeletedName prepares a deleted app's name for a new incarnation in the same
// organization: allowed only once the delete is confirmed and the platform repository is
// removed. It removes the revision-state pointer while preserving history.
func reclaimDeletedName(ctx context.Context, tx pgx.Tx, org, app string) error {
	var deleted bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_registry WHERE tenant_id=$1 AND app=$2 AND state='deleted')`, org, app).
		Scan(&deleted); err != nil || !deleted {
		return err
	}
	var ready bool
	err := tx.QueryRow(ctx, `
SELECT deleted_at IS NOT NULL AND repository_deleted_at IS NOT NULL
FROM app_org_revision_state WHERE org_id=$1 AND app=$2 FOR UPDATE`, org, app).Scan(&ready)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && !ready {
		return ErrOrgConflict
	}
	// Settings written while the name was reserved must not carry over. This also handles
	// apps deleted before this retirement path existed.
	if err := retireOrgApp(ctx, tx, org, app); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, org, app)
	return err
}

// retireOrgApp runs when an app's delete is confirmed, in the same transaction (ADR-121 step 2):
// the old app's keys (including session-minting keys, whose issuer rows stay for the grants that
// reference them) and settings can never reach a later app of the same name,
// and its secret versions are disabled and erased (rows kept for audit).
func retireOrgApp(ctx context.Context, tx pgx.Tx, org, app string) error {
	steps := []struct{ table, sql string }{
		{"app_org_secret_bindings", `DELETE FROM app_org_secret_bindings WHERE org_id=$1 AND app=$2`},
		{"app_org_secret_versions", `UPDATE app_org_secret_versions SET disabled_at=COALESCE(disabled_at,now()),sealed='\x'::bytea WHERE org_id=$1 AND app=$2`},
		{"app_org_session_limits", `DELETE FROM app_org_session_limits WHERE org_id=$1 AND app=$2`},
		{"app_org_app_output", `DELETE FROM app_org_app_output WHERE org_id=$1 AND app=$2`},
		{"app_org_fleet_limits", `DELETE FROM app_org_fleet_limits WHERE org_id=$1 AND app=$2 AND app<>''`},
		{"app_org_placement_blocks", `DELETE FROM app_org_placement_blocks WHERE org_id=$1 AND app=$2`},
		{"app_org_cost_budgets", `DELETE FROM app_org_cost_budgets WHERE org_id=$1 AND app=$2 AND app<>''`},
		{"app_incarnations", `UPDATE app_incarnations SET deleted_at=COALESCE(deleted_at,clock_timestamp()) WHERE org_id=$1 AND app=$2 AND deleted_at IS NULL`},
	}
	names := make([]string, len(steps), len(steps)+2)
	for i, s := range steps {
		names[i] = s.table
	}
	names = append(names, "app_org_session_issuers", "app_org_service_keys")
	// Every production schema has all of them; partial test schemas skip what they lack.
	rows, err := tx.Query(ctx, `SELECT n FROM unnest($1::text[]) n WHERE to_regclass(n) IS NOT NULL`, names)
	if err != nil {
		return err
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, n := range present {
		have[n] = true
	}
	// Keys first: app-bound keys, and session-minting keys through their issuer rows (kept for
	// the grants that reference them).
	if have["app_org_service_keys"] {
		revoke := `UPDATE app_org_service_keys SET revoked_at=COALESCE(revoked_at,now()) WHERE org_id=$1 AND app=$2`
		if have["app_org_session_issuers"] {
			revoke = `UPDATE app_org_service_keys SET revoked_at=COALESCE(revoked_at,now())
 WHERE org_id=$1 AND (app=$2 OR key_id IN (SELECT key_id FROM app_org_session_issuers WHERE org_id=$1 AND app=$2))`
		}
		if _, err := tx.Exec(ctx, revoke, org, app); err != nil {
			return err
		}
	}
	for _, s := range steps {
		if !have[s.table] {
			continue
		}
		if _, err := tx.Exec(ctx, s.sql, org, app); err != nil {
			return err
		}
	}
	return nil
}
