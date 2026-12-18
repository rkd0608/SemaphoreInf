package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// OrgRealtimeMint is the mint-only scope (ADR-151 §2): it may mint and revoke realtime client
// secrets for any model its org may use, and nothing else. It stands alone, like sessions:mint.
const OrgRealtimeMint = "realtime:mint"

// OrgRealtimeTest is the test-mode scope (Plan 39 §9a): its key, prefixed svc_test_, opens and
// mints test sessions on the catalog test models (Resolution.TestMode) only, never metered. It stands alone too.
const OrgRealtimeTest = "realtime:test"

// Realtime client secret bounds (ADR-151 §4.1).
const (
	RealtimeConnectDefault = 60
	RealtimeConnectMin     = 10
	RealtimeConnectMax     = 600
)

// The issuer join for grant redemption (migration 0108): a /v1/realtime admission ($n true)
// redeems only realtime client secrets, by either issuer; every other admission only ordinary
// grants, by their app-bound issuer, exactly as before. Revoked grants never redeem.
const (
	grantIssuerJoinSQL5 = `k.key_id=CASE WHEN $5::boolean THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
  AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=$5::boolean`
	grantIssuerKey4 = `CASE WHEN $4::boolean THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
  AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=$4::boolean`
)

func grantIssuerJoin(n int) string {
	return fmt.Sprintf(`k.key_id=CASE WHEN $%[1]d::boolean THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
  AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=$%[1]d::boolean`, n)
}

// RealtimeMinter is a key that may mint realtime client secrets.
type RealtimeMinter struct {
	Org, KeyID string
	// App is set for an app-bound sessions:mint key, which mints only for its own app.
	App string
	// Test is set for a realtime:test key, which mints test grants only.
	Test bool
	// permission is the scope the key mints under.
	permission string
}

// RealtimeMinterFor authenticates a minting key: models:invoke, realtime:mint, or an app-bound
// sessions:mint key. Anything else is ErrUnauthorized (unknown, expired or revoked) or
// ErrForbidden (a key without a minting scope).
func (s *Store) RealtimeMinterFor(ctx context.Context, token string) (RealtimeMinter, error) {
	actor, err := lookupOrgActor(ctx, s.pool, token)
	if err != nil {
		return RealtimeMinter{}, err
	}
	if actor.kind != "service_key" {
		return RealtimeMinter{}, ErrUnauthorized
	}
	minter := RealtimeMinter{Org: actor.org, KeyID: actor.id}
	switch {
	case slices.Contains(actor.scopes, OrgInvokeModels) && actor.app == "":
		minter.permission = OrgInvokeModels
	case slices.Contains(actor.scopes, OrgRealtimeMint) && actor.app == "":
		minter.permission = OrgRealtimeMint
	case slices.Contains(actor.scopes, OrgRealtimeTest) && actor.app == "":
		minter.permission, minter.Test = OrgRealtimeTest, true
	case slices.Contains(actor.scopes, OrgMintSessions):
		// A sessions:mint key is bound to one app through its issuer row.
		err := s.pool.QueryRow(ctx, `SELECT app FROM app_org_session_issuers WHERE key_id=$1 AND org_id=$2`, actor.id, actor.org).Scan(&minter.App)
		if errors.Is(err, pgx.ErrNoRows) {
			return RealtimeMinter{}, ErrForbidden
		}
		if err != nil {
			return RealtimeMinter{}, fmt.Errorf("appdir: realtime minter: %w", err)
		}
		minter.permission = OrgMintSessions
	default:
		return RealtimeMinter{}, ErrForbidden
	}
	return minter, nil
}

// InvokeKeyOrg resolves an organization service key with models:invoke (live) or
// realtime:test (test) to its org: the credentials that open /v1/realtime sessions. Legacy
// tenant keys are never accepted.
func (s *Store) InvokeKeyOrg(ctx context.Context, token string) (org string, test bool, err error) {
	actor, err := lookupOrgActor(ctx, s.pool, token)
	if err != nil {
		return "", false, err
	}
	if actor.kind != "service_key" || actor.app != "" {
		return "", false, ErrForbidden
	}
	switch {
	case slices.Contains(actor.scopes, OrgInvokeModels):
	case slices.Contains(actor.scopes, OrgRealtimeTest):
		test = true
	default:
		return "", false, ErrForbidden
	}
	var archiving bool
	err = s.pool.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1", actor.org).Scan(&archiving)
	if errors.Is(err, pgx.ErrNoRows) || archiving {
		return "", false, ErrForbidden
	}
	if err != nil {
		return "", false, fmt.Errorf("appdir: realtime key org: %w", err)
	}
	return actor.org, test, nil
}

