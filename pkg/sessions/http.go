// Package sessions is the authenticated HTTP lifecycle boundary. Agent and database access
// are injected; no request body can choose its tenant, owner, profile or capacity budget.
package sessions

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/placement"
)

// LegacyRealtimePrefix is the managed session WebSocket route. It moved from /v1/realtime/ so
// that path can serve the OpenAI-shaped front door (ADR-151 §12).
const LegacyRealtimePrefix = "/v1/legacy-realtime/"

type Authority interface {
	Fleet(context.Context) (placement.FleetSnapshot, error)
	Activate(context.Context, uint64, directory.ActivationRequest, map[string]admission.Profile, time.Time) (directory.ActivationReceipt, error)
	ManagedSession(context.Context, string, string) (directory.ManagedSession, error)
	RequestClose(context.Context, string, string) error
}
type Launcher interface {
	Sync(context.Context, string, string) error
}

// Policy is operator-owned and immutable after NewHandler; Models maps public aliases to
// trusted pinned configurations. A separate policy/token is used per tenant.
type Model struct {
	Revision, SLO, Memory, Pool, Zone, Transport string
	Profile                                      admission.Profile
	PriceVersion                                 int32
}
type Policy struct {
	TenantID, Token string
	Models          map[string]Model
}
type Config struct {
	Authority       Authority
	Launcher        Launcher
	AgentID, HostID string
	Policies        []Policy
	Now             func() time.Time
	Realtime        http.Handler
}
type Handler struct {
	config   Config
	policies []Policy
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)

