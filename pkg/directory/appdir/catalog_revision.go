package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// CatalogModelInput is a model's operator-owned display fields (ADR-152 §4.2, §8).
type CatalogModelInput struct {
	DisplayName       string `json:"display_name"`
	Tagline           string `json:"tagline"`
	Provider          string `json:"provider"`
	Category          string `json:"category"`
	Status            string `json:"status"`
	PlaygroundAllowed bool   `json:"playground_allowed"`
	PlaygroundReason  string `json:"playground_reason"`
	WarmPilot         bool   `json:"warm_pilot"`
	// TestMode marks a CPU fake (Plan 39 §9a): free, never priced, outside the loss cap. Only
	// the test-model seeder sets it, when it creates the model; no update changes it.
	TestMode bool `json:"-"`
}

// CatalogEvidence points at a sema-bench report.json and carries what was derived from it.
type CatalogEvidence struct {
	Path   string          `json:"path"`
	SHA256 string          `json:"sha256"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// CatalogRevisionInput registers or replaces a candidate revision (ADR-152 §4.3).
type CatalogRevisionInput struct {
	Revision           string            `json:"revision"` // YYYY-MM-DD; default today (UTC)
	ReleaseID          string            `json:"release_id"`
	WeightsDigest      string            `json:"weights_digest"`
	EngineName         string            `json:"engine_name"`
	EngineVersion      string            `json:"engine_version"`
	EngineImageDigest  string            `json:"engine_image_digest"`
	ProtocolVersion    string            `json:"protocol_version"`
	App                string            `json:"app"`
	ServingTier        string            `json:"serving_tier"`
	Capabilities       json.RawMessage   `json:"capabilities"`
	Conformance        CatalogEvidence   `json:"conformance"`
	ConformancePassed  bool              `json:"conformance_passed"`
	Benchmark          CatalogEvidence   `json:"benchmark"`
	GPUType            string            `json:"gpu_type"`
	GPUsPerReplica     *int              `json:"gpus_per_replica"`
	SessionsPerReplica *int              `json:"sessions_per_replica"`
	ControlSchema      json.RawMessage   `json:"control_schema"`
	Samples            []modelapi.Sample `json:"samples"`
}

// CatalogRevision is one revision as the operator sees it.
type CatalogRevision struct {
	Model        string     `json:"model"`
	Revision     string     `json:"revision"`
	ReleaseID    string     `json:"release_id"`
	App          string     `json:"app"`
	ServingTier  string     `json:"serving_tier"`
	LicenceClass string     `json:"licence_class"`
	State        string     `json:"state"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	RetiresAt    *time.Time `json:"retires_at,omitempty"`
	Replacement  string     `json:"replacement,omitempty"`
}

func validCatalogModel(model string) error {
	if !modelapi.ValidModelID(model) {
		return catalogInvalid("model id %q must be owner/name", model)
	}
	return nil
}

func parseRevisionID(rev string) error {
	if !modelapi.ValidRevisionID(rev) {
		return catalogInvalid("revision %q must be a YYYY-MM-DD date", rev)
	}
	return nil
}

