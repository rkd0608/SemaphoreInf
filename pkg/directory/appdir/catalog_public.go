package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Public catalog reads (ADR-152 §7). They never return an app name, an engine image digest or
// an upstream address.

type publicModelRow struct {
	id, name, tagline, provider, category, status string
	tier, class, alias, period                    *string
	withdraws                                     *time.Time
	playgroundAllowed, testMode                   bool
}

const publicModelColumns = `model_id, display_name, tagline, provider, category, status, serving_tier, licence_class,
to_char(alias_revision,'YYYY-MM-DD'), start_on_request_period, withdraws_at, playground_allowed, test_mode`

func scanPublicModel(row pgx.Row) (publicModelRow, error) {
	var m publicModelRow
	err := row.Scan(&m.id, &m.name, &m.tagline, &m.provider, &m.category, &m.status, &m.tier, &m.class, &m.alias,
		&m.period, &m.withdraws, &m.playgroundAllowed, &m.testMode)
	return m, err
}

// CatalogPublicModels lists the catalog's realtime models, withdrawn ones excluded.
func (s *Store) CatalogPublicModels(ctx context.Context) ([]modelapi.RealtimeEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	now, err := catalogNow(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+publicModelColumns+` FROM catalog_models
WHERE legacy IS NULL AND (withdraws_at IS NULL OR withdraws_at > $1) ORDER BY model_id`, now)
	if err != nil {
		return nil, fmt.Errorf("catalog models: %w", err)
	}
	models, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (publicModelRow, error) { return scanPublicModel(r) })
	if err != nil {
		return nil, fmt.Errorf("catalog models: %w", err)
	}
	out := make([]modelapi.RealtimeEntry, 0, len(models))
	for _, m := range models {
		e, err := s.publicEntry(ctx, m, "", now)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// publicEntry builds one listing entry for the alias (rev "") or a pinned revision.
func (s *Store) publicEntry(ctx context.Context, m publicModelRow, rev string, now time.Time) (modelapi.RealtimeEntry, error) {
	e := modelapi.RealtimeEntry{
		ID: m.id, Name: m.name, Category: m.category, Status: m.status, Tagline: m.tagline, Provider: m.provider,
		Endpoint: modelapi.RealtimeEndpoint, Voices: []modelapi.Voice{}, Languages: []string{},
		StartOnRequest: m.period != nil && *m.period == now.UTC().Format("2006-01"), WithdrawsAt: m.withdraws,
		PlaygroundAllowed: m.playgroundAllowed, TestMode: m.testMode, Samples: []modelapi.Sample{},
	}
	if m.class != nil {
		e.LicenseClass = *m.class
	}
	if rev == "" {
		if m.alias == nil {
			e.StatusLine = modelapi.StatusLine(modelapi.StatusInputs{})
			return e, nil
		}
		rev = *m.alias
	}
	var engine, version, tier, class, release string
	var caps, controls, samples json.RawMessage
	var warm, open, modelOpen bool
	var gpuType string
	var gpus, sessions *int
	var gpuHour *int64
	// warm: a replica of the revision's app is running now (app_allocations, migration 0006).
	err := s.pool.QueryRow(ctx, `
SELECT r.engine_name, r.engine_version, r.serving_tier, r.licence_class, r.capabilities, r.control_schema, r.samples,
       EXISTS (SELECT 1 FROM app_allocations a WHERE a.app = r.app AND a.state = 'running'
               AND a.org_id = (SELECT owner_org FROM catalog_settings)),
       r.release_id, catalog_licence_api_open(r.release_id, r.licence_class),
       NOT EXISTS (SELECT 1 FROM catalog_revisions v WHERE v.model_id=r.model_id AND v.state IN ('serving','deprecated')
                   AND NOT catalog_licence_api_open(v.release_id, v.licence_class)),
       r.gpu_type, r.gpus_per_replica, r.sessions_per_replica,
       (SELECT p.micros_per_gpu_hour FROM app_gpu_prices p WHERE p.gpu_type=r.gpu_type AND p.effective_from <= $3
        ORDER BY p.effective_from DESC LIMIT 1)
FROM catalog_revisions r WHERE r.model_id=$1 AND r.revision_id=$2::date AND r.state <> 'candidate'`, m.id, rev, now).Scan(
		&engine, &version, &tier, &class, &caps, &controls, &samples, &warm, &release, &open, &modelOpen,
		&gpuType, &gpus, &sessions, &gpuHour)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, fmt.Errorf("catalog entry %s: %w", m.id, err)
	}
	e.Revision, e.ServingTier, e.Capabilities, e.Engine = rev, tier, caps, engine+" "+version
	e.Dedicated = dedicatedEconomics(class, open, gpuType, gpus, sessions, gpuHour)
	if m.alias == nil || rev != *m.alias {
		e.LicenseClass = class
	} else {
		open = open && modelOpen
	}
	if e.LicenseClass == modelapi.LicenceCommercialConditions {
		// The alias carries the conditions of every serving revision under one; a pinned
		// revision its own.
		if e.LicenceConditions, err = catalogLicenceConditions(ctx, s.pool, m.id, rev, m.alias != nil && rev == *m.alias); err != nil {
			return e, err
		}
	}
	e.ReplicaState = modelapi.ReplicaCold
	if warm {
		e.ReplicaState = modelapi.ReplicaWarm
	}
	if string(controls) != "{}" {
		e.ControlSchema = controls
	}
	if err := json.Unmarshal(samples, &e.Samples); err != nil {
		return e, fmt.Errorf("catalog entry %s: samples: %w", m.id, err)
	}
	e.LicenceBadge = modelapi.LicenceBadge(e.LicenseClass, open)
	e.StatusLine = modelapi.StatusLine(modelapi.StatusInputs{Tier: tier, Revision: rev, Licence: e.LicenseClass,
		LicenceOpen: open, TestMode: m.testMode, Replica: e.ReplicaState})
	var c struct {
		Voices []string `json:"voices"`
	}
	if json.Unmarshal(caps, &c) == nil {
		for _, v := range c.Voices {
			e.Voices = append(e.Voices, modelapi.Voice{ID: v, Name: v})
		}
	}
	price, err := catalogPriceAt(ctx, s.pool, m.id, rev, now)
	if err != nil {
		return e, err
	}
	if price != nil {
		e.Price = &modelapi.Price{Unit: modelapi.PerMinute, MicrosPerUnit: price.MicrosPerMinute}
	}
	return e, nil
}