func NewHandler(config Config) (*Handler, error) {
	if config.Authority == nil || config.Launcher == nil || config.AgentID == "" || config.HostID == "" {
		return nil, errors.New("sessions: incomplete dependencies")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	h := &Handler{config: config}
	tokens := map[string]bool{}
	for _, p := range config.Policies {
		if p.TenantID == "" || len(p.Token) < 32 || tokens[p.Token] {
			return nil, errors.New("sessions: invalid or duplicate tenant credential")
		}
		tokens[p.Token] = true
		copied := Policy{TenantID: p.TenantID, Token: p.Token, Models: map[string]Model{}}
		for alias, m := range p.Models {
			if !validID.MatchString(alias) || m.Revision == "" || m.Profile.Validate() != admission.Allowed || m.Profile.Transport != m.Transport || m.Pool == "" || m.Zone == "" || m.SLO == "" || m.Memory == "" || m.PriceVersion <= 0 {
				return nil, errors.New("sessions: invalid model policy")
			}
			copied.Models[alias] = m
		}
		h.policies = append(h.policies, copied)
	}
	if len(h.policies) == 0 {
		return nil, errors.New("sessions: no tenant credentials")
	}
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	auth := r.Header.Get("Authorization")
	var policy *Policy
	if strings.HasPrefix(auth, "Bearer ") {
		token := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		for i := range h.policies {
			want := sha256.Sum256([]byte(h.policies[i].Token))
			if subtle.ConstantTimeCompare(token[:], want[:]) == 1 {
				policy = &h.policies[i]
			}
		}
	}
	if policy == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if strings.HasPrefix(r.URL.Path, LegacyRealtimePrefix) && h.config.Realtime != nil {
		id := strings.TrimPrefix(r.URL.Path, LegacyRealtimePrefix)
		if r.Method != http.MethodGet || !validID.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		internal := sessionID(policy.TenantID, id)
		session, err := h.config.Authority.ManagedSession(r.Context(), policy.TenantID, internal)
		if err != nil {
			h.fail(w, err)
			return
		}
		if session.Status != "ACTIVE" && session.Status != "RECOVERING" {
			http.Error(w, `{"error":"session_not_active"}`, http.StatusConflict)
			return
		}
		forwarded := r.Clone(r.Context())
		forwarded.SetPathValue("session", internal)
		h.config.Realtime.ServeHTTP(w, forwarded)
		return
	}
	if r.URL.Path == "/v1/sessions" && r.Method == http.MethodPost {
		h.create(w, r, *policy)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/sessions/")
	if !strings.HasPrefix(r.URL.Path, "/v1/sessions/") || !validID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	// Derive an opaque global identity from tenant+client identity; no cross-tenant collisions.
	internal := sessionID(policy.TenantID, id)
	switch r.Method {
	case http.MethodGet:
		session, err := h.config.Authority.ManagedSession(r.Context(), policy.TenantID, internal)
		if err != nil {
			h.fail(w, err)
			return
		}
		h.respond(w, id, session.Status)
	case http.MethodDelete:
		if err := h.config.Authority.RequestClose(r.Context(), policy.TenantID, internal); err != nil {
			h.fail(w, err)
			return
		}
		// Cancellation is already durable; periodic reconciliation completes a failed stop.
		_ = h.config.Launcher.Sync(r.Context(), policy.TenantID, internal)
		session, err := h.config.Authority.ManagedSession(r.Context(), policy.TenantID, internal)
		if err != nil {
			h.fail(w, err)
			return
		}
		h.respond(w, id, session.Status)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func sessionID(tenant, id string) string {
	sum := sha256.Sum256([]byte(tenant + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, p Policy) {
	var input struct {
		ID    string `json:"id"`
		Model string `json:"model"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !validID.MatchString(input.ID) {
		http.Error(w, `{"error":"invalid_request"}`, 400)
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		http.Error(w, `{"error":"invalid_request"}`, 400)
		return
	}
	model, ok := p.Models[input.Model]
	if !ok {
		http.Error(w, `{"error":"model_not_allowed"}`, http.StatusForbidden)
		return
	}
	id := sessionID(p.TenantID, input.ID)
	req := directory.ActivationRequest{TenantID: p.TenantID, ModelRevision: model.Revision, SLOProfile: model.SLO, MemoryPolicy: model.Memory, PriceListVersion: model.PriceVersion, OwnerAgent: h.config.AgentID, OwnerRunner: "runner:" + id, Placement: placement.Request{SessionID: id, ProfileKey: model.Profile.Key, Pool: model.Pool, Zone: model.Zone, Transport: model.Transport}}
	var err error
	for range 3 {
		fleet, e := h.config.Authority.Fleet(r.Context())
		if e != nil {
			h.fail(w, e)
			return
		}
		if len(fleet.Hosts) != 1 || fleet.Hosts[0].ID != h.config.HostID {
			h.fail(w, errors.New("sessions: inventory outside configured agent host"))
			return
		}
		_, err = h.config.Authority.Activate(r.Context(), fleet.Revision, req, map[string]admission.Profile{model.Profile.Key: model.Profile}, h.config.Now())
		if !errors.Is(err, directory.ErrFleetRevision) {
			break
		}
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	// Launch errors retain the durable RESERVED intent for bounded reconciliation; a 202
	// response never implies a ready model. Client disconnect does not erase that intent.
	_ = h.config.Launcher.Sync(r.Context(), p.TenantID, id)
	session, err := h.config.Authority.ManagedSession(r.Context(), p.TenantID, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.respond(w, input.ID, session.Status)
}

func (h *Handler) respond(w http.ResponseWriter, id, status string) {
	code := http.StatusAccepted
	if status == "ACTIVE" || status == "CLOSED" {
		code = http.StatusOK
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "status": status})
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	reason := "temporarily_unavailable"
	var rejected *directory.AdmissionError
	switch {
	case errors.Is(err, directory.ErrUnknownSession):
		code, reason = 404, "session_not_found"
	case errors.Is(err, directory.ErrSessionClosed), errors.Is(err, directory.ErrActivationConflict):
		code, reason = 409, "session_conflict"
	case errors.As(err, &rejected):
		code, reason = 429, string(rejected.Reason)
	}
	http.Error(w, `{"error":"`+reason+`"}`, code)
}
