package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The preview loss cap and 30-day cost review (ADR-152 §6.4). Previews scale to zero, so cold
// starts and idle replica time no session pays for are Semafore's loss. Unrecovered GPU cost
// is the model's catalog apps' attributed GPU cost (migration 0065) minus their session
// revenue, floored at zero, month to date.

const (
	// CatalogModelLossCapMicros is $300 a calendar month per preview model.
	CatalogModelLossCapMicros = int64(300_000_000)
	// CatalogTotalLossCapMicros is $2,000 a calendar month across every preview.
	CatalogTotalLossCapMicros = int64(2_000_000_000)
	catalogLossAlertPercent   = 80
	catalogLossAlertKind      = "catalog.loss_cap"
	catalogReviewKind         = "catalog.cost_review"
	catalogReviewWindow       = 30 * 24 * time.Hour
	catalogLossTimeout        = 60 * time.Second
	// catalogTotalScope is the all-preview cap's alert scope.
	catalogTotalScope = "*"
)

// CatalogRevenueReader reads session revenue (ADR-151 §11.5) from the shared ledger: what
// caller-pays sessions on these apps were charged in [from, to). R4-billing implements it.
type CatalogRevenueReader interface {
	CatalogSessionRevenueMicros(ctx context.Context, apps []string, from, to time.Time) (int64, error)
}

// CatalogModelLoss is one preview's month to date.
type CatalogModelLoss struct {
	Model          string `json:"model"`
	CostMicros     int64  `json:"cost_micros"`
	RevenueMicros  int64  `json:"revenue_micros"`
	LossMicros     int64  `json:"loss_micros"`
	StartOnRequest bool   `json:"start_on_request"`
}

// CatalogLossReport is what one sweep found and did.
type CatalogLossReport struct {
	Period          string             `json:"period"`
	Models          []CatalogModelLoss `json:"models"`
	TotalLossMicros int64              `json:"total_loss_micros"`
	Alerts          []string           `json:"alerts"`
	PlaygroundOnly  []string           `json:"playground_only"`
}

type previewModel struct {
	id        string
	apps      []string
	reviewDue *time.Time
	period    *string
}

