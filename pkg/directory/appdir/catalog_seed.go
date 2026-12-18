package appdir

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// catalogSeedLock serialises the first seed across API hosts starting together.
const catalogSeedLock = int64(0x5e3a_ca7a_1090)

// SeedCatalog loads the JSON catalog into empty tables (ADR-152 §4.5): each entry becomes a
// legacy model with its whole JSON kept, so TTS entries keep using their upstream. Once the
// tables hold anything the database wins; differs reports a file that no longer matches.
func (s *Store) SeedCatalog(ctx context.Context, seed *modelapi.Catalog) (seeded, differs bool, err error) {
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, catalogSeedLock); err != nil {
			return fmt.Errorf("seed lock: %w", err)
		}
		var empty bool
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM catalog_models WHERE legacy IS NOT NULL)`).Scan(&empty); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		if !empty {
			current, err := legacyModels(ctx, tx)
			if err != nil {
				return err
			}
			differs = !reflect.DeepEqual(current, seed.Models())
			return nil
		}
		for _, m := range seed.Models() {
			raw, err := json.Marshal(m)
			if err != nil {
				return fmt.Errorf("seed %s: %w", m.ID, err)
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO catalog_models (model_id, display_name, tagline, provider, category, status, legacy)
VALUES ($1,$2,$3,$4,$5,$6,$7)`, m.ID, m.Name, m.Tagline, m.Provider, m.Category, m.Status, raw); err != nil {
				return fmt.Errorf("seed %s: %w", m.ID, err)
			}
		}
		seeded = true
		return auditCatalog(ctx, tx, CatalogOperator, "catalog.seed", "", map[string]int{"models": len(seed.Models())})
	})
	return seeded, differs, err
}

// CatalogLegacyModels is the Model APIs catalog (TTS entries) as the database holds it.
func (s *Store) CatalogLegacyModels(ctx context.Context) (*modelapi.Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	models, err := legacyModels(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	return modelapi.NewCatalog(models)
}

func legacyModels(ctx context.Context, q costQuerier) ([]modelapi.Model, error) {
	rows, err := q.Query(ctx, `SELECT legacy FROM catalog_models WHERE legacy IS NOT NULL ORDER BY created_at, model_id`)
	if err != nil {
		return nil, fmt.Errorf("legacy models: %w", err)
	}
	models, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (modelapi.Model, error) {
		var raw []byte
		var m modelapi.Model
		if err := r.Scan(&raw); err != nil {
			return m, err
		}
		return m, json.Unmarshal(raw, &m)
	})
	if err != nil {
		return nil, fmt.Errorf("legacy models: %w", err)
	}
	return models, nil
}
