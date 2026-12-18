package modelapi

import (
	"encoding/json"
	"time"
)

// RealtimeEndpoint is where catalog realtime models are called (ADR-151).
const RealtimeEndpoint = "/v1/realtime"

// RealtimeEntry is a catalog realtime model as GET /v1/models lists it (ADR-152 §7). It keeps
// every field a Model entry has, so the console and current clients read it unchanged, and
// never carries the app name, engine digest or upstream address.
type RealtimeEntry struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Category       string          `json:"category"`
	Status         string          `json:"status"`
	Tagline        string          `json:"tagline"`
	Provider       string          `json:"provider"`
	Price          *Price          `json:"price"`
	Endpoint       string          `json:"endpoint"`
	Engine         string          `json:"engine,omitempty"`
	Voices         []Voice         `json:"voices"`
	Languages      []string        `json:"languages"`
	ServingTier    string          `json:"serving_tier,omitempty"`
	LicenseClass   string          `json:"license_class,omitempty"`
	Revision       string          `json:"revision,omitempty"`
	Capabilities   json.RawMessage `json:"capabilities,omitempty"`
	StartOnRequest bool            `json:"start_on_request"`
	WithdrawsAt    *time.Time      `json:"withdraws_at,omitempty"`
	// Console fields (Plan 39 §9a).
	StatusLine   string `json:"status_line"`
	LicenceBadge string `json:"licence_badge,omitempty"`
	// LicenceConditions are the attribution and restrictions a commercial_conditions model
	// carries; they pass into the customer terms for that model (ADR-152 §5).
	LicenceConditions *LicenceConditions `json:"licence_conditions,omitempty"`
	PlaygroundAllowed bool               `json:"playground_allowed"`
	TestMode          bool               `json:"test_mode"`
	ReplicaState      string             `json:"replica_state,omitempty"` // warm or cold
	ControlSchema     json.RawMessage    `json:"control_schema,omitempty"`
	Samples           []Sample           `json:"samples"`
	// Dedicated is what a dedicated copy of this revision costs per replica (Plan 39 R5b); nil
	// when the licence does not allow one or the revision has no reviewed GPU price.
	Dedicated *DedicatedEconomics `json:"dedicated,omitempty"`
}

// DedicatedEconomics is one replica of a dedicated copy: its GPU set, the reviewed GPU price
// for it and the sessions it holds within the qualification run's latency target.
type DedicatedEconomics struct {
	GPUSet                     string `json:"gpu_set"` // e.g. "1x H100"
	GPUType                    string `json:"gpu_type"`
	GPUsPerReplica             int    `json:"gpus_per_replica"`
	ReplicaPriceMicrosPerHour  int64  `json:"replica_price_micros_per_hour"`
	SessionsPerReplicaAtTarget int    `json:"sessions_per_replica_at_slo"`
}

// Sample is one recorded sample conversation from a qualification run.
type Sample struct {
	URL       string  `json:"url"`
	Label     string  `json:"label"`
	DurationS float64 `json:"duration_s,omitempty"`
	// MedianFirstAudioMS is the sample conversation's median first-audio latency.
	MedianFirstAudioMS float64 `json:"median_first_audio_ms,omitempty"`
	// TranscriptURL is the conversation's transcript (https).
	TranscriptURL string `json:"transcript_url,omitempty"`
}

// RevisionSummary is one dated revision on a model page.
type RevisionSummary struct {
	ID            string     `json:"id"`
	State         string     `json:"state"`
	ServingTier   string     `json:"serving_tier"`
	Engine        string     `json:"engine"`
	EngineVersion string     `json:"engine_version"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	RetiresAt     *time.Time `json:"retires_at,omitempty"`
	Replacement   string     `json:"replacement,omitempty"`
}

// Evidence is a published report: what was derived from it and where its raw report.json is.
type Evidence struct {
	Data   json.RawMessage `json:"data"`
	Report string          `json:"report,omitempty"`
	SHA256 string          `json:"sha256,omitempty"`
}

// AliasMove is one row of a model's alias history.
type AliasMove struct {
	From    string    `json:"from,omitempty"`
	To      string    `json:"to"`
	MovedAt time.Time `json:"moved_at"`
	Reason  string    `json:"reason"`
}

// LicenceInfo is the licence of the revision shown.
type LicenceInfo struct {
	ID                string `json:"id"`
	URL               string `json:"url,omitempty"`
	Class             string `json:"class"`
	PlaygroundAllowed bool   `json:"playground_allowed"`
	// Conditions are set for commercial_conditions.
	Conditions *LicenceConditions `json:"conditions,omitempty"`
}

// LicenceConditions are an approved licence family's template as applied to a model.
type LicenceConditions struct {
	Family       string   `json:"family"`
	Attribution  string   `json:"attribution"`
	Restrictions []string `json:"restrictions"`
	Caps         []string `json:"caps"`
}

// RealtimeDetail is GET /v1/models/{owner}/{name}[@date] (ADR-152 §7).
type RealtimeDetail struct {
	RealtimeEntry
	Revisions    []RevisionSummary `json:"revisions"`
	Conformance  *Evidence         `json:"conformance,omitempty"`
	Benchmark    *Evidence         `json:"benchmark,omitempty"`
	AliasHistory []AliasMove       `json:"alias_history"`
	Licence      *LicenceInfo      `json:"licence,omitempty"`
}