// SweepCatalogLossCap computes every preview's unrecovered cost for the month, alerts once per
// scope and level at 80% and 100%, and marks models past a cap start-on-request for the rest
// of the month. With revenue nil (no ledger yet) every cost counts as loss, so the sweep only
// alerts: it marks nothing start-on-request and skips the 30-day review.
func (s *Store) SweepCatalogLossCap(ctx context.Context, revenue CatalogRevenueReader) (CatalogLossReport, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogLossTimeout)
	defer cancel()
	owner, err := catalogOwnerOrg(ctx, s.pool)
	if errors.Is(err, ErrCatalogNotConfigured) {
		return CatalogLossReport{}, nil
	}
	if err != nil {
		return CatalogLossReport{}, err
	}
	now, err := catalogNow(ctx, s.pool)
	if err != nil {
		return CatalogLossReport{}, err
	}
	utc := now.UTC()
	month := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	report := CatalogLossReport{Period: utc.Format("2006-01"), Models: []CatalogModelLoss{}, Alerts: []string{}, PlaygroundOnly: []string{}}
	models, err := previewModels(ctx, s.pool)
	if err != nil {
		return report, err
	}
	for _, m := range models {
		cost, earned, err := s.catalogCostAndRevenue(ctx, owner, m.apps, revenue, month, now)
		if err != nil {
			return report, err
		}
		loss := max(cost-earned, 0)
		report.TotalLossMicros += loss
		// Start requests read this between sweeps; their estimates since now count on top.
		// Without the ledger gross cost is only an upper bound, so the start gate sees 0 and
		// only the estimates of starts since this sweep (the same "alert, stay warm" rule).
		recorded := loss
		if revenue == nil {
			recorded = 0
		}
		if _, err := s.pool.Exec(ctx, `
UPDATE catalog_models SET loss_micros=$2, loss_period=$3, loss_swept_at=$4 WHERE model_id=$1`,
			m.id, recorded, report.Period, now); err != nil {
			return report, fmt.Errorf("record loss %s: %w", m.id, err)
		}
		row := CatalogModelLoss{Model: m.id, CostMicros: cost, RevenueMicros: earned, LossMicros: loss,
			StartOnRequest: m.period != nil && *m.period == report.Period}
		level := lossLevel(loss, CatalogModelLossCapMicros)
		if level > 0 {
			alerted, err := s.alertCatalogLoss(ctx, owner, m.id, report.Period, level, loss, CatalogModelLossCapMicros)
			if err != nil {
				return report, err
			}
			if alerted {
				report.Alerts = append(report.Alerts, fmt.Sprintf("%s:%d", m.id, level))
			}
		}
		// Without the ledger the loss is only an upper bound: alert, but keep previews warm.
		if level == 100 && revenue != nil {
			if err := s.setStartOnRequest(ctx, []string{m.id}, report.Period); err != nil {
				return report, err
			}
			row.StartOnRequest = true
		}
		report.Models = append(report.Models, row)
	}
	if level := lossLevel(report.TotalLossMicros, CatalogTotalLossCapMicros); level > 0 {
		alerted, err := s.alertCatalogLoss(ctx, owner, catalogTotalScope, report.Period, level, report.TotalLossMicros, CatalogTotalLossCapMicros)
		if err != nil {
			return report, err
		}
		if alerted {
			report.Alerts = append(report.Alerts, fmt.Sprintf("%s:%d", catalogTotalScope, level))
		}
		if level == 100 && revenue != nil {
			ids := make([]string, len(models))
			for i, m := range models {
				ids[i] = m.id
				report.Models[i].StartOnRequest = true
			}
			if err := s.setStartOnRequest(ctx, ids, report.Period); err != nil {
				return report, err
			}
		}
	}
	if revenue != nil {
		closed, err := s.reviewCatalogCosts(ctx, owner, models, revenue, now)
		if err != nil {
			return report, err
		}
		report.PlaygroundOnly = closed
	}
	return report, nil
}

// lossLevel is 100 at or past the cap, 80 at or past 80% of it, else 0.
func lossLevel(loss, limit int64) int {
	switch {
	case loss >= limit:
		return 100
	case loss*100 >= limit*catalogLossAlertPercent:
		return catalogLossAlertPercent
	}
	return 0
}

// previewModels lists live previews outside warm pilots with every one of their apps.
func previewModels(ctx context.Context, q costQuerier) ([]previewModel, error) {
	rows, err := q.Query(ctx, `
SELECT m.model_id, array_agg(r.app ORDER BY r.revision_id), m.cost_review_due, m.start_on_request_period
FROM catalog_models m JOIN catalog_revisions r USING (model_id)
WHERE m.serving_tier='preview' AND NOT m.warm_pilot AND NOT m.test_mode AND r.state <> 'candidate'
GROUP BY m.model_id ORDER BY m.model_id`)
	if err != nil {
		return nil, fmt.Errorf("preview models: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (previewModel, error) {
		var m previewModel
		return m, r.Scan(&m.id, &m.apps, &m.reviewDue, &m.period)
	})
	if err != nil {
		return nil, fmt.Errorf("preview models: %w", err)
	}
	return out, nil
}

// catalogCostAndRevenue is the apps' attributed GPU cost and session revenue in [from, to).
func (s *Store) catalogCostAndRevenue(ctx context.Context, owner string, apps []string, revenue CatalogRevenueReader, from, to time.Time) (int64, int64, error) {
	var cost int64
	for _, app := range apps {
		totals, _, err := costAttribution(ctx, s.pool, owner, app, from, to)
		if err != nil {
			return 0, 0, fmt.Errorf("catalog cost of %s: %w", app, err)
		}
		cost += totals.BilledMicros
	}
	if revenue == nil {
		return cost, 0, nil
	}
	earned, err := revenue.CatalogSessionRevenueMicros(ctx, apps, from, to)
	if err != nil {
		return 0, 0, fmt.Errorf("catalog revenue: %w", err)
	}
	return cost, earned, nil
}

