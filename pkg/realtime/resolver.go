package realtime

import (
	"context"
	"encoding/json"
)

// Purpose is what a credential may be used for (ADR-151 §4.5).
type Purpose string

const (
	PurposeAPI        Purpose = "api"
	PurposePlayground Purpose = "playground"
)

// CredentialKind is how a session was opened; it is sent to the container in the claims.
type CredentialKind string

const (
	CredentialAPIKey     CredentialKind = "api_key"
	CredentialGrant      CredentialKind = "grant"
	CredentialPlayground CredentialKind = "playground"
)

// LicenceClass is a catalog revision's licence class (ADR-152 §5).
type LicenceClass string

const (
	LicenceCommercial           LicenceClass = "commercial"
	LicenceCommercialConditions LicenceClass = "commercial_conditions"
	LicenceNeedsAgreement       LicenceClass = "needs_agreement"
	LicenceNonCommercial        LicenceClass = "non_commercial"
	LicenceNeedsReview          LicenceClass = "needs_review"
)

// APIOpen reports whether the class lets API keys and dedicated deploys use a revision without a
// recorded agreement (ADR-152 §5, amended 2026-12-17). needs_agreement opens only once the catalog
// records an agreement, which the catalog resolver checks itself.
func (c LicenceClass) APIOpen() bool {
	return c == LicenceCommercial || c == LicenceCommercialConditions
}

// Caller is who is resolving a reference: the paying org and the purpose of its credential.
type Caller struct {
	// OrgID is the caller's (payer's) organization: the API key's org, or the grant's payer.
	OrgID string
	// Purpose is api for API keys and API grants, playground for console-minted grants.
	Purpose Purpose
	// Test is set for a test key or a grant it minted (Plan 39 §9a): the gateway admits it
	// only to a Resolution with TestMode, and meters it only through the optional test ledger.
	Test bool
}

// Resolution is one model reference resolved for one caller (ADR-151 §3, ADR-152).
type Resolution struct {
	Ref ModelRef
	// ResolvedModel is owner/name@YYYY-MM-DD for catalog refs (the revision the alias pointed
	// at, or the pinned one) and the app name for app refs.
	ResolvedModel string
	// Revision is the catalog revision id (YYYY-MM-DD), "" for app refs.
	Revision string
	// OwnerOrgID owns App: the Semafore org for catalog models, the caller's org for app refs.
	OwnerOrgID string
	// App is the app that serves the session; admission runs against it.
	App string
	// Licence is the revision's licence class; "" for app refs. The Resolver has already
	// applied the licence gate for Caller.Purpose.
	Licence LicenceClass
	// Metered says the session is charged per connected second to the caller (catalog refs).
	// App-ref sessions are not (ADR-151 §11.9).
	Metered bool
	// PriceMicrosPerMinute is the revision's price, frozen onto the session at admission.
	// Positive when Metered, zero otherwise.
	PriceMicrosPerMinute int64
	// MaxSessionSeconds is the model's maximum session (catalog 3600); for app refs, the app
	// spec's session.max_duration_s.
	MaxSessionSeconds int
	// IdleTimeoutSeconds is 120 for catalog refs; for app refs, the app spec's
	// session.idle_timeout_s.
	IdleTimeoutSeconds int
	// AdapterVersion is the protocol_version the serving app declares in
	// session.realtime_adapter (ADR-151 §9.4). Never empty in a successful Resolution.
	AdapterVersion string
	// Capabilities is the revision's §5.3 capabilities object, opaque to the gateway; nil for
	// app refs. The gateway never reads it.
	Capabilities json.RawMessage
	// StartOnRequest marks a model kept cold until a session asks for it: when no replica is
	// ready, the gateway records the start with StartRequests before the admission that
	// starts one.
	StartOnRequest bool
	// TestMode marks a CPU fake served for test keys (semafore/echo, semafore/fake-turn,
	// semafore/fake-duplex), set by the catalog, never inferred from the owner. A test key is
	// refused on any model without it; a live key on a model with it is admitted and is free
	// (never metered).
	TestMode bool
}

// Resolver resolves a model reference for a caller (ADR-151 §3, ADR-152). R4-catalog
// implements it.
//
// Resolve returns an *Error (or one wrapped) for every refusal the caller should see:
//
//   - ErrModelNotFound: unknown catalog model or revision; an app ref that is unknown,
//     deleted, or owned by any org other than caller.OrgID — the same error and body in every
//     case, so app names never leak. The Semafore org's catalog apps resolve by app name only
//     for the Semafore org.
//   - ErrModelNotRealtime: an app of the caller's own org without session.realtime_adapter.
//   - ErrModelRetired: a pinned revision past retires_at; Message names the replacement.
//   - ErrNotLicensedForAPI: non_commercial or needs_review with Purpose api.
//   - ErrPlaygroundOnly: a preview moved to playground-only, with Purpose api.
//
// Any other error is internal and answers 503. Resolve must not mutate state; it runs once at
// admission (or at mint for a grant, which then stores Revision).
type Resolver interface {
	Resolve(ctx context.Context, ref ModelRef, caller Caller) (Resolution, error)
}
