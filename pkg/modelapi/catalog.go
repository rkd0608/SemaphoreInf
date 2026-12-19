// Package modelapi holds the Model APIs pieces that do not touch the database: the operator's
// model catalog, the streaming proxy to a model's engine, and Stripe Checkout for credit.
// Credit itself (holds, charges, grants) lives in the directory store (migration 0096).
package modelapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Categories and statuses the console understands.
var (
	categories = []string{"speech", "speech_to_speech", "speech_recognition", CategoryWorldModel, CategoryAvatar}
	statuses   = []string{"live", "preview", "coming_soon"}
	idPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
)

// PerMillionCharacters is the only unit a request can be charged in today.
const PerMillionCharacters = "1M characters"

// Price is what one unit costs, in micro-USD.
type Price struct {
	Unit          string `json:"unit"`
	MicrosPerUnit int64  `json:"micros_per_unit"`
}

// Voice is a selectable voice.
type Voice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Model is one catalog entry. Upstream is the engine's base URL and is never shown to customers.
type Model struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Category           string   `json:"category"`
	Status             string   `json:"status"`
	Tagline            string   `json:"tagline"`
	Provider           string   `json:"provider"`
	Price              *Price   `json:"price"`
	FirstAudioP95MS    *float64 `json:"first_audio_p95_ms,omitempty"`
	LatencyNote        string   `json:"latency_note,omitempty"`
	Endpoint           string   `json:"endpoint,omitempty"`
	Engine             string   `json:"engine,omitempty"`
	SampleRateHz       int      `json:"sample_rate_hz,omitempty"`
	MaxInputCharacters int      `json:"max_input_characters,omitempty"`
	Voices             []Voice  `json:"voices"`
	Languages          []string `json:"languages"`
	// Video is the resolution tier of a world_model or avatar entry (ADR-155 §6); required there.
	Video    *Video `json:"video,omitempty"`
	Upstream string `json:"upstream,omitempty"`
}

// Public is the entry as customers see it.
func (m Model) Public() Model {
	m.Upstream = ""
	if m.Voices == nil {
		m.Voices = []Voice{}
	}
	if m.Languages == nil {
		m.Languages = []string{}
	}
	return m
}

// Invocable reports whether requests may be sent and charged.
func (m Model) Invocable() bool {
	return m.Status == "live" && m.Upstream != "" && m.Price != nil && m.Price.Unit == PerMillionCharacters
}

// CostMicros is what a request of n characters costs, rounded up to whole micro-USD.
func (m Model) CostMicros(characters int) int64 {
	if m.Price == nil || characters <= 0 {
		return 0
	}
	product := int64(characters) * m.Price.MicrosPerUnit
	return (product + 999_999) / 1_000_000
}

// HasVoice reports whether v is one of the model's voices; models without voices accept any.
func (m Model) HasVoice(v string) bool {
	return len(m.Voices) == 0 || slices.ContainsFunc(m.Voices, func(x Voice) bool { return x.ID == v })
}

func (m Model) validate() error {
	return m.validateStatuses(statuses)
}

func (m Model) validateStatuses(allowed []string) error {
	switch {
	case !idPattern.MatchString(m.ID):
		return fmt.Errorf("model id %q must be lower-case letters, digits, dots or dashes", m.ID)
	case m.Name == "" || len(m.Name) > 80 || len(m.Tagline) > 200 || len(m.Provider) > 80 || len(m.LatencyNote) > 200:
		return fmt.Errorf("model %s: name is required and display text must be short", m.ID)
	case !slices.Contains(categories, m.Category):
		return fmt.Errorf("model %s: unknown category %q", m.ID, m.Category)
	case !slices.Contains(allowed, m.Status):
		return fmt.Errorf("model %s: unknown status %q", m.ID, m.Status)
	case m.Price != nil && (m.Price.Unit == "" || m.Price.MicrosPerUnit < 0 || m.Price.MicrosPerUnit > 1_000_000_000_000):
		return fmt.Errorf("model %s: price needs a unit and a non-negative amount", m.ID)
	case m.Status == "live" && (m.Price == nil || m.Price.Unit != PerMillionCharacters):
		return fmt.Errorf("model %s: a live model must be priced per %s", m.ID, PerMillionCharacters)
	case m.Status == "live" && (m.SampleRateHz <= 0 || m.MaxInputCharacters <= 0 || m.MaxInputCharacters > 100_000):
		return fmt.Errorf("model %s: a live model needs sample_rate_hz and max_input_characters (at most 100000)", m.ID)
	}
	if err := m.validateVideo(); err != nil {
		return err
	}
	if m.Status == "live" || m.Upstream != "" {
		u, err := url.Parse(m.Upstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("model %s: upstream must be a plain http(s) base URL", m.ID)
		}
	}
	return nil
}