// RealtimeGrantRequest is one validated client_secrets request, resolved at mint.
type RealtimeGrantRequest struct {
	// OwnerOrgID and App are the serving app; ModelRef as given; Revision the resolved catalog
	// revision, "" for app refs.
	OwnerOrgID, App, ModelRef, Revision string
	Purpose                             realtime.Purpose
	ConnectSeconds, MaxSessionSeconds   int
	// MaxSpendMicros is 0 for none.
	MaxSpendMicros int64
	EndUserID      string
	Preset         json.RawMessage
	Locked         []string
	// PlaygroundUserID is the console user of a playground grant (Purpose playground).
	PlaygroundUserID string
	// Test marks a test grant; Simulate its simulated outcome (test grants only).
	Test     bool
	Simulate json.RawMessage
}

func (r RealtimeGrantRequest) valid() bool {
	purpose := (r.Purpose == realtime.PurposeAPI && r.PlaygroundUserID == "") ||
		(r.Purpose == realtime.PurposePlayground && r.PlaygroundUserID != "" && !r.Test)
	simulate := len(r.Simulate) == 0 || (r.Test && json.Valid(r.Simulate) && len(r.Simulate) <= realtime.MaxSimulateBytes)
	return r.OwnerOrgID != "" && r.App != "" && r.ModelRef != "" && len(r.ModelRef) <= realtime.MaxRefLength &&
		purpose && simulate &&
		r.ConnectSeconds >= RealtimeConnectMin && r.ConnectSeconds <= RealtimeConnectMax &&
		r.MaxSessionSeconds >= 1 && r.MaxSessionSeconds <= 86400 && r.MaxSpendMicros >= 0 &&
		len(r.EndUserID) <= 128 && json.Valid(r.Preset) && len(r.Preset) > 1 && r.Preset[0] == '{'
}

// IssueRealtimeGrant mints a realtime client secret with the minting key, for the app the
// reference resolved to. The grant may open one session, within its connect window and never
// past the key's own expiry; nothing is charged or held at mint. A test key mints only test
// grants, and only a test grant carries a simulated outcome.
func (s *Store) IssueRealtimeGrant(ctx context.Context, token string, req RealtimeGrantRequest) (SessionGrant, error) {
	if !req.valid() || req.Purpose != realtime.PurposeAPI {
		return SessionGrant{}, ErrOrgConflict
	}
	minter, err := s.RealtimeMinterFor(ctx, token)
	if err != nil {
		return SessionGrant{}, err
	}
	if req.Test != minter.Test {
		return SessionGrant{}, ErrForbidden
	}
	if minter.App != "" && (req.App != minter.App || req.OwnerOrgID != minter.Org || req.Revision != "") {
		return SessionGrant{}, ErrNotFound
	}
	var grant SessionGrant
	err = s.orgTx(ctx, token, minter.Org, minter.permission, false, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "service_key" || actor.id != minter.KeyID {
			return ErrForbidden
		}
		grant, err = insertRealtimeGrant(ctx, tx, actor.id, actor.org, minter.App != "", req)
		return err
	})
	if err != nil {
		return SessionGrant{}, err
	}
	return grant, nil
}