// alertCatalogLoss records the alert once per scope, month and level and writes one event to
// the catalog org; it reports whether this call was the one that alerted.
func (s *Store) alertCatalogLoss(ctx context.Context, owner, scope, period string, level int, loss, limit int64) (bool, error) {
	var alerted bool
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO catalog_loss_alerts (scope, period, level, loss_micros, cap_micros) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT DO NOTHING`, scope, period, level, loss, limit)
		if err != nil {
			return fmt.Errorf("loss alert: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		fields, err := json.Marshal(map[string]any{"scope": scope, "period": period, "level": level,
			"loss_micros": loss, "cap_micros": limit})
		if err != nil {
			return fmt.Errorf("loss alert: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, app, subject, fields) VALUES ($1,$2,'',$3,$4)`,
			catalogLossAlertKind, owner, scope, fields); err != nil {
			return fmt.Errorf("loss alert: %w", err)
		}
		alerted = true
		return nil
	})
	return alerted, err
}

func (s *Store) setStartOnRequest(ctx context.Context, models []string, period string) error {
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM catalog_models WHERE model_id = ANY($1) ORDER BY model_id FOR UPDATE`, models); err != nil {
			return fmt.Errorf("start on request: %w", err)
		}
		tag, err := tx.Exec(ctx, `
UPDATE catalog_models SET start_on_request_period=$2, updated_at=clock_timestamp()
WHERE model_id = ANY($1) AND start_on_request_period IS DISTINCT FROM $2`, models, period)
		if err != nil {
			return fmt.Errorf("start on request: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		return auditCatalog(ctx, tx, CatalogOperator, "catalog.loss_cap.start_on_request", period, map[string]any{"models": models})
	})
}

// reviewCatalogCosts runs every due 30-day review: a preview whose revenue did not cover its
// cost over the window becomes playground and benchmarks only until repriced or tuned.
func (s *Store) reviewCatalogCosts(ctx context.Context, owner string, models []previewModel, revenue CatalogRevenueReader, now time.Time) ([]string, error) {
	closed := []string{}
	for _, m := range models {
		if m.reviewDue == nil || now.Before(*m.reviewDue) {
			continue
		}
		due := *m.reviewDue
		from := due.Add(-catalogReviewWindow)
		cost, earned, err := s.catalogCostAndRevenue(ctx, owner, m.apps, revenue, from, due)
		if err != nil {
			return closed, err
		}
		next := due
		for !now.Before(next) {
			next = next.Add(catalogReviewWindow)
		}
		failed := earned < cost
		err = s.catalogTx(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
UPDATE catalog_models SET cost_review_due=$3,
  playground_only = playground_only OR $4,
  playground_only_reason = CASE WHEN $4 AND NOT playground_only THEN $5 ELSE playground_only_reason END,
  updated_at=clock_timestamp()
WHERE model_id=$1 AND cost_review_due=$2`, m.id, due, next, failed,
				fmt.Sprintf("30-day review to %s: revenue %d < cost %d micro-USD", due.UTC().Format(time.DateOnly), earned, cost))
			if err != nil {
				return fmt.Errorf("cost review: %w", err)
			}
			if tag.RowsAffected() != 1 {
				return nil // another host reviewed it
			}
			fields, err := json.Marshal(map[string]any{"model": m.id, "from": from, "to": due, "cost_micros": cost,
				"revenue_micros": earned, "playground_only": failed})
			if err != nil {
				return fmt.Errorf("cost review: %w", err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, app, subject, fields) VALUES ($1,$2,'',$3,$4)`,
				catalogReviewKind, owner, m.id, fields); err != nil {
				return fmt.Errorf("cost review: %w", err)
			}
			return auditCatalog(ctx, tx, CatalogOperator, "catalog.cost_review", m.id, json.RawMessage(fields))
		})
		if err != nil {
			return closed, err
		}
		if failed {
			closed = append(closed, m.id)
		}
	}
	return closed, nil
}
