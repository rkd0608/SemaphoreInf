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
	// CatalogColdStartSeconds is the warm-up a start is charged for until its revision has
	// enough measured starts (catalog_cold_start.go, ADR-153): about 20 minutes on prod.
	CatalogColdStartSeconds = 20 * 60
	// catalogStartLock serialises start requests so two cannot both fit under the total cap.
	catalogStartLock = int64(0x5e3a_ca7a_0002)
	// Refusal reasons, as stored and returned.
	CatalogStartRefusedModelCap = "model_loss_cap"
	CatalogStartRefusedTotalCap = "catalog_loss_cap"
	// CatalogStartRefusedDailyLimit: a strict payer's user already started a model today (UTC).
	CatalogStartRefusedDailyLimit = "daily_start_limit"
	// CatalogStartRefusedNoCost: a preview without a reviewed GPU cost cannot be charged, so it
	// is not started.
	CatalogStartRefusedNoCost = "no_cost_estimate"
	// CatalogStrictStartsPerDay is how many cold starts a free-credit-only user may request a day.
	CatalogStrictStartsPerDay = 1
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
	Strict   bool   // a free-credit-only payer: one start per user (across orgs; per org without a user) per UTC day
}

// CatalogStartDecision says whether the start may go ahead and what it was charged.
type CatalogStartDecision struct {
	Admitted            bool   `json:"admitted"`
	Refusal             string `json:"refusal,omitempty"`
	EstimatedCostMicros int64  `json:"estimated_cost_micros"`
	ModelLossMicros     int64  `json:"model_loss_micros"`
	TotalLossMicros     int64  `json:"total_loss_micros"`
	// Joined: a start of the same revision is still warming up, so this one rides on it.
	Joined bool `json:"joined,omitempty"`
	// RetryAt is when a refused start may be asked again: the next UTC midnight for the daily
	// limit, zero for the loss caps (the next sweep decides).
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// RecordCatalogStartRequest records a start request and decides it. It is idempotent per
// revision: while an admitted start is within its warm-up, further requests join it, charged
// nothing and using no daily start, so concurrent cold admissions count once. A strict payer's user gets
// one admitted start per UTC day, on any model. Previews are charged and capped; warm pilots,
// tuned models and test models start without a charge. A refusal is recorded and returned
// with ErrCatalogStartRefused.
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
		var warm, testMode bool
		err := tx.QueryRow(ctx, `SELECT warm_pilot, test_mode FROM catalog_models WHERE model_id=$1 AND legacy IS NULL FOR UPDATE`,
			req.Model).Scan(&warm, &testMode)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("start request: %w", err)
		}
		// The requested revision's own tier decides the cap: a pinned preview of a model whose
		// alias is tuned is still a preview.
		var tier string
		err = tx.QueryRow(ctx, `SELECT serving_tier FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date AND state <> 'candidate'`,
			req.Model, req.Revision).Scan(&tier)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("start request: %w", err)
		}
		// Read the clock after the model lock, so a sweep that committed first is seen whole.
		now, err := catalogNow(ctx, tx)
		if err != nil {
			return err
		}
		// The warm-up window: the revision's measured p95 start, or the fixed estimate.
		warmup, err := catalogColdStartSeconds(ctx, tx, req.Model, req.Revision, now)
		if err != nil {
			return err
		}
		// The advisory lock serialises this check with the insert below across callers.
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM catalog_start_requests WHERE model_id=$1 AND revision_id=$2::date AND admitted AND NOT joined
               AND requested_at > $3::timestamptz - make_interval(secs => $4))`,
			req.Model, req.Revision, now, warmup).Scan(&d.Joined); err != nil {
			return fmt.Errorf("start request: %w", err)
		}
		if req.Strict && !d.Joined {
			utc := now.UTC()
			day := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
			var used int
			if err := tx.QueryRow(ctx, `
SELECT count(*) FROM catalog_start_requests
WHERE user_id=$2 AND ($2 <> '' OR org_id=$1) AND admitted AND NOT joined AND requested_at >= $3`,
				req.OrgID, req.UserID, day).Scan(&used); err != nil {
				return fmt.Errorf("start request: %w", err)
			}
			if used >= CatalogStrictStartsPerDay {
				d.Refusal, d.RetryAt = CatalogStartRefusedDailyLimit, day.AddDate(0, 0, 1)
			}
		}
		capped := tier == modelapi.TierPreview && !warm && !testMode
		if capped && d.Refusal == "" && !d.Joined {
			if d.EstimatedCostMicros, err = coldStartEstimate(ctx, tx, req.Model, req.Revision, now, warmup); err != nil {
				return err
			}
			if d.ModelLossMicros, d.TotalLossMicros, err = catalogLossNow(ctx, tx, req.Model, now); err != nil {
				return err
			}
			switch {
			case d.EstimatedCostMicros == 0:
				d.Refusal = CatalogStartRefusedNoCost
			case d.ModelLossMicros+d.EstimatedCostMicros > CatalogModelLossCapMicros:
				d.Refusal = CatalogStartRefusedModelCap
			case d.TotalLossMicros+d.EstimatedCostMicros > CatalogTotalLossCapMicros:
				d.Refusal = CatalogStartRefusedTotalCap
			}
		}
		d.Admitted = d.Refusal == ""
		_, err = tx.Exec(ctx, `
INSERT INTO catalog_start_requests (model_id, revision_id, org_id, user_id, purpose, strict, requested_at,
  estimated_cost_micros, admitted, refusal, joined)
VALUES ($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, req.Model, req.Revision, req.OrgID, req.UserID, req.Purpose, req.Strict, now,
			d.EstimatedCostMicros, d.Admitted, d.Refusal, d.Joined)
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
// was computed from, or the reviewed provider price for its GPU type, times its GPU count,
// for warmup seconds. It is 0 for a revision without a GPU type or a reviewed price, which a
// capped start refuses.
func coldStartEstimate(ctx context.Context, tx pgx.Tx, model, rev string, now time.Time, warmup int64) (int64, error) {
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
	return hourly * warmup / 3600, nil
}

// catalogLossNow is the month-to-date loss of one model and of every preview: the last sweep's
// figure for this month plus the estimates of starts admitted since a warm-up before that
// sweep. A start's warm-up runs after admission, so a sweep just after it has not yet read its
// cost; counting a warm-up's length back from the sweep errs on the safe side.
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
                       AND (m.loss_period IS DISTINCT FROM $2
                            OR q.requested_at > m.loss_swept_at - make_interval(secs => $4))), 0) AS loss
  FROM catalog_models m
  WHERE m.serving_tier = 'preview' AND NOT m.warm_pilot AND NOT m.test_mode
)
SELECT COALESCE((SELECT loss FROM per_model WHERE model_id = $1), 0)::bigint, COALESCE(sum(loss), 0)::bigint FROM per_model`,
		model, period, month, CatalogColdStartSeconds).Scan(&modelLoss, &total)
	if err != nil {
		return 0, 0, fmt.Errorf("catalog loss: %w", err)
	}
	return modelLoss, total, nil
}