// insertRealtimeGrant stores a client secret issued by key (an app-bound issuer when
// appBound) for payer, open to connect until the connect window or the key's expiry.
func insertRealtimeGrant(ctx context.Context, tx pgx.Tx, key, payer string, appBound bool, req RealtimeGrantRequest) (SessionGrant, error) {
	locked := req.Locked
	if locked == nil {
		locked = []string{}
	}
	optional := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	var spend *int64
	if req.MaxSpendMicros > 0 {
		spend = &req.MaxSpendMicros
	}
	var simulate []byte
	if len(req.Simulate) > 0 {
		simulate = req.Simulate
	}
	issuer, issuerKey := (*string)(nil), &key
	if appBound {
		issuer, issuerKey = &key, nil
	}
	grant := SessionGrant{Token: newOrgID(appcontrol.SessionGrantPrefix), MaxDuration: req.MaxSessionSeconds}
	err := tx.QueryRow(ctx, `
INSERT INTO app_session_grants (token_hash, issuer_id, issuer_key_id, org_id, app, audience, expires_at, max_duration_s,
    payer_org_id, purpose, model_ref, catalog_revision, max_spend_micros, end_user_id, session_preset, locked,
    playground_user_id, test, simulate)
SELECT $1,$2,$3,r.tenant_id,r.app,'app-websocket',LEAST(k.expires_at,clock_timestamp()+make_interval(secs => $6)),$7,
    $8,$9,$10,$11,$12,$13,$14,$15,$17,$18,$19
FROM app_org_service_keys k JOIN app_registry r ON r.tenant_id=$4 AND r.app=$5
WHERE k.key_id=$16 AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp() AND r.state='active'
RETURNING expires_at`,
		hashKey(grant.Token), issuer, issuerKey, req.OwnerOrgID, req.App, req.ConnectSeconds, req.MaxSessionSeconds,
		payer, string(req.Purpose), req.ModelRef, optional(req.Revision), spend, optional(req.EndUserID), []byte(req.Preset), locked, key,
		optional(req.PlaygroundUserID), req.Test, simulate).
		Scan(&grant.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGrant{}, ErrNotFound
	}
	if err != nil {
		return SessionGrant{}, fmt.Errorf("appdir: insert realtime grant: %w", err)
	}
	return grant, nil
}

// RevokeRealtimeGrant revokes an unused client secret minted by the calling key (ADR-151
// §4.4). Revoking a used, expired, unknown or another key's grant changes nothing and is not
// an error, so the route reveals nothing about grants it did not mint.
func (s *Store) RevokeRealtimeGrant(ctx context.Context, token, grant string) error {
	minter, err := s.RealtimeMinterFor(ctx, token)
	if err != nil {
		return err
	}
	if !validSessionGrantToken(grant) {
		return nil
	}
	return s.orgTx(ctx, token, minter.Org, minter.permission, false, func(tx pgx.Tx, actor orgActor) error {
		_, err := tx.Exec(ctx, `
UPDATE app_session_grants SET revoked_at=clock_timestamp()
WHERE token_hash=$1 AND (issuer_key_id=$2 OR issuer_id=$2) AND payer_org_id IS NOT NULL
  AND session_id IS NULL AND revoked_at IS NULL`, hashKey(grant), actor.id)
		return err
	})
}

// Minter implements gateway.RealtimeGrants.
func (c RealtimeCredentials) Minter(ctx context.Context, key string) (realtime.Minter, error) {
	minter, err := c.Store.RealtimeMinterFor(ctx, key)
	if err != nil {
		return realtime.Minter{}, c.keyError(err)
	}
	return realtime.Minter{OrgID: minter.Org, App: minter.App, Test: minter.Test}, nil
}

// Issue implements gateway.RealtimeGrants. terms.PayerOrgID is the minting key's org.
func (c RealtimeCredentials) Issue(ctx context.Context, key string, terms realtime.GrantTerms, connect time.Duration) (string, time.Time, error) {
	grant, err := c.Store.IssueRealtimeGrant(ctx, key, RealtimeGrantRequest{
		OwnerOrgID: terms.OwnerOrgID, App: terms.App, ModelRef: terms.ModelRef, Revision: terms.Revision,
		Purpose: terms.Purpose, ConnectSeconds: int(connect / time.Second), MaxSessionSeconds: terms.MaxSessionSeconds,
		MaxSpendMicros: terms.MaxSpendMicros, EndUserID: terms.EndUserID, Preset: terms.Preset, Locked: terms.Locked,
		Test: terms.Test, Simulate: terms.Simulate,
	})
	switch {
	case errors.Is(err, ErrNotFound):
		// The resolved app went away (or is another org's, for an app-bound key).
		return "", time.Time{}, realtime.ErrModelNotFound
	case errors.Is(err, ErrOrgConflict):
		return "", time.Time{}, realtime.ErrInvalidValue
	case err != nil:
		return "", time.Time{}, c.keyError(err)
	}
	return grant.Token, grant.ExpiresAt, nil
}

