package realtime

import (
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