// CatalogPublicModel is one model's page: the alias's revision, or the pinned one, with every
// non-candidate revision, its conformance and benchmark, the alias history and the licence.
func (s *Store) CatalogPublicModel(ctx context.Context, ref modelapi.CatalogRef) (modelapi.RealtimeDetail, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	now, err := catalogNow(ctx, s.pool)
	if err != nil {
		return modelapi.RealtimeDetail{}, err
	}
	m, err := scanPublicModel(s.pool.QueryRow(ctx, `SELECT `+publicModelColumns+` FROM catalog_models
WHERE model_id=$1 AND legacy IS NULL AND (withdraws_at IS NULL OR withdraws_at > $2)`, ref.Model, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return modelapi.RealtimeDetail{}, ErrNotFound
	}
	if err != nil {
		return modelapi.RealtimeDetail{}, fmt.Errorf("catalog model %s: %w", ref.Model, err)
	}
	entry, err := s.publicEntry(ctx, m, ref.Revision, now)
	if err != nil {
		return modelapi.RealtimeDetail{}, err
	}
	d := modelapi.RealtimeDetail{RealtimeEntry: entry, Revisions: []modelapi.RevisionSummary{}, AliasHistory: []modelapi.AliasMove{}}
	if err := s.detailRevisions(ctx, &d); err != nil {
		return d, err
	}
	if err := s.detailHistory(ctx, &d); err != nil {
		return d, err
	}
	if entry.Revision != "" {
		if err := s.detailEvidence(ctx, &d, m.playgroundAllowed); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (s *Store) detailRevisions(ctx context.Context, d *modelapi.RealtimeDetail) error {
	rows, err := s.pool.Query(ctx, `
SELECT to_char(revision_id,'YYYY-MM-DD'), state, serving_tier, engine_name, engine_version, published_at, retires_at,
       COALESCE(to_char(replacement,'YYYY-MM-DD'),'')
FROM catalog_revisions WHERE model_id=$1 AND state <> 'candidate' ORDER BY revision_id DESC`, d.ID)
	if err != nil {
		return fmt.Errorf("catalog revisions: %w", err)
	}
	d.Revisions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (modelapi.RevisionSummary, error) {
		var v modelapi.RevisionSummary
		return v, r.Scan(&v.ID, &v.State, &v.ServingTier, &v.Engine, &v.EngineVersion, &v.PublishedAt, &v.RetiresAt, &v.Replacement)
	})
	if err != nil {
		return fmt.Errorf("catalog revisions: %w", err)
	}
	return nil
}

func (s *Store) detailHistory(ctx context.Context, d *modelapi.RealtimeDetail) error {
	rows, err := s.pool.Query(ctx, `
SELECT COALESCE(to_char(from_revision,'YYYY-MM-DD'),''), to_char(to_revision,'YYYY-MM-DD'), moved_at, reason
FROM catalog_alias_history WHERE model_id=$1 ORDER BY moved_at DESC, move_id DESC LIMIT 100`, d.ID)
	if err != nil {
		return fmt.Errorf("alias history: %w", err)
	}
	d.AliasHistory, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (modelapi.AliasMove, error) {
		var a modelapi.AliasMove
		return a, r.Scan(&a.From, &a.To, &a.MovedAt, &a.Reason)
	})
	if err != nil {
		return fmt.Errorf("alias history: %w", err)
	}
	return nil
}

func (s *Store) detailEvidence(ctx context.Context, d *modelapi.RealtimeDetail, playgroundAllowed bool) error {
	var conf, bench modelapi.Evidence
	var licence modelapi.LicenceInfo
	var release string
	err := s.pool.QueryRow(ctx, `
SELECT r.conformance, r.conformance_path, r.conformance_sha256, r.benchmark, r.benchmark_path, r.benchmark_sha256,
       l.licence_id, l.licence_url, r.licence_class, r.release_id
FROM catalog_revisions r JOIN catalog_releases l USING (release_id)
WHERE r.model_id=$1 AND r.revision_id=$2::date`, d.ID, d.Revision).Scan(
		&conf.Data, &conf.Report, &conf.SHA256, &bench.Data, &bench.Report, &bench.SHA256,
		&licence.ID, &licence.URL, &licence.Class, &release)
	if err != nil {
		return fmt.Errorf("catalog evidence: %w", err)
	}
	if licence.Class == modelapi.LicenceCommercialConditions {
		if licence.Conditions, err = catalogLicenceConditions(ctx, s.pool, d.ID, d.Revision, false); err != nil {
			return err
		}
	}
	licence.PlaygroundAllowed = playgroundAllowed
	d.Conformance, d.Benchmark, d.Licence = &conf, &bench, &licence
	return nil
}

// dedicatedEconomics is a revision's dedicated-copy price per replica, when its own licence
// allows a copy (ADR-152 §5: commercial, commercial_conditions, or needs_agreement with the
// agreement recorded) and its GPU set has a reviewed price.
func dedicatedEconomics(class string, open bool, gpuType string, gpus, sessions *int, gpuHour *int64) *modelapi.DedicatedEconomics {
	if !open || catalogCopyLicenceGate(class, open) != nil || gpuType == "" || gpus == nil || sessions == nil || gpuHour == nil {
		return nil
	}
	return &modelapi.DedicatedEconomics{
		GPUSet: fmt.Sprintf("%dx %s", *gpus, gpuType), GPUType: gpuType, GPUsPerReplica: *gpus,
		ReplicaPriceMicrosPerHour: int64(*gpus) * *gpuHour, SessionsPerReplicaAtTarget: *sessions,
	}
}
