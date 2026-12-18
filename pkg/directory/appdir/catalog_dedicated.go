package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Dedicated copies of catalog revisions (Plan 39 R5b, ADR-152 §5 "Deploy dedicated"): a
// customer org gets a private organization app running a catalog revision's pinned image and
// full spec (session.realtime_adapter included), deployed through the normal org-app path and
// billed for GPU time like any other app. Migration 0120 records where each copy came from.

// MaxCatalogCopyReplicas bounds a copy's fixed replica count (0120's CHECK).
const MaxCatalogCopyReplicas = 8

// Copy refusals. The licence ones follow ADR-152 §5: commercial and commercial_conditions copy;
// needs_agreement copies once its agreement is recorded; non_commercial and needs_review never.
var (
	ErrCatalogCopyAgreementRequired = errors.New("appdir: licence_agreement_required")
	ErrCatalogCopyNonCommercial     = errors.New("appdir: licence_non_commercial")
	ErrCatalogCopyUnderReview       = errors.New("appdir: licence_under_review")
	// ErrCatalogCopyNameTaken: the name holds an app that is not a copy of this revision.
	ErrCatalogCopyNameTaken = errors.New("appdir: catalog_copy_name_taken")
	// ErrCatalogCopyPayingOnly: dedicated deploys are for paying organizations (Plan 39 §9a).
	ErrCatalogCopyPayingOnly = errors.New("appdir: paid_account_required")
	// ErrCatalogCopyUnsupported: the catalog app needs org-scoped secrets or artifacts, which
	// cannot be copied into another organization.
	ErrCatalogCopyUnsupported = errors.New("appdir: catalog_copy_unsupported")
)

// CatalogCopyInput is one apps:from-catalog request.
type CatalogCopyInput struct {
	Ref      string `json:"ref"`      // owner/name or owner/name@YYYY-MM-DD
	App      string `json:"app_name"` // the customer's app name
	Replicas int    `json:"replicas"` // fixed replica count, 1..MaxCatalogCopyReplicas
}

// CatalogCopy is a dedicated copy as the API returns it.
type CatalogCopy struct {
	App          string                      `json:"app"`
	AppID        string                      `json:"app_id"`
	State        string                      `json:"state"`
	Model        string                      `json:"model"`    // owner/name
	Revision     string                      `json:"revision"` // YYYY-MM-DD
	LicenceClass string                      `json:"licence_class"`
	Conditions   *modelapi.LicenceConditions `json:"licence_conditions,omitempty"`
	Replicas     int                         `json:"replicas"`
	CreatedAt    time.Time                   `json:"created_at"`
	Created      bool                        `json:"created"` // false: an identical earlier copy
	Spec         *AppSpecSummary             `json:"spec_summary,omitempty"`
	Image        *appspec.ResolvedImage      `json:"resolved_image,omitempty"`
}

// catalogCopySource is the catalog revision and the catalog app revision a copy is made from.
type catalogCopySource struct {
	model, revision, release, class, app string
	open                                 bool
	orgRevision                          string
	spec                                 json.RawMessage
	secrets                              []string
	image                                *appspec.ResolvedImage
	imageCUDA                            string
}

// DeployCatalogCopy copies a catalog revision into org as app in.App. A repeat call with the
// same name and revision is a no-op that returns the existing copy.
func (s *Store) DeployCatalogCopy(ctx context.Context, token, org string, in CatalogCopyInput) (CatalogCopy, error) {
	ref, err := modelapi.ParseCatalogRef(in.Ref)
	if err != nil {
		return CatalogCopy{}, errors.Join(ErrInvalid, errors.New("ref must be owner/name or owner/name@YYYY-MM-DD"))
	}
	if !appspec.ValidName(in.App) {
		return CatalogCopy{}, errors.Join(ErrInvalid, errors.New("app_name must be a lower-case app name"))
	}
	if in.Replicas < 1 || in.Replicas > MaxCatalogCopyReplicas {
		return CatalogCopy{}, errors.Join(ErrInvalid, fmt.Errorf("replicas must be 1 to %d", MaxCatalogCopyReplicas))
	}
	var out CatalogCopy
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		// One copy at a time per name, so a retried request finds the first one's row.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('catalog-copy:'||$1||'/'||$2, 0))`, org, in.App); err != nil {
			return err
		}
		// The existing copy is read before the catalog, so a retry still succeeds after the alias
		// has moved on or the revision has retired: a bare ref matches the copy of any revision.
		existing, found, err := readCatalogCopy(ctx, tx, org, in.App)
		if err != nil {
			return err
		}
		if found {
			if existing.Model != ref.Model || (ref.Revision != "" && existing.Revision != ref.Revision) {
				return ErrCatalogCopyNameTaken
			}
			out = existing
			return nil
		}
		src, err := readCatalogCopySource(ctx, tx, ref)
		if err != nil {
			return err
		}
		if _, err := readOrgApp(ctx, tx, org, in.App); err == nil {
			return ErrCatalogCopyNameTaken
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := catalogCopyLicenceGate(src.class, src.open); err != nil {
			return err
		}
		if err := requirePayingOrg(ctx, tx, org); err != nil {
			return err
		}
		out, err = deployCatalogCopyTx(ctx, tx, actor, org, in, src)
		return err
	})
	if err != nil {
		return CatalogCopy{}, err
	}
	return out, nil
}

