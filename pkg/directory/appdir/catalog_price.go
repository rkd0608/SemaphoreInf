package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// CatalogPriceInput sets a revision's next price. Margin and utilisation default to the tier's
// target and the model's planned utilisation; effective_from defaults to now.
type CatalogPriceInput struct {
	MarginBP      *int       `json:"margin_bp"`
	UtilisationBP *int       `json:"utilisation_bp"`
	EffectiveFrom *time.Time `json:"effective_from"`
}

// CatalogPrice is one immutable price record with the inputs it was computed from.
type CatalogPrice struct {
	ID                  string    `json:"id"`
	Model               string    `json:"model"`
	Revision            string    `json:"revision"`
	MicrosPerMinute     int64     `json:"micros_per_minute"`
	EffectiveFrom       time.Time `json:"effective_from"`
	GPUType             string    `json:"gpu_type"`
	GPUPriceID          string    `json:"gpu_price_id"`
	GPUHourlyCostMicros int64     `json:"gpu_hourly_cost_micros"`
	GPUsPerReplica      int       `json:"gpus_per_replica"`
	SessionsPerReplica  int       `json:"sessions_per_replica"`
	UtilisationBP       int       `json:"utilisation_bp"`
	MarginBP            int       `json:"margin_bp"`
	BenchmarkRef        string    `json:"benchmark_ref"`
}

// AddCatalogPrice computes and records a revision's price from its capacity-at-SLO benchmark
// and the reviewed provider cost of its GPU type (ADR-152 §6.2-§6.3). An increase on a serving
// revision takes effect no sooner than 30 days after it is announced; a decrease at once.
func (s *Store) AddCatalogPrice(ctx context.Context, actor, model, rev string, in CatalogPriceInput) (CatalogPrice, error) {
	if err := parseRevisionID(rev); err != nil {
		return CatalogPrice{}, err
	}
	var out CatalogPrice
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		now, err := catalogNow(ctx, tx)
		if err != nil {
			return err
		}
		effective := now
		if in.EffectiveFrom != nil {
			if in.EffectiveFrom.Before(now.Add(-time.Minute)) {
				return catalogInvalid("effective_from may not be in the past")
			}
			effective = in.EffectiveFrom.Truncate(time.Microsecond)
			if effective.Before(now) {
				effective = now
			}
		}
		var state, tier, gpuType, benchmarkSHA string
		var gpus, sessions *int
		var warm, isAlias, testMode bool
		// Model, then revision: the catalog's one lock order.
		err = tx.QueryRow(ctx, `SELECT warm_pilot, alias_revision IS NOT DISTINCT FROM $2::date, test_mode FROM catalog_models WHERE model_id=$1 FOR UPDATE`,
			model, rev).Scan(&warm, &isAlias, &testMode)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("add price: %w", err)
		}
		if testMode {
			return catalogConflict("test model %s is free and never priced", model)
		}
		err = tx.QueryRow(ctx, `
SELECT state, serving_tier, gpu_type, gpus_per_replica, sessions_per_replica, benchmark_sha256
FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date FOR UPDATE`, model, rev).Scan(
			&state, &tier, &gpuType, &gpus, &sessions, &benchmarkSHA)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("add price: %w", err)
		}
		if state == "retired" {
			return catalogConflict("revision %s@%s is retired", model, rev)
		}
		if gpuType == "" || gpus == nil || sessions == nil || benchmarkSHA == "" {
			return catalogConflict("a price needs the revision's capacity-at-SLO benchmark (GPU type and count, sessions per replica)")
		}
		var gpuPriceID string
		var gpuCost int64
		err = tx.QueryRow(ctx, `
SELECT price_id, cost_micros_per_gpu_hour FROM app_gpu_prices
WHERE gpu_type=$1 AND effective_from <= $2 ORDER BY effective_from DESC LIMIT 1`, gpuType, now).Scan(&gpuPriceID, &gpuCost)
		if errors.Is(err, pgx.ErrNoRows) {
			return catalogConflict("no reviewed provider price for %s yet", gpuType)
		}
		if err != nil {
			return fmt.Errorf("add price: %w", err)
		}
		inputs := modelapi.PriceInputs{GPUHourlyCostMicros: gpuCost, GPUsPerReplica: *gpus, SessionsPerReplica: *sessions,
			MarginBP: modelapi.DefaultMarginBP(tier), UtilisationBP: modelapi.DefaultUtilisationBP(warm)}
		if in.MarginBP != nil {
			inputs.MarginBP = *in.MarginBP
		}
		if in.UtilisationBP != nil {
			inputs.UtilisationBP = *in.UtilisationBP
		}
		micros, err := modelapi.CostPlusPrice(inputs)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrCatalogInvalid, err)
		}
		prior, err := priorPrice(ctx, tx, model, rev, effective)
		if err != nil {
			return err
		}
		if state != "candidate" && prior > 0 && micros > prior && effective.Before(now.Add(CatalogPriceIncreaseNotice)) {
			return catalogConflict("a price increase on a serving revision takes effect at least 30 days after it is announced")
		}
		id, err := newCatalogID("cpr_")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO catalog_prices (price_id, model_id, revision_id, micros_per_minute, effective_from, gpu_type, gpu_price_id,
  gpu_hourly_cost_micros, gpus_per_replica, sessions_per_replica, utilisation, margin, benchmark_ref, created_by)
