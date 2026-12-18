package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// The model catalog (ADR-152, migrations 0110-0112): release records, models addressed as
// owner/name, dated revisions each served by one app in the Semafore org, the floating alias,
// licence classes and versioned cost-plus prices. Only the operator writes it; every write is
// audited in catalog_audit.

const (
	catalogTimeout = 5 * time.Second
	// CatalogAppPrefix is reserved for the Semafore org's catalog apps.
	CatalogAppPrefix = "catalog-"
	// CatalogRetireNotice is the least notice before a dated revision retires (user, 2026-12-17).
	CatalogRetireNotice = 90 * 24 * time.Hour
	// CatalogWithdrawNotice is the least notice before a preview is withdrawn.
	CatalogWithdrawNotice = 30 * 24 * time.Hour
	// CatalogPriceIncreaseNotice is the least notice before a serving revision's price rises.
	CatalogPriceIncreaseNotice = 30 * 24 * time.Hour
	// CatalogOperator is the actor recorded for operator-token writes.
	CatalogOperator = "platform-admin"
)

var (
	// ErrCatalogInvalid is a malformed catalog write.
	ErrCatalogInvalid = errors.New("appdir: invalid catalog request")
	// ErrCatalogConflict is a catalog write the current state does not allow.
	ErrCatalogConflict = errors.New("appdir: catalog state does not allow this change")
	// ErrCatalogNotConfigured is a catalog action that needs the Semafore org to be set.
	ErrCatalogNotConfigured = errors.New("appdir: the catalog owner org is not set")
	// ErrCatalogAppReserved refuses a catalog-* app name to every org but the catalog's.
	ErrCatalogAppReserved = fmt.Errorf("%w: app names starting with catalog- are reserved", ErrInvalid)
)

func catalogInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCatalogInvalid, fmt.Sprintf(format, args...))
}

func catalogConflict(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCatalogConflict, fmt.Sprintf(format, args...))
}

// catalogTx runs fn in one transaction with the catalog's timeout.
func (s *Store) catalogTx(ctx context.Context, fn func(pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("catalog: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return mapCatalogPgError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("catalog: commit: %w", mapCatalogPgError(err))
	}
	return nil
}

// mapCatalogPgError turns schema guards into the catalog's own errors.
func mapCatalogPgError(err error) error {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return err
	}
	if pg.ConstraintName == "catalog_models_agreement_playground_reason" {
		return fmt.Errorf("%w: the model opens in the playground without a recorded reason, which needs_agreement needs", ErrCatalogConflict)
	}
	switch pg.Code {
	case "23514", "22007", "22008", "22P02", "23502", "22001", "22021": // check, bad date/value, not null, too long, bad bytes
		return fmt.Errorf("%w: %s", ErrCatalogInvalid, pg.Message)
	case "23505": // unique
		return fmt.Errorf("%w: %s", ErrCatalogConflict, pg.Detail)
	case "23503": // foreign key
		return fmt.Errorf("%w: %s", ErrNotFound, pg.Detail)
	}
	return err
}

func auditCatalog(ctx context.Context, tx pgx.Tx, actor, action, target string, detail any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("catalog audit: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO catalog_audit (actor, action, target, detail) VALUES ($1,$2,$3,$4)`,
		actor, action, target, raw); err != nil {
		return fmt.Errorf("catalog audit: %w", err)
	}
	return nil
}

// SetCatalogOwnerOrg names the Semafore org that owns every catalog app. From then on the
// catalog-* app prefix is reserved to it.
func (s *Store) SetCatalogOwnerOrg(ctx context.Context, actor, org string) error {
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		current, err := catalogOwnerOrg(ctx, tx)
		if err != nil && !errors.Is(err, ErrCatalogNotConfigured) {
			return err
		}
		var revisions bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_revisions)`).Scan(&revisions); err != nil {
			return fmt.Errorf("set catalog owner: %w", err)
		}
		if revisions && current != "" && current != org {
			return catalogConflict("catalog revisions already run in org %s; the owner cannot change", current)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO catalog_settings (singleton, owner_org) VALUES (TRUE, $1)
ON CONFLICT (singleton) DO UPDATE SET owner_org=EXCLUDED.owner_org, updated_at=clock_timestamp()`, org); err != nil {
			return fmt.Errorf("set catalog owner: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.owner_org", org, map[string]string{"org": org})
	})
}

// catalogOwnerOrg is the configured Semafore org, or ErrCatalogNotConfigured.
func catalogOwnerOrg(ctx context.Context, q costQuerier) (string, error) {
	var org *string
	err := q.QueryRow(ctx, `SELECT owner_org FROM catalog_settings WHERE singleton`).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && org == nil) {
		return "", ErrCatalogNotConfigured
	}
	if err != nil {
		return "", fmt.Errorf("catalog owner: %w", err)
	}
	return *org, nil
}

// refuseCatalogAppName keeps catalog-* names for the catalog's org (ADR-152 §2). It changes
// nothing until the owner org is configured, and an org's existing app keeps its name.
func refuseCatalogAppName(ctx context.Context, tx pgx.Tx, tenant, app string) error {
	if !strings.HasPrefix(app, CatalogAppPrefix) {
		return nil
	}
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('catalog_settings') IS NOT NULL`).Scan(&present); err != nil {
		return fmt.Errorf("catalog name check: %w", err)
	}
	if !present {
		return nil
	}
	owner, err := catalogOwnerOrg(ctx, tx)
	if errors.Is(err, ErrCatalogNotConfigured) || (err == nil && owner == tenant) {
		return nil
	}
	if err != nil {
		return err
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_registry WHERE app=$1 AND tenant_id=$2)`, app, tenant).Scan(&own); err != nil {
		return fmt.Errorf("catalog name check: %w", err)
	}
	if own {
		return nil
	}
	return ErrCatalogAppReserved
}

// catalogNow is the database clock, so every host agrees on notice periods.
func catalogNow(ctx context.Context, q costQuerier) (time.Time, error) {
	var now time.Time
	if err := q.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("catalog clock: %w", err)
	}
	return now, nil
}

// refreshCatalogModel recomputes the model's derived columns: the alias revision's tier and
// the strictest licence class among its serving and deprecated revisions.
func refreshCatalogModel(ctx context.Context, tx pgx.Tx, model string) error {
	rows, err := tx.Query(ctx, `
SELECT licence_class FROM catalog_revisions WHERE model_id=$1 AND state IN ('serving','deprecated')`, model)
	if err != nil {
		return fmt.Errorf("refresh model: %w", err)
	}
	classes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("refresh model: %w", err)
	}
	var class *string
	if len(classes) > 0 {
		c := modelapi.Strictest(classes...)
		class = &c
	}
	if _, err := tx.Exec(ctx, `
UPDATE catalog_models m SET licence_class=$2,
       serving_tier=(SELECT r.serving_tier FROM catalog_revisions r WHERE r.model_id=m.model_id AND r.revision_id=m.alias_revision),
       updated_at=clock_timestamp()
WHERE model_id=$1`, model, class); err != nil {
		return fmt.Errorf("refresh model: %w", err)
	}
	return nil
}
