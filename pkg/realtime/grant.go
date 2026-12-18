package realtime

import (
	"context"
	"encoding/json"
	"time"
)

// GrantTerms is what an unused client secret (session grant) carries (ADR-151 §4.3). The grant
// is redeemed atomically with its capacity slot; these terms are read before, to resolve.
type GrantTerms struct {
	// PayerOrgID is the minting key's org, charged for the session.
	PayerOrgID string
	// OwnerOrgID and App are the serving app resolved at mint.
	OwnerOrgID, App string
	// ModelRef is the reference as given at mint; Revision the resolved catalog revision
	// ("" for app refs). The gateway re-resolves ModelRef pinned to Revision at connect.
	ModelRef, Revision string
	Purpose            Purpose
	// MaxSessionSeconds is the grant's session limit; MaxSpendMicros its spend cap (0: none).
	MaxSessionSeconds int
	MaxSpendMicros    int64
	EndUserID         string
	// PlaygroundUserID is the console user of a playground grant.
	PlaygroundUserID string
	// Preset is the session preset (§4.1); Locked the locked paths, model and limits included.
	Preset    json.RawMessage
	Locked    []string
	ExpiresAt time.Time
	// Test marks a grant minted by a test key (Plan 39 §9a): TestMode models only, never
	// metered. Simulate is its x_semafore.simulate, passed to the adapter in the claims.
	Test     bool
	Simulate json.RawMessage
}

// ConnectRef is the reference a grant opens: the catalog alias pinned to the resolved
// revision, so an alias moved after minting does not change it (§3).
func (g GrantTerms) ConnectRef() (ModelRef, error) {
	ref, err := ParseModelRef(g.ModelRef)
	if err != nil {
		return ModelRef{}, err
	}
	if ref.Kind == RefCatalog && g.Revision != "" {
		return ParseModelRef(ref.Alias() + "@" + g.Revision)
	}
	return ref, nil
}

// LockablePaths are the session paths x_semafore.locked may name (§4.1).
var LockablePaths = []string{
	"instructions", "audio.output.voice", "audio.input.turn_detection",
	"output_modalities", "tools", "tool_choice",
}

// AlwaysLocked are locked whatever x_semafore.locked says.
var AlwaysLocked = []string{"model", "max_session_seconds", "max_spend_micros"}

// Minter is the credential that mints a client secret (ADR-151 §2): models:invoke,
// realtime:mint, an app-bound sessions:mint key, or a realtime:test key (Plan 39 §9a).
// Console playground grants are minted by the user through appapi, not by a Minter.
type Minter struct {
	OrgID string
	// App is set for an app-bound sessions:mint key: it mints only for its own app.
	App string
	// Test is set for a test key: test grants for TestMode models only.
	Test bool
}

// TestKeyPrefix starts every test key, so a test credential is visibly not a live one.
const TestKeyPrefix = "svc_test_"

// KeyModeHeader echoes the credential's mode, "test" or "live", on /v1/realtime responses.
const KeyModeHeader = "Semafore-Key-Mode"

type grantRedemptionKey struct{}

// WithGrantRedemption marks ctx as a /v1/realtime admission: only realtime client secrets
// (grants with a payer) may be redeemed with it, and only with it. Native app routes never set
// it, so a metered client secret cannot open a session that skips per-second billing.
func WithGrantRedemption(ctx context.Context) context.Context {
	return context.WithValue(ctx, grantRedemptionKey{}, true)
}

// GrantRedemption reports whether ctx is a /v1/realtime admission.
func GrantRedemption(ctx context.Context) bool {
	v, _ := ctx.Value(grantRedemptionKey{}).(bool)
	return v
}