// PutCatalogModel creates or updates a catalog model's display fields and playground flag.
// A model goes live only once its alias points at a serving revision.
func (s *Store) PutCatalogModel(ctx context.Context, actor, model string, in CatalogModelInput) error {
	if err := validCatalogModel(model); err != nil {
		return err
	}
	if in.Status == "" {
		in.Status = "coming_soon"
	}
	if in.PlaygroundAllowed && strings.TrimSpace(in.PlaygroundReason) == "" {
		return catalogInvalid("playground_allowed needs a playground_reason")
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		var alias *time.Time
		err := tx.QueryRow(ctx, `SELECT alias_revision FROM catalog_models WHERE model_id=$1 FOR UPDATE`, model).Scan(&alias)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("put model: %w", err)
		}
		if in.Status == "live" && alias == nil {
			return catalogConflict("a model is live only once its alias points at a serving revision")
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO catalog_models (model_id, display_name, tagline, provider, category, status, playground_allowed,
  playground_reason, warm_pilot, test_mode)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (model_id) DO UPDATE SET display_name=EXCLUDED.display_name, tagline=EXCLUDED.tagline,
  provider=EXCLUDED.provider, category=EXCLUDED.category, status=EXCLUDED.status,
  playground_allowed=EXCLUDED.playground_allowed, playground_reason=EXCLUDED.playground_reason,
  warm_pilot=EXCLUDED.warm_pilot, updated_at=clock_timestamp()`,
			model, in.DisplayName, in.Tagline, in.Provider, in.Category, in.Status, in.PlaygroundAllowed,
			strings.TrimSpace(in.PlaygroundReason), in.WarmPilot, in.TestMode); err != nil {
			return fmt.Errorf("put model: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.model.put", model, in)
	})
}

// AddCatalogRevision registers a candidate revision, or replaces one still a candidate. Its
// weights and licence class come from the release; its app must be the catalog org's.
func (s *Store) AddCatalogRevision(ctx context.Context, actor, model string, in CatalogRevisionInput) (CatalogRevision, error) {
	if err := validCatalogModel(model); err != nil {
		return CatalogRevision{}, err
	}
	if in.Revision == "" {
		in.Revision = time.Now().UTC().Format(modelapi.RevisionLayout)
	}
	if err := parseRevisionID(in.Revision); err != nil {
		return CatalogRevision{}, err
	}
	if len(in.Capabilities) == 0 {
		return CatalogRevision{}, catalogInvalid("capabilities are required")
	}
	if in.Conformance.Data == nil {
		in.Conformance.Data = json.RawMessage(`[]`)
	}
	if in.Benchmark.Data == nil {
		in.Benchmark.Data = json.RawMessage(`{}`)
	}
	if len(in.ControlSchema) == 0 {
		in.ControlSchema = json.RawMessage(`{}`)
	}
	samples, err := samplesJSON(in.Samples)
	if err != nil {
		return CatalogRevision{}, err
	}
	var out CatalogRevision
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		owner, err := catalogOwnerOrg(ctx, tx)
		if err != nil {
			return err
		}
		var appOwner string
		err = tx.QueryRow(ctx, `SELECT tenant_id FROM app_registry WHERE app=$1`, in.App).Scan(&appOwner) // app is the key
		if err == nil && appOwner != owner {
			return catalogConflict("app %s belongs to another org", in.App)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("add revision: %w", err)
		}
		var repo, commit, class, releaseState string
		// FOR SHARE: a concurrent licence review (FOR UPDATE) either finishes first, so this reads
		// its class, or waits for this insert and then updates the new revision too.
		err = tx.QueryRow(ctx, `SELECT repo, revision, licence_class, state FROM catalog_releases WHERE release_id=$1 FOR SHARE`,
			in.ReleaseID).Scan(&repo, &commit, &class, &releaseState)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: release %s", ErrNotFound, in.ReleaseID)
		}
		if err != nil {
			return fmt.Errorf("add revision: %w", err)
		}
		if releaseState == "rejected" {
			return catalogConflict("release %s was rejected", in.ReleaseID)
		}
		var testMode bool
		var source string
		if err := tx.QueryRow(ctx, `SELECT m.test_mode, l.source FROM catalog_models m, catalog_releases l
WHERE m.model_id=$1 AND l.release_id=$2`, model, in.ReleaseID).Scan(&testMode, &source); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("add revision: %w", err)
		}
		if testMode != (source == "semafore") {
			return catalogConflict("test models serve only Semafore's own releases, and only test models do")
		}
		// Release, then model, then revision: the catalog's one lock order.
		var firstRevision bool
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM catalog_revisions WHERE model_id=$1)
FROM catalog_models WHERE model_id=$1 FOR UPDATE`, model).Scan(&firstRevision); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("add revision: %w", err)
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO catalog_revisions (model_id, revision_id, release_id, weights_repo, weights_commit, weights_digest,
  engine_name, engine_version, engine_image_digest, protocol_version, app, serving_tier, licence_class, capabilities,
  conformance_path, conformance_sha256, conformance, conformance_passed, benchmark_path, benchmark_sha256, benchmark,
  gpu_type, gpus_per_replica, sessions_per_replica, created_by, control_schema, samples)
VALUES ($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)
ON CONFLICT (model_id, revision_id) DO UPDATE SET release_id=EXCLUDED.release_id, weights_repo=EXCLUDED.weights_repo,
  weights_commit=EXCLUDED.weights_commit, weights_digest=EXCLUDED.weights_digest, engine_name=EXCLUDED.engine_name,
  engine_version=EXCLUDED.engine_version, engine_image_digest=EXCLUDED.engine_image_digest,
  protocol_version=EXCLUDED.protocol_version, app=EXCLUDED.app, serving_tier=EXCLUDED.serving_tier,
  licence_class=EXCLUDED.licence_class, capabilities=EXCLUDED.capabilities,
  conformance_path=EXCLUDED.conformance_path, conformance_sha256=EXCLUDED.conformance_sha256,
  conformance=EXCLUDED.conformance, conformance_passed=EXCLUDED.conformance_passed,
  benchmark_path=EXCLUDED.benchmark_path, benchmark_sha256=EXCLUDED.benchmark_sha256, benchmark=EXCLUDED.benchmark,
  gpu_type=EXCLUDED.gpu_type, gpus_per_replica=EXCLUDED.gpus_per_replica,
  sessions_per_replica=EXCLUDED.sessions_per_replica, control_schema=EXCLUDED.control_schema,
  samples=EXCLUDED.samples
WHERE catalog_revisions.state = 'candidate'`,
			model, in.Revision, in.ReleaseID, repo, commit, in.WeightsDigest, in.EngineName, in.EngineVersion,
			in.EngineImageDigest, in.ProtocolVersion, in.App, in.ServingTier, class, in.Capabilities,
			in.Conformance.Path, in.Conformance.SHA256, in.Conformance.Data, in.ConformancePassed,
			in.Benchmark.Path, in.Benchmark.SHA256, in.Benchmark.Data, in.GPUType, in.GPUsPerReplica,
			in.SessionsPerReplica, actor, in.ControlSchema, samples)
		if err != nil {
			return fmt.Errorf("add revision: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return catalogConflict("revision %s@%s is no longer a candidate; a change is a new revision", model, in.Revision)
		}
		// A starting position may open the release's model in the playground meanwhile (ADR-152
		// §5), once, with the model's first revision; the operator's later decisions stand.
		if firstRevision {
			if _, err := tx.Exec(ctx, `
UPDATE catalog_models m SET playground_allowed=TRUE, playground_reason=l.licence_playground_reason, updated_at=clock_timestamp()
FROM catalog_releases l WHERE m.model_id=$1 AND l.release_id=$2 AND l.licence_playground_reason <> ''
  AND NOT m.playground_allowed AND m.playground_reason = ''`, model, in.ReleaseID); err != nil {
				return fmt.Errorf("add revision: %w", err)
			}
		}
		if out, err = readCatalogRevision(ctx, tx, model, in.Revision); err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.revision.add", model+"@"+in.Revision, map[string]any{
			"release_id": in.ReleaseID, "app": in.App, "engine": in.EngineName + " " + in.EngineVersion,
			"engine_image_digest": in.EngineImageDigest, "serving_tier": in.ServingTier})
	})
	return out, err
}

// lockedRevision is a revision read under the publish path's locks.
type lockedRevision struct {
	state, class, app, tier, conformanceSHA, releaseID string
	passed, playgroundOnly, testMode                   bool
}

// lockCatalogRevision locks, in order, the release (FOR UPDATE: publish writes it), the model
// and the revision, and reads what publishing checks.
func lockCatalogRevision(ctx context.Context, tx pgx.Tx, model, rev string) (lockedRevision, error) {
	var r lockedRevision
	err := tx.QueryRow(ctx, `SELECT release_id FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date`, model, rev).Scan(&r.releaseID)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, fmt.Errorf("lock revision: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, r.releaseID); err != nil {
		return r, fmt.Errorf("lock revision: %w", err)
	}
	if err := tx.QueryRow(ctx, `SELECT playground_only, test_mode FROM catalog_models WHERE model_id=$1 FOR UPDATE`, model).Scan(&r.playgroundOnly, &r.testMode); err != nil {
		return r, fmt.Errorf("lock revision: %w", err)
	}
	var releaseID string
	err = tx.QueryRow(ctx, `
SELECT state, licence_class, app, serving_tier, conformance_sha256, conformance_passed, release_id
FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date FOR UPDATE`, model, rev).Scan(
		&r.state, &r.class, &r.app, &r.tier, &r.conformanceSHA, &r.passed, &releaseID)
	if err != nil {
		return r, fmt.Errorf("lock revision: %w", err)
	}
	if releaseID != r.releaseID {
		return r, catalogConflict("revision %s@%s changed while publishing; retry", model, rev)
	}
	return r, nil
}

func readCatalogRevision(ctx context.Context, q costQuerier, model, rev string) (CatalogRevision, error) {
	return readCatalogRevisionLocked(ctx, q, model, rev, "")
}

// readCatalogRevisionLocked reads a revision, taking lock ("FOR SHARE", "FOR UPDATE" or "").
func readCatalogRevisionLocked(ctx context.Context, q costQuerier, model, rev, lock string) (CatalogRevision, error) {
	var r CatalogRevision
	var replacement *string
	err := q.QueryRow(ctx, `
SELECT model_id, to_char(revision_id,'YYYY-MM-DD'), release_id, app, serving_tier, licence_class, state,
       published_at, retires_at, to_char(replacement,'YYYY-MM-DD')
FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date `+lock, model, rev).Scan(
		&r.Model, &r.Revision, &r.ReleaseID, &r.App, &r.ServingTier, &r.LicenceClass, &r.State,
		&r.PublishedAt, &r.RetiresAt, &replacement)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, fmt.Errorf("read revision: %w", err)
	}
	if replacement != nil {
		r.Replacement = *replacement
	}
	return r, nil
}

// PublishCatalogRevision moves a candidate to serving. It needs a passing conformance report,
// an app of the catalog org, and a price unless the model is playground and benchmarks only.
func (s *Store) PublishCatalogRevision(ctx context.Context, actor, model, rev string) (CatalogRevision, error) {
	if err := parseRevisionID(rev); err != nil {
		return CatalogRevision{}, err
	}
	var out CatalogRevision
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		owner, err := catalogOwnerOrg(ctx, tx)
		if err != nil {
			return err
		}
		r, err := lockCatalogRevision(ctx, tx, model, rev)
		if err != nil {
			return err
		}
		var releaseState, releaseClass, protocol string
		var adapter *string
		var appOwned, priced bool
		// The gateway admits only organization apps (ADR-064): the catalog app must be one of
		// the catalog org, and its active revision must declare the realtime adapter this
		// revision's conformance run verified.
		err = tx.QueryRow(ctx, `
SELECT l.state, l.licence_class,
       EXISTS (SELECT 1 FROM app_registry a JOIN app_org_revision_state s ON s.org_id=a.tenant_id AND s.app=a.app
               WHERE a.app=$3 AND a.tenant_id=$4 AND a.state='active'),
       (SELECT o.spec->'session'->>'realtime_adapter' FROM app_org_revision_state s
        JOIN app_org_revisions o ON o.org_id=s.org_id AND o.app=s.app AND o.revision_id=s.active_revision_id
        WHERE s.org_id=$4 AND s.app=$3),
       (SELECT protocol_version FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date),
       EXISTS (SELECT 1 FROM catalog_prices p JOIN catalog_revisions v USING (model_id, revision_id)
               WHERE p.model_id=$1 AND p.revision_id=$2::date AND p.effective_from <= clock_timestamp()
                 AND p.benchmark_ref=v.benchmark_sha256 AND p.gpu_type=v.gpu_type
                 AND p.gpus_per_replica=v.gpus_per_replica AND p.sessions_per_replica=v.sessions_per_replica)
FROM catalog_releases l WHERE l.release_id=$5`, model, rev, r.app, owner, r.releaseID).Scan(
			&releaseState, &releaseClass, &appOwned, &adapter, &protocol, &priced)
		if err != nil {
			return fmt.Errorf("publish revision: %w", err)
		}
		switch {
		case r.state != "candidate":
			return catalogConflict("revision %s@%s is %s, not a candidate", model, rev, r.state)
		case releaseState == "rejected":
			return catalogConflict("release %s was rejected", r.releaseID)
		case r.class != releaseClass:
			return catalogConflict("the release's licence class changed; register the revision again")
		case !r.passed || r.conformanceSHA == "":
			return catalogConflict("publishing needs a passing conformance report")
		case !appOwned:
			return catalogConflict("app %s must be deployed as an organization app of the catalog org first", r.app)
		case adapter == nil || *adapter != protocol:
			return catalogConflict("app %s must declare session.realtime_adapter %q, the protocol its conformance run verified", r.app, protocol)
		// needs_agreement too: a recorded agreement opens it to the API without a new publish.
		case !priced && (modelapi.APIOpen(r.class, true)) && !r.playgroundOnly && !r.testMode:
			return catalogConflict("publishing an API model needs a price in effect, computed from this revision's benchmark; add one or keep it playground-only")
		}
		app, tier, releaseID := r.app, r.tier, r.releaseID
		if _, err := tx.Exec(ctx, `
UPDATE catalog_revisions SET state='serving', published_at=clock_timestamp() WHERE model_id=$1 AND revision_id=$2::date`,
			model, rev); err != nil {
			return fmt.Errorf("publish revision: %w", err)
		}
		if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET state='published', updated_at=clock_timestamp() WHERE release_id=$1 AND state <> 'published'`,
			releaseID); err != nil {
			return fmt.Errorf("publish revision: %w", err)
		}
		if tier == modelapi.TierPreview {
			// The 30-day cost review starts with the model's first serving preview.
			if _, err := tx.Exec(ctx, `
UPDATE catalog_models SET cost_review_due=clock_timestamp() + interval '30 days'
WHERE model_id=$1 AND cost_review_due IS NULL`, model); err != nil {
				return fmt.Errorf("publish revision: %w", err)
			}
		}
		if err := refreshCatalogModel(ctx, tx, model); err != nil {
			return err
		}
		if out, err = readCatalogRevision(ctx, tx, model, rev); err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.revision.publish", model+"@"+rev, map[string]any{"app": app})
	})
	return out, err
}