// Catalog is the ordered set of models the operator offers.
type Catalog struct {
	models []Model
}

// ParseCatalog reads {"models": [...]} and rejects unknown fields and invalid entries.
func ParseCatalog(r io.Reader) (*Catalog, error) {
	var doc struct {
		Models []Model `json:"models"`
	}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("model catalog: %w", err)
	}
	if len(doc.Models) == 0 {
		return nil, errors.New("model catalog: no models")
	}
	seen := map[string]bool{}
	for i, m := range doc.Models {
		if err := m.validate(); err != nil {
			return nil, fmt.Errorf("model catalog: %w", err)
		}
		if seen[m.ID] {
			return nil, fmt.Errorf("model catalog: duplicate model %s", m.ID)
		}
		seen[m.ID] = true
		doc.Models[i].Upstream = strings.TrimRight(m.Upstream, "/")
		if doc.Models[i].Endpoint == "" {
			doc.Models[i].Endpoint = "/v1/audio/speech"
		}
	}
	return &Catalog{models: doc.Models}, nil
}

// Public lists every model as customers see it, in catalog order.
func (c *Catalog) Public() []Model {
	out := make([]Model, len(c.models))
	for i, m := range c.models {
		out[i] = m.Public()
	}
	return out
}

// Model finds one model by id.
func (c *Catalog) Model(id string) (Model, bool) {
	i := slices.IndexFunc(c.models, func(m Model) bool { return m.ID == id })
	if i < 0 {
		return Model{}, false
	}
	return c.models[i], true
}

// seedStatuses are the statuses a database catalog holds: today's "preview" (listed, refused)
// is folded into coming_soon, so "preview" only ever means serving_tier (ADR-152 §6.1).
var seedStatuses = []string{"live", "coming_soon"}

// ParseCatalogSeed reads the JSON catalog as the database seed: as ParseCatalog, with
// status "preview" folded into "coming_soon".
func ParseCatalogSeed(r io.Reader) (*Catalog, error) {
	c, err := ParseCatalog(r)
	if err != nil {
		return nil, err
	}
	for i := range c.models {
		if c.models[i].Status == "preview" {
			c.models[i].Status = "coming_soon"
		}
	}
	return c, nil
}

// NewCatalog builds a catalog from models read back from the database. It validates as the
// seed does, so "preview" is refused; an empty catalog is allowed.
func NewCatalog(models []Model) (*Catalog, error) {
	out := make([]Model, len(models))
	seen := map[string]bool{}
	for i, m := range models {
		if err := m.validateStatuses(seedStatuses); err != nil {
			return nil, fmt.Errorf("model catalog: %w", err)
		}
		if seen[m.ID] {
			return nil, fmt.Errorf("model catalog: duplicate model %s", m.ID)
		}
		seen[m.ID] = true
		m.Upstream = strings.TrimRight(m.Upstream, "/")
		if m.Endpoint == "" {
			m.Endpoint = "/v1/audio/speech"
		}
		out[i] = m
	}
	return &Catalog{models: out}, nil
}

// Models lists every model with its private fields, in catalog order, for seeding.
func (c *Catalog) Models() []Model { return slices.Clone(c.models) }
