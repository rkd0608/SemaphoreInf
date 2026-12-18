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

// Catalog sessions' limits (ADR-151 §8.1).
const (
	CatalogMaxSessionSeconds  = 3600
	CatalogIdleTimeoutSeconds = 120
)

// Resolution refusals (ADR-151 §7.1). ErrNotFound is model_not_found.
var (
	ErrCatalogNotLicensed    = errors.New("appdir: " + modelapi.ErrCodeNotLicensed)
	ErrCatalogPlaygroundOnly = errors.New("appdir: " + modelapi.ErrCodePlaygroundOnly)
	ErrCatalogNotRealtime    = errors.New("appdir: model_not_realtime")
)

// CatalogRetiredError is a pinned revision past its retirement; it names the replacement.
type CatalogRetiredError struct {
	Ref, Replacement string
}

func (e *CatalogRetiredError) Error() string {
	if e.Replacement == "" {
		return fmt.Sprintf("%s is retired", e.Ref)
	}
	return fmt.Sprintf("%s is retired; use %s", e.Ref, e.Replacement)
}

// CatalogResolution is a model reference resolved for one caller.
type CatalogResolution struct {
	ResolvedModel      string // owner/name@YYYY-MM-DD, or the app name
	Revision           string
	OwnerOrg           string
	App                string
	LicenceClass       string // "" for app refs
	ServingTier        string
	PriceID            string
	MicrosPerMinute    int64 // 0: not metered
	MaxSessionSeconds  int
	IdleTimeoutSeconds int
	AdapterVersion     string
	Capabilities       json.RawMessage
	StartOnRequest     bool
	TestMode           bool // a CPU fake: free, opened by test keys (Plan 39 §9a)
}

// sessionSpec is the part of an app spec resolution reads (ADR-151 §9.4).
type sessionSpec struct {
	Session struct {
		RealtimeAdapter string `json:"realtime_adapter"`
		IdleTimeoutS    int    `json:"idle_timeout_s"`
		MaxDurationS    int    `json:"max_duration_s"`
	} `json:"session"`
}