VALUES ($1,$2,$3::date,$4,$5,$6,$7,$8,$9,$10,$11::numeric/10000,$12::numeric/10000,$13,$14)`,
			id, model, rev, micros, effective, gpuType, gpuPriceID, gpuCost, *gpus, *sessions,
			inputs.UtilisationBP, inputs.MarginBP, benchmarkSHA, actor); err != nil {
			return fmt.Errorf("add price: %w", err)
		}
		// Only a cut to the alias's price in effect now counts as repricing after a failed review.
		if isAlias && !effective.After(now) && prior > 0 && micros < prior {
			if err := reopenAfterReview(ctx, tx, model, "repriced"); err != nil {
				return err
			}
		}
		out = CatalogPrice{ID: id, Model: model, Revision: rev, MicrosPerMinute: micros, EffectiveFrom: effective,
			GPUType: gpuType, GPUPriceID: gpuPriceID, GPUHourlyCostMicros: gpuCost, GPUsPerReplica: *gpus,
			SessionsPerReplica: *sessions, UtilisationBP: inputs.UtilisationBP, MarginBP: inputs.MarginBP, BenchmarkRef: benchmarkSHA}
		return auditCatalog(ctx, tx, actor, "catalog.price.add", model+"@"+rev, out)
	})
	return out, err
}

// priorPrice is the price that would otherwise apply at effective, or 0 when none would.
func priorPrice(ctx context.Context, tx pgx.Tx, model, rev string, effective time.Time) (int64, error) {
	var prior int64
	err := tx.QueryRow(ctx, `
SELECT micros_per_minute FROM catalog_prices WHERE model_id=$1 AND revision_id=$2::date AND effective_from <= $3
ORDER BY effective_from DESC LIMIT 1`, model, rev, effective).Scan(&prior)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("prior price: %w", err)
	}
	return prior, nil
}

// catalogPriceAt is the revision's price in effect at t, or nil when none is.
func catalogPriceAt(ctx context.Context, q costQuerier, model, rev string, t time.Time) (*CatalogPrice, error) {
	var p CatalogPrice
	var utilisation, margin float64
	err := q.QueryRow(ctx, `
SELECT price_id, micros_per_minute, effective_from, gpu_type, gpu_price_id, gpu_hourly_cost_micros, gpus_per_replica,
       sessions_per_replica, utilisation::float8, margin::float8, benchmark_ref
FROM catalog_prices WHERE model_id=$1 AND revision_id=$2::date AND effective_from <= $3
ORDER BY effective_from DESC LIMIT 1`, model, rev, t).Scan(&p.ID, &p.MicrosPerMinute, &p.EffectiveFrom, &p.GPUType,
		&p.GPUPriceID, &p.GPUHourlyCostMicros, &p.GPUsPerReplica, &p.SessionsPerReplica, &utilisation, &margin, &p.BenchmarkRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read price: %w", err)
	}
	p.Model, p.Revision = model, rev
	p.UtilisationBP, p.MarginBP = int(utilisation*10000+0.5), int(margin*10000+0.5)
	return &p, nil
}

// reopenAfterReview lifts a failed 30-day review's playground-only state once the model is
// repriced or tuned, and starts a fresh review window.
func reopenAfterReview(ctx context.Context, tx pgx.Tx, model, why string) error {
	if _, err := tx.Exec(ctx, `
UPDATE catalog_models SET playground_only=FALSE, playground_only_reason='',
  cost_review_due=CASE WHEN serving_tier='preview' THEN clock_timestamp() + interval '30 days' END,
  updated_at=clock_timestamp()
WHERE model_id=$1 AND playground_only`, model); err != nil {
		return fmt.Errorf("reopen after review (%s): %w", why, err)
	}
	return nil
}