func catalogCopyLicenceGate(class string, open bool) error {
	switch {
	case class == modelapi.LicenceNonCommercial:
		return ErrCatalogCopyNonCommercial
	case class == modelapi.LicenceNeedsReview:
		return ErrCatalogCopyUnderReview
	case class == modelapi.LicenceNeedsAgreement && !open:
		return ErrCatalogCopyAgreementRequired
	case !open:
		// A class whose release no longer agrees with the revision (a stricter decision upstream).
		return ErrCatalogCopyUnderReview
	}
	return nil
}

func requirePayingOrg(ctx context.Context, tx pgx.Tx, org string) error {
	p, err := readCreditPolicy(ctx, tx, org)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && p.regime != RegimePaying) {
		return ErrCatalogCopyPayingOnly
	}
	return err
}

// readCatalogCopySource resolves ref to a live model's serving or deprecated revision and its
// catalog app's active organization revision. Unknown, candidate, retired and withdrawn are
// all ErrNotFound, as on the public reads.
func readCatalogCopySource(ctx context.Context, tx pgx.Tx, ref modelapi.CatalogRef) (catalogCopySource, error) {
	owner, err := catalogOwnerOrg(ctx, tx)
	if errors.Is(err, ErrCatalogNotConfigured) {
		return catalogCopySource{}, ErrNotFound
	}
	if err != nil {
		return catalogCopySource{}, err
	}
	src := catalogCopySource{model: ref.Model}
	err = tx.QueryRow(ctx, `
SELECT to_char(r.revision_id,'YYYY-MM-DD'), r.release_id, r.licence_class, r.app,
       catalog_licence_api_open(r.release_id, r.licence_class)
FROM catalog_models m JOIN catalog_revisions r ON r.model_id=m.model_id
WHERE m.model_id=$1 AND m.legacy IS NULL AND m.status='live'
  AND (m.withdraws_at IS NULL OR m.withdraws_at > clock_timestamp())
  AND r.revision_id = COALESCE($2::date, m.alias_revision)
  AND r.state IN ('serving','deprecated')
  AND (r.retires_at IS NULL OR r.retires_at > clock_timestamp())`,
		ref.Model, nullIfEmpty(ref.Revision)).Scan(&src.revision, &src.release, &src.class, &src.app, &src.open)
	if errors.Is(err, pgx.ErrNoRows) {
		return src, ErrNotFound
	}
	if err != nil {
		return src, fmt.Errorf("catalog copy source %s: %w", ref, err)
	}
	var cuda *string
	err = tx.QueryRow(ctx, `
SELECT v.revision_id, v.spec, v.secret_versions, v.resolved_image, v.image_cuda
FROM app_registry g
JOIN app_org_revision_state st ON st.org_id=g.tenant_id AND st.app=g.app
JOIN app_org_revisions v ON v.revision_id=st.active_revision_id
WHERE g.tenant_id=$1 AND g.app=$2 AND g.state='active'`, owner, src.app).
		Scan(&src.orgRevision, &src.spec, &src.secrets, &src.image, &cuda)
	if errors.Is(err, pgx.ErrNoRows) {
		// Published revisions always have their app; a missing one is a misconfiguration.
		return src, fmt.Errorf("catalog copy source %s: app %s is not deployed in the catalog org", ref, src.app)
	}
	if err != nil {
		return src, fmt.Errorf("catalog copy source %s: %w", ref, err)
	}
	if cuda != nil {
		src.imageCUDA = *cuda
	}
	return src, nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// copySpec is the catalog app's spec under the customer's name with a fixed replica count.
// Every other field, session.realtime_adapter and the pinned image included, is kept.
func copySpec(src json.RawMessage, app string, replicas int) (json.RawMessage, string, error) {
	var spec map[string]any
	if err := json.Unmarshal(src, &spec); err != nil {
		return nil, "", fmt.Errorf("catalog copy spec: %w", err)
	}
	if _, ok := spec["artifacts"]; ok {
		return nil, "", errors.Join(ErrCatalogCopyUnsupported, errors.New("the catalog app uses an artifact manifest"))
	}
	scaling, _ := spec["scaling"].(map[string]any)
	if scaling == nil {
		scaling = map[string]any{}
	}
	scaling["min_warm"], scaling["max_replicas"] = replicas, replicas
	spec["scaling"], spec["name"] = scaling, app
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, "", fmt.Errorf("catalog copy spec: %w", err)
	}
	parsed, err := ParseOrgSpec(app, raw)
	if err != nil {
		// The catalog's own spec failing validation is our fault, not the caller's.
		return nil, "", fmt.Errorf("catalog spec for %s does not validate: %w", app, err)
	}
	if parsed.Session.RealtimeAdapter == "" {
		return nil, "", fmt.Errorf("catalog copy spec: the catalog app does not declare session.realtime_adapter")
	}
	digest, err := parsed.Digest()
	if err != nil {
		return nil, "", fmt.Errorf("catalog copy spec: %w", err)
	}
	return raw, digest, nil
}