// ResolveCatalogModel resolves owner/name[@YYYY-MM-DD] for a caller. playground is true only
// for console-minted playground grants. It never writes.
func (s *Store) ResolveCatalogModel(ctx context.Context, ref modelapi.CatalogRef, playground bool) (CatalogResolution, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	owner, err := catalogOwnerOrg(ctx, s.pool)
	if errors.Is(err, ErrCatalogNotConfigured) {
		return CatalogResolution{}, ErrNotFound
	}
	if err != nil {
		return CatalogResolution{}, err
	}
	now, err := catalogNow(ctx, s.pool)
	if err != nil {
		return CatalogResolution{}, err
	}
	var status string
	var alias, modelClass, period *string
	var withdraws *time.Time
	var playgroundAllowed, playgroundOnly, testMode bool
	err = s.pool.QueryRow(ctx, `
SELECT status, to_char(alias_revision,'YYYY-MM-DD'), licence_class, playground_allowed, playground_only,
       withdraws_at, start_on_request_period, test_mode
FROM catalog_models WHERE model_id=$1 AND legacy IS NULL`, ref.Model).Scan(
		&status, &alias, &modelClass, &playgroundAllowed, &playgroundOnly, &withdraws, &period, &testMode)
	if errors.Is(err, pgx.ErrNoRows) {
		return CatalogResolution{}, ErrNotFound
	}
	if err != nil {
		return CatalogResolution{}, fmt.Errorf("resolve %s: %w", ref, err)
	}
	if status != "live" || (withdraws != nil && !now.Before(*withdraws)) {
		return CatalogResolution{}, ErrNotFound
	}
	rev := ref.Revision
	if rev == "" {
		if alias == nil {
			return CatalogResolution{}, ErrNotFound
		}
		rev = *alias
	}
	var r struct {
		state, app, tier, class, protocol string
		caps                              json.RawMessage
		retires                           *time.Time
		replacement                       *string
		spec                              []byte
		appOwner                          *string
		open, modelOpen                   bool
	}
	err = s.pool.QueryRow(ctx, `
SELECT r.state, r.app, r.serving_tier, r.licence_class, r.protocol_version, r.capabilities, r.retires_at,
       to_char(r.replacement,'YYYY-MM-DD'), a.spec, a.tenant_id,
       catalog_licence_api_open(r.release_id, r.licence_class),
       NOT EXISTS (SELECT 1 FROM catalog_revisions v WHERE v.model_id=r.model_id AND v.state IN ('serving','deprecated')
                   AND NOT catalog_licence_api_open(v.release_id, v.licence_class))
FROM catalog_revisions r LEFT JOIN app_registry a ON a.app=r.app AND a.state='active'
WHERE r.model_id=$1 AND r.revision_id=$2::date`, ref.Model, rev).Scan(
		&r.state, &r.app, &r.tier, &r.class, &r.protocol, &r.caps, &r.retires, &r.replacement, &r.spec, &r.appOwner, &r.open, &r.modelOpen)
	if errors.Is(err, pgx.ErrNoRows) {
		return CatalogResolution{}, ErrNotFound
	}
	if err != nil {
		return CatalogResolution{}, fmt.Errorf("resolve %s: %w", ref, err)
	}
	if r.state == "candidate" {
		return CatalogResolution{}, ErrNotFound
	}
	if r.state == "retired" || (r.retires != nil && !now.Before(*r.retires)) {
		retired := &CatalogRetiredError{Ref: ref.Model + "@" + rev}
		if r.replacement != nil {
			retired.Replacement = ref.Model + "@" + *r.replacement
		}
		return CatalogResolution{}, retired
	}
	// The bare alias is gated by the strictest class of the model's serving revisions: it opens
	// to the API only when every one of them does (an agreement opens needs_agreement).
	class, open := r.class, r.open
	if ref.Revision == "" && modelClass != nil {
		class, open = modelapi.Strictest(class, *modelClass), open && r.modelOpen
	}
	if modelapi.LicenceRefusal(open, playgroundAllowed, playground) != "" {
		return CatalogResolution{}, ErrCatalogNotLicensed
	}
	if playgroundOnly && !playground {
		return CatalogResolution{}, ErrCatalogPlaygroundOnly
	}
	price, err := catalogPriceAt(ctx, s.pool, ref.Model, rev, now)
	if err != nil {
		return CatalogResolution{}, err
	}
	// A test model is free; anything else unpriced is open to the playground only.
	if price == nil && !playground && !testMode {
		return CatalogResolution{}, ErrCatalogPlaygroundOnly
	}
	// A catalog app missing or outside the catalog org is a misconfiguration, never served.
	if r.appOwner == nil || *r.appOwner != owner {
		return CatalogResolution{}, fmt.Errorf("resolve %s: app %s is not deployed in the catalog org", ref, r.app)
	}
	out := CatalogResolution{
		ResolvedModel: ref.Model + "@" + rev, Revision: rev, OwnerOrg: owner, App: r.app, LicenceClass: class,
		ServingTier: r.tier, MaxSessionSeconds: CatalogMaxSessionSeconds, IdleTimeoutSeconds: CatalogIdleTimeoutSeconds,
		Capabilities:   r.caps,
		StartOnRequest: period != nil && *period == now.UTC().Format("2006-01"), TestMode: testMode,
	}
	// Publishing checked the adapter; an app redeployed without one is a misconfiguration,
	// never served.
	var spec sessionSpec
	if err := json.Unmarshal(r.spec, &spec); err != nil || spec.Session.RealtimeAdapter == "" {
		return CatalogResolution{}, fmt.Errorf("resolve %s: app %s does not declare session.realtime_adapter", ref, r.app)
	}
	out.AdapterVersion = spec.Session.RealtimeAdapter
	if price != nil {
		out.PriceID, out.MicrosPerMinute = price.ID, price.MicrosPerMinute
	}
	return out, nil
}

// ResolveOrgApp resolves a bare app name for the caller's org (ADR-151 §3 rule 2): unknown,
// deleted and other orgs' apps are all ErrNotFound, so app names never leak.
func (s *Store) ResolveOrgApp(ctx context.Context, org, app string) (CatalogResolution, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT spec FROM app_registry WHERE app=$1 AND tenant_id=$2 AND state='active'`,
		app, org).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || org == "" {
		return CatalogResolution{}, ErrNotFound
	}
	if err != nil {
		return CatalogResolution{}, fmt.Errorf("resolve app %s: %w", app, err)
	}
	var spec sessionSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return CatalogResolution{}, fmt.Errorf("resolve app %s: %w", app, err)
	}
	if spec.Session.RealtimeAdapter == "" {
		return CatalogResolution{}, ErrCatalogNotRealtime
	}
	return CatalogResolution{
		ResolvedModel: app, OwnerOrg: org, App: app, AdapterVersion: spec.Session.RealtimeAdapter,
		MaxSessionSeconds: spec.Session.MaxDurationS, IdleTimeoutSeconds: spec.Session.IdleTimeoutS,
	}, nil
}