// Revoke implements gateway.RealtimeGrants.
func (c RealtimeCredentials) Revoke(ctx context.Context, key, grant string) error {
	return c.keyError(c.Store.RevokeRealtimeGrant(ctx, key, grant))
}

func (c RealtimeCredentials) keyError(err error) error {
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) {
		return realtime.ErrInvalidAPIKey
	}
	if err != nil {
		return fmt.Errorf("appdir: realtime client secret: %w", err)
	}
	return nil
}

// RealtimeGrantTerms reads an unused, unexpired, unrevoked client secret, without redeeming
// it, whose minting key is still valid. Anything else is appcontrol.ErrSessionGrant.
func (s *Store) RealtimeGrantTerms(ctx context.Context, token string) (realtime.GrantTerms, error) {
	if !validSessionGrantToken(token) {
		return realtime.GrantTerms{}, appcontrol.ErrSessionGrant
	}
	var terms realtime.GrantTerms
	var purpose string
	var revision, endUser, playground *string
	var spend *int64
	var preset, simulate []byte
	err := s.pool.QueryRow(ctx, `
SELECT g.payer_org_id, g.org_id, g.app, g.model_ref, g.catalog_revision, g.purpose, g.max_duration_s,
       g.max_spend_micros, g.end_user_id, g.playground_user_id, g.session_preset, g.locked, g.expires_at,
       g.test, g.simulate
FROM app_session_grants g JOIN app_org_service_keys k ON `+grantIssuerJoin(2)+`
WHERE g.token_hash=$1 AND g.session_id IS NULL AND g.expires_at>clock_timestamp()
  AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()`, hashKey(token), true).
		Scan(&terms.PayerOrgID, &terms.OwnerOrgID, &terms.App, &terms.ModelRef, &revision, &purpose, &terms.MaxSessionSeconds,
			&spend, &endUser, &playground, &preset, &terms.Locked, &terms.ExpiresAt, &terms.Test, &simulate)
	if errors.Is(err, pgx.ErrNoRows) {
		return realtime.GrantTerms{}, appcontrol.ErrSessionGrant
	}
	if err != nil {
		return realtime.GrantTerms{}, err
	}
	terms.Purpose, terms.Preset = realtime.Purpose(purpose), json.RawMessage(preset)
	if len(simulate) > 0 {
		terms.Simulate = json.RawMessage(simulate)
	}
	if revision != nil {
		terms.Revision = *revision
	}
	if spend != nil {
		terms.MaxSpendMicros = *spend
	}
	if endUser != nil {
		terms.EndUserID = *endUser
	}
	if playground != nil {
		terms.PlaygroundUserID = *playground
	}
	return terms, nil
}

// RealtimeCredentials adapts the store to the gateway's /v1/realtime credential checks,
// answering refusals with ADR-151's typed errors.
type RealtimeCredentials struct{ Store *Store }

// InvokeKey implements gateway.RealtimeCredentials.
func (c RealtimeCredentials) InvokeKey(ctx context.Context, key string) (string, bool, error) {
	org, test, err := c.Store.InvokeKeyOrg(ctx, key)
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) {
		return "", false, realtime.ErrInvalidAPIKey
	}
	if err != nil {
		return "", false, fmt.Errorf("appdir: realtime key: %w", err)
	}
	return org, test, nil
}

// ReadyReplicas implements gateway.RealtimeReadiness.
func (c RealtimeCredentials) ReadyReplicas(ctx context.Context, owner, app string) (int, error) {
	return c.Store.ReadyReplicas(ctx, owner, app)
}

// GrantTerms implements gateway.RealtimeCredentials.
func (c RealtimeCredentials) GrantTerms(ctx context.Context, grant string) (realtime.GrantTerms, error) {
	terms, err := c.Store.RealtimeGrantTerms(ctx, grant)
	if errors.Is(err, appcontrol.ErrSessionGrant) {
		return realtime.GrantTerms{}, realtime.ErrInvalidGrant
	}
	if err != nil {
		return realtime.GrantTerms{}, fmt.Errorf("appdir: realtime grant: %w", err)
	}
	return terms, nil
}