func deployCatalogCopyTx(ctx context.Context, tx pgx.Tx, actor orgActor, org string, in CatalogCopyInput, src catalogCopySource) (CatalogCopy, error) {
	if len(src.secrets) != 0 {
		return CatalogCopy{}, errors.Join(ErrCatalogCopyUnsupported, errors.New("the catalog app uses organization secrets"))
	}
	spec, digest, err := copySpec(src.spec, in.App, in.Replicas)
	if err != nil {
		return CatalogCopy{}, err
	}
	var conditions *modelapi.LicenceConditions
	if src.class == modelapi.LicenceCommercialConditions {
		if conditions, err = catalogLicenceConditions(ctx, tx, src.model, src.revision, false); err != nil {
			return CatalogCopy{}, err
		}
		if conditions == nil {
			// 0115's trigger keeps commercial_conditions under an approved family.
			return CatalogCopy{}, fmt.Errorf("catalog copy %s@%s: no approved licence family", src.model, src.revision)
		}
	}
	var app OrgApp
	if err := deployOrgAppTx(ctx, tx, actor, org, in.App, spec, digest, []string{}, src.image, src.imageCUDA, &app); err != nil {
		return CatalogCopy{}, err
	}
	var condJSON []byte
	if conditions != nil {
		if condJSON, err = json.Marshal(conditions); err != nil {
			return CatalogCopy{}, err
		}
	}
	var created time.Time
	if err := tx.QueryRow(ctx, `
INSERT INTO app_catalog_copies (org_id, app, app_id, model_id, revision_id, release_id, licence_class, conditions,
  replicas, source_app, source_revision_id, org_revision_id, created_by)
VALUES ($1,$2,$3,$4,$5::date,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING created_at`,
		org, in.App, app.AppID, src.model, src.revision, src.release, src.class, condJSON,
		in.Replicas, src.app, src.orgRevision, app.ActiveRevision, actor.id).Scan(&created); err != nil {
		return CatalogCopy{}, fmt.Errorf("record catalog copy: %w", err)
	}
	if err := auditOrg(ctx, tx, org, actor, "app.from_catalog", in.App+"="+src.model+"@"+src.revision); err != nil {
		return CatalogCopy{}, err
	}
	return CatalogCopy{
		App: in.App, AppID: app.AppID, State: app.State, Model: src.model, Revision: src.revision,
		LicenceClass: src.class, Conditions: conditions, Replicas: in.Replicas, CreatedAt: created, Created: true,
		Spec: app.Spec, Image: app.ResolvedImage,
	}, nil
}

// readCatalogCopy returns the copy row of org's live app named app, if it is one.
func readCatalogCopy(ctx context.Context, tx pgx.Tx, org, app string) (CatalogCopy, bool, error) {
	var c CatalogCopy
	var cond []byte
	err := tx.QueryRow(ctx, `
SELECT c.app, c.app_id, g.state, c.model_id, to_char(c.revision_id,'YYYY-MM-DD'), c.licence_class, c.conditions,
       c.replicas, c.created_at
FROM app_catalog_copies c JOIN app_registry g ON g.tenant_id=c.org_id AND g.app=c.app AND g.app_id=c.app_id
WHERE c.org_id=$1 AND c.app=$2 AND g.state='active'`, org, app).Scan(
		&c.App, &c.AppID, &c.State, &c.Model, &c.Revision, &c.LicenceClass, &cond, &c.Replicas, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("read catalog copy %s: %w", app, err)
	}
	if len(cond) != 0 {
		c.Conditions = new(modelapi.LicenceConditions)
		if err := json.Unmarshal(cond, c.Conditions); err != nil {
			return c, false, fmt.Errorf("read catalog copy %s: %w", app, err)
		}
	}
	return c, true, nil
}
