package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Cold-start accounting (Plan 39 §9a). Starting a cold preview costs warm-up GPU time that no
// session pays for. The gateway reports every start request here; a preview start is charged
// an estimate against the loss cap until the next sweep reads the real cost, and refused when
// it would pass the model's $300 or the all-preview $2,000 cap.

const (
	// CatalogColdStartSeconds is the warm-up a start is charged for: about 20 minutes on prod.
	CatalogColdStartSeconds = 20 * 60
	// catalogStartLock serialises start requests so two cannot both fit under the total cap.
	catalogStartLock = int64(0x5e3a_ca7a_0002)
	// Refusal reasons, as stored and returned.
	CatalogStartRefusedModelCap = "model_loss_cap"
	CatalogStartRefusedTotalCap = "catalog_loss_cap"
)

// ErrCatalogStartRefused is returned (wrapped) when a start would pass a loss cap.
var ErrCatalogStartRefused = errors.New("appdir: cold start refused by the catalog loss cap")

// CatalogStartRequest is one request to start a cold catalog model, as the gateway saw it.
type CatalogStartRequest struct {
	Model    string // owner/name
	Revision string // YYYY-MM-DD, the resolved revision
	OrgID    string
	UserID   string // the playground user; "" for API keys
	Purpose  string // api or playground
}

// CatalogStartDecision says whether the start may go ahead and what it was charged.
type CatalogStartDecision struct {
	Admitted            bool   `json:"admitted"`
	Refusal             string `json:"refusal,omitempty"`
	EstimatedCostMicros int64  `json:"estimated_cost_micros"`
	ModelLossMicros     int64  `json:"model_loss_micros"`
	TotalLossMicros     int64  `json:"total_loss_micros"`
}

// RecordCatalogStartRequest records a start request and decides it. Previews are charged and
// capped; warm pilots, tuned models and test models start without a charge. A refusal is
// recorded and returned with ErrCatalogStartRefused.
func (s *Store) RecordCatalogStartRequest(ctx context.Context, req CatalogStartRequest) (CatalogStartDecision, error) {
	if err := validCatalogModel(req.Model); err != nil {
		return CatalogStartDecision{}, err
	}
	if err := parseRevisionID(req.Revision); err != nil {
		return CatalogStartDecision{}, err
	}
	if req.OrgID == "" || (req.Purpose != "api" && req.Purpose != "playground") {
		return CatalogStartDecision{}, catalogInvalid("a start request needs the org and purpose api or playground")
	}
	var d CatalogStartDecision
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, catalogStartLock); err != nil {
			return fmt.Errorf("start lock: %w", err)
		}
		now, err := catalogNow(ctx, tx)
		if err != nil {
			return err
		}
		var tier *string
		var warm, testMode bool
		err = tx.QueryRow(ctx, `SELECT serving_tier, warm_pilot, test_mode FROM catalog_models WHERE model_id=$1 AND legacy IS NULL FOR UPDATE`,
			req.Model).Scan(&tier, &warm, &testMode)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("start request: %w", err)
		}
		capped := tier != nil && *tier == modelapi.TierPreview && !warm && !testMode
		if capped {
			if d.EstimatedCostMicros, err = coldStartEstimate(ctx, tx, req.Model, req.Revision, now); err != nil {
				return err
			}
			if d.ModelLossMicros, d.TotalLossMicros, err = catalogLossNow(ctx, tx, req.Model, now); err != nil {
				return err
			}
			switch {
			case d.ModelLossMicros+d.EstimatedCostMicros > CatalogModelLossCapMicros:
				d.Refusal = CatalogStartRefusedModelCap
			case d.TotalLossMicros+d.EstimatedCostMicros > CatalogTotalLossCapMicros:
				d.Refusal = CatalogStartRefusedTotalCap
			}
		}
		d.Admitted = d.Refusal == ""
		_, err = tx.Exec(ctx, `
INSERT INTO catalog_start_requests (model_id, revision_id, org_id, user_id, purpose, requested_at, estimated_cost_micros, admitted, refusal)
VALUES ($1,$2::date,$3,$4,$5,$6,$7,$8,$9)`, req.Model, req.Revision, req.OrgID, req.UserID, req.Purpose, now,
			d.EstimatedCostMicros, d.Admitted, d.Refusal)
		if err != nil {
			return fmt.Errorf("start request: %w", err)
		}
		return nil
	})
	if err != nil {
		return CatalogStartDecision{}, err
	}
	if !d.Admitted {
		return d, fmt.Errorf("%w: %s", ErrCatalogStartRefused, d.Refusal)
	}
	return d, nil
}

// coldStartEstimate is the warm-up's GPU cost: the reviewed GPU-hour cost the revision's price
// was computed from, or the reviewed provider price for its GPU type, times its GPU count.
// An unpriced revision without a GPU type (or without a reviewed price) is charged nothing.
func coldStartEstimate(ctx context.Context, tx pgx.Tx, model, rev string, now time.Time) (int64, error) {
	var hourly int64
	err := tx.QueryRow(ctx, `
SELECT COALESCE(
         (SELECT p.gpu_hourly_cost_micros * p.gpus_per_replica FROM catalog_prices p
          WHERE p.model_id=r.model_id AND p.revision_id=r.revision_id AND p.effective_from <= $3
          ORDER BY p.effective_from DESC LIMIT 1),
         (SELECT g.cost_micros_per_gpu_hour * r.gpus_per_replica FROM app_gpu_prices g
          WHERE g.gpu_type=r.gpu_type AND g.effective_from <= $3 ORDER BY g.effective_from DESC LIMIT 1),
         0)
FROM catalog_revisions r WHERE r.model_id=$1 AND r.revision_id=$2::date`, model, rev, now).Scan(&hourly)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("cold start estimate: %w", err)
	}
	return hourly * CatalogColdStartSeconds / 3600, nil
}

// catalogLossNow is the month-to-date loss of one model and of every preview: the last sweep's
// figure for this month plus the estimates of starts admitted since that sweep.
func catalogLossNow(ctx context.Context, tx pgx.Tx, model string, now time.Time) (modelLoss, total int64, err error) {
	utc := now.UTC()
	month := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	period := utc.Format("2006-01")
	err = tx.QueryRow(ctx, `
WITH per_model AS (
  SELECT m.model_id,
         CASE WHEN m.loss_period = $2 THEN m.loss_micros ELSE 0 END
         + COALESCE((SELECT sum(q.estimated_cost_micros) FROM catalog_start_requests q
                     WHERE q.model_id = m.model_id AND q.admitted AND q.requested_at >= $3
                       AND (m.loss_period IS DISTINCT FROM $2 OR q.requested_at > m.loss_swept_at)), 0) AS loss
  FROM catalog_models m
  WHERE m.serving_tier = 'preview' AND NOT m.warm_pilot AND NOT m.test_mode
)
SELECT COALESCE((SELECT loss FROM per_model WHERE model_id = $1), 0)::bigint, COALESCE(sum(loss), 0)::bigint FROM per_model`,
		model, period, month).Scan(&modelLoss, &total)
	if err != nil {
		return 0, 0, fmt.Errorf("catalog loss: %w", err)
	}
	return modelLoss, total, nil
}