// MoveCatalogAlias points the bare owner/name at a serving revision with green conformance and
// records the move in catalog_alias_history.
func (s *Store) MoveCatalogAlias(ctx context.Context, actor, model, rev, reason string) error {
	if err := parseRevisionID(rev); err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		return catalogInvalid("an alias move needs a reason")
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		var from *string
		if err := tx.QueryRow(ctx, `SELECT to_char(alias_revision,'YYYY-MM-DD') FROM catalog_models WHERE model_id=$1 FOR UPDATE`,
			model).Scan(&from); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("move alias: %w", err)
		}
		// Model, then revision: the one lock order every catalog write uses.
		r, err := readCatalogRevisionLocked(ctx, tx, model, rev, "FOR SHARE")
		if err != nil {
			return err
		}
		if r.State != "serving" {
			return catalogConflict("the alias may only point at a serving revision; %s is %s", rev, r.State)
		}
		if from != nil && *from == rev {
			return catalogConflict("the alias already points at %s", rev)
		}
		if _, err := tx.Exec(ctx, `UPDATE catalog_models SET alias_revision=$2::date WHERE model_id=$1`, model, rev); err != nil {
			return fmt.Errorf("move alias: %w", err)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO catalog_alias_history (model_id, from_revision, to_revision, moved_by, reason)
VALUES ($1,$2::date,$3::date,$4,$5)`, model, from, rev, actor, strings.TrimSpace(reason)); err != nil {
			return fmt.Errorf("move alias: %w", err)
		}
		if err := refreshCatalogModel(ctx, tx, model); err != nil {
			return err
		}
		if r.ServingTier == modelapi.TierTuned {
			if err := reopenAfterReview(ctx, tx, model, "tuned"); err != nil {
				return err
			}
		}
		return auditCatalog(ctx, tx, actor, "catalog.alias.move", model, map[string]any{"from": from, "to": rev, "reason": reason})
	})
}

// DeprecateCatalogRevision announces a serving revision's retirement at least 90 days ahead,
// optionally naming a serving replacement. The alias's own revision cannot be deprecated.
func (s *Store) DeprecateCatalogRevision(ctx context.Context, actor, model, rev string, retiresAt time.Time, replacement string) error {
	if err := parseRevisionID(rev); err != nil {
		return err
	}
	if replacement != "" {
		if err := parseRevisionID(replacement); err != nil {
			return err
		}
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		now, err := catalogNow(ctx, tx)
		if err != nil {
			return err
		}
		if retiresAt.Before(now.Add(CatalogRetireNotice)) {
			return catalogInvalid("retires_at must be at least 90 days ahead")
		}
		var isAlias bool
		err = tx.QueryRow(ctx, `SELECT alias_revision IS NOT DISTINCT FROM $2::date FROM catalog_models WHERE model_id=$1 FOR UPDATE`,
			model, rev).Scan(&isAlias)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("deprecate revision: %w", err)
		}
		cur, err := readCatalogRevisionLocked(ctx, tx, model, rev, "FOR UPDATE")
		if err != nil {
			return err
		}
		state := cur.State
		if state != "serving" {
			return catalogConflict("only a serving revision can be deprecated; %s is %s", rev, state)
		}
		if isAlias {
			return catalogConflict("move the alias off %s before deprecating it", rev)
		}
		if replacement != "" {
			repl, err := readCatalogRevision(ctx, tx, model, replacement)
			if err != nil {
				return err
			}
			if repl.State != "serving" || replacement == rev {
				return catalogConflict("the replacement must be another serving revision")
			}
		}
		var repl *string
		if replacement != "" {
			repl = &replacement
		}
		if _, err := tx.Exec(ctx, `
UPDATE catalog_revisions SET state='deprecated', deprecated_at=clock_timestamp(), retires_at=$3, replacement=$4::date
WHERE model_id=$1 AND revision_id=$2::date`, model, rev, retiresAt, repl); err != nil {
			return fmt.Errorf("deprecate revision: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.revision.deprecate", model+"@"+rev,
			map[string]any{"retires_at": retiresAt, "replacement": replacement})
	})
}

// WithdrawCatalogModel announces a preview model's withdrawal at least 30 days ahead.
func (s *Store) WithdrawCatalogModel(ctx context.Context, actor, model string, at time.Time, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return catalogInvalid("a withdrawal needs a reason")
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		now, err := catalogNow(ctx, tx)
		if err != nil {
			return err
		}
		if at.Before(now.Add(CatalogWithdrawNotice)) {
			return catalogInvalid("withdraws_at must be at least 30 days ahead")
		}
		var tier *string
		var legacy bool
		err = tx.QueryRow(ctx, `SELECT serving_tier, legacy IS NOT NULL FROM catalog_models WHERE model_id=$1 FOR UPDATE`,
			model).Scan(&tier, &legacy)
		if errors.Is(err, pgx.ErrNoRows) || legacy {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("withdraw model: %w", err)
		}
		if tier == nil || *tier != modelapi.TierPreview {
			return catalogConflict("only a preview can be withdrawn this way; deprecate a tuned model's revisions")
		}
		if _, err := tx.Exec(ctx, `UPDATE catalog_models SET withdraws_at=$2, updated_at=clock_timestamp() WHERE model_id=$1`,
			model, at); err != nil {
			return fmt.Errorf("withdraw model: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.model.withdraw", model, map[string]any{"withdraws_at": at, "reason": reason})
	})
}

// RetireDueCatalogRevisions moves deprecated revisions past their retirement date to retired.
func (s *Store) RetireDueCatalogRevisions(ctx context.Context) (int, error) {
	var n int
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		// Models first, in key order, so concurrent sweeps and operator writes never deadlock.
		if _, err := tx.Exec(ctx, `
SELECT 1 FROM catalog_models WHERE model_id IN (
  SELECT model_id FROM catalog_revisions WHERE state='deprecated' AND retires_at <= clock_timestamp())
ORDER BY model_id FOR UPDATE`); err != nil {
			return fmt.Errorf("retire revisions: %w", err)
		}
		rows, err := tx.Query(ctx, `
UPDATE catalog_revisions r SET state='retired'
WHERE r.state='deprecated' AND r.retires_at <= clock_timestamp()
  AND NOT EXISTS (SELECT 1 FROM catalog_models m WHERE m.model_id=r.model_id AND m.alias_revision=r.revision_id)
RETURNING r.model_id, to_char(r.revision_id,'YYYY-MM-DD')`)
		if err != nil {
			return fmt.Errorf("retire revisions: %w", err)
		}
		type key struct{ model, rev string }
		retired, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (key, error) {
			var k key
			return k, r.Scan(&k.model, &k.rev)
		})
		if err != nil {
			return fmt.Errorf("retire revisions: %w", err)
		}
		for _, k := range retired {
			if err := refreshCatalogModel(ctx, tx, k.model); err != nil {
				return err
			}
			if err := auditCatalog(ctx, tx, CatalogOperator, "catalog.revision.retire", k.model+"@"+k.rev, map[string]any{}); err != nil {
				return err
			}
		}
		n = len(retired)
		return nil
	})
	return n, err
}

// maxCatalogSamples bounds a revision's recorded sample conversations.
const maxCatalogSamples = 20

// samplesJSON validates recorded samples: https URLs with a label, at most 20.
func samplesJSON(samples []modelapi.Sample) ([]byte, error) {
	if samples == nil {
		samples = []modelapi.Sample{}
	}
	if len(samples) > maxCatalogSamples {
		return nil, catalogInvalid("at most %d samples", maxCatalogSamples)
	}
	for _, sm := range samples {
		u, err := url.Parse(sm.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || len(sm.URL) > 500 {
			return nil, catalogInvalid("sample url %q must be an https URL", sm.URL)
		}
		if label := strings.TrimSpace(sm.Label); label == "" || len(label) > 100 || sm.DurationS < 0 {
			return nil, catalogInvalid("sample %q needs a label of at most 100 characters", sm.URL)
		}
		if sm.MedianFirstAudioMS < 0 || sm.MedianFirstAudioMS > 60_000 {
			return nil, catalogInvalid("sample %q median_first_audio_ms must be 0 to 60000", sm.URL)
		}
		if sm.TranscriptURL != "" {
			if t, err := url.Parse(sm.TranscriptURL); err != nil || t.Scheme != "https" || t.Host == "" || len(sm.TranscriptURL) > 500 {
				return nil, catalogInvalid("sample transcript_url %q must be an https URL", sm.TranscriptURL)
			}
		}
	}
	b, err := json.Marshal(samples)
	if err != nil {
		return nil, fmt.Errorf("samples: %w", err)
	}
	return b, nil
}

// SetCatalogRevisionSamples replaces a revision's recorded sample conversations. Samples are
// recorded during qualification (R6, R7), so they may change after publication.
func (s *Store) SetCatalogRevisionSamples(ctx context.Context, actor, model, rev string, samples []modelapi.Sample) error {
	if err := validCatalogModel(model); err != nil {
		return err
	}
	if err := parseRevisionID(rev); err != nil {
		return err
	}
	b, err := samplesJSON(samples)
	if err != nil {
		return err
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		// Model, then revision: the catalog's one lock order.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM catalog_models WHERE model_id=$1 FOR UPDATE`, model); err != nil {
			return fmt.Errorf("set samples: %w", err)
		}
		tag, err := tx.Exec(ctx, `UPDATE catalog_revisions SET samples=$3 WHERE model_id=$1 AND revision_id=$2::date AND state <> 'retired'`,
			model, rev, b)
		if err != nil {
			return fmt.Errorf("set samples: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return auditCatalog(ctx, tx, actor, "catalog.revision.samples", model+"@"+rev, map[string]any{"samples": len(samples)})
	})
}
