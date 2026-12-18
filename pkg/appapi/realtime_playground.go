package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// maxPlaygroundPreset bounds the session preset a playground secret carries; the claims
// header must hold it with the rest (16 KiB, ADR-151 §9.1).
const maxPlaygroundPreset = 12 << 10

// playgroundStore mints playground client secrets for a console user.
type playgroundStore interface {
	IssuePlaygroundGrant(ctx context.Context, token, org string, resolve func(context.Context) (appdir.RealtimeGrantRequest, error)) (appdir.SessionGrant, error)
}

// RealtimePlayground configures the console's playground secret route (Plan 39 §9a).
type RealtimePlayground struct {
	// Resolver is the same catalog resolver the gateway uses, called with Purpose playground.
	Resolver realtime.Resolver
}

type realtimePlayground struct {
	RealtimePlayground
	store playgroundStore
}

// EnableRealtimePlayground adds POST /v1/orgs/{org}/realtime/playground_secrets. It is off
// unless the binary enables it, like the /v1/realtime front door.
func (s *Server) EnableRealtimePlayground(cfg RealtimePlayground) error {
	store, ok := s.store.(playgroundStore)
	if !ok || cfg.Resolver == nil || s.orgs == nil {
		return errors.New("appapi: the realtime playground needs organizations, a resolver and the directory store")
	}
	s.playground = &realtimePlayground{RealtimePlayground: cfg, store: store}
	return nil
}

type playgroundSecretResponse struct {
	Value     string                     `json:"value"`
	ExpiresAt int64                      `json:"expires_at"`
	Session   map[string]json.RawMessage `json:"session"`
	XSemafore struct {
		ResolvedModel      string   `json:"resolved_model"`
		MaxSessionSeconds  int      `json:"max_session_seconds"`
		IdleTimeoutSeconds int      `json:"idle_timeout_seconds"`
		Locked             []string `json:"locked"`
	} `json:"x_semafore"`
}

func (s *Server) playgroundRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/orgs/{org}/realtime/playground_secrets", s.mintPlaygroundSecret)
}

// mintPlaygroundSecret mints a client secret for the signed-in console user: free, strict,
// 300 s, idle 60 s, never queued. The body is {"session": {"model": ..., ...preset}}.
func (s *Server) mintPlaygroundSecret(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session map[string]json.RawMessage `json:"session"`
	}
	if !decodeOrgBody(r, &body) || body.Session == nil {
		reply(w, http.StatusBadRequest, nil, "session with a model is required")
		return
	}
	var model string
	if raw, ok := body.Session["model"]; !ok || json.Unmarshal(raw, &model) != nil {
		reply(w, http.StatusBadRequest, nil, "session.model is required")
		return
	}
	ref, err := realtime.ParseModelRef(model)
	if err != nil {
		reply(w, http.StatusBadRequest, nil, "session.model is not a model reference")
		return
	}
	preset, ok := playgroundPreset(body.Session)
	if !ok {
		reply(w, http.StatusBadRequest, nil, "session must be a JSON object of at most 12 KiB")
		return
	}
	org := r.PathValue("org")
	var res realtime.Resolution
	// The model resolves only after the user is authorized for org (inside the store).
	resolve := func(ctx context.Context) (appdir.RealtimeGrantRequest, error) {
		var err error
		res, err = s.playground.Resolver.Resolve(ctx, ref, realtime.Caller{OrgID: org, Purpose: realtime.PurposePlayground})
		if err != nil {
			return appdir.RealtimeGrantRequest{}, err
		}
		if res.AdapterVersion == "" {
			return appdir.RealtimeGrantRequest{}, realtime.ErrModelNotRealtime
		}
		return appdir.RealtimeGrantRequest{
			OwnerOrgID: res.OwnerOrgID, App: res.App, ModelRef: ref.Raw, Revision: res.Revision,
			Preset: preset, Locked: realtime.AlwaysLocked,
		}, nil
	}
	grant, err := s.playground.store.IssuePlaygroundGrant(r.Context(), bearer(r), org, resolve)
	var refusal *realtime.Error
	if errors.As(err, &refusal) {
		w.Header().Set("Cache-Control", "no-store")
		realtime.WriteHTTPError(w, refusal)
		return
	}
	if err != nil {
		s.orgReply(w, http.StatusCreated, nil, err)
		return
	}
	resp := playgroundSecretResponse{Value: grant.Token, ExpiresAt: grant.ExpiresAt.Unix(), Session: body.Session}
	resp.XSemafore.ResolvedModel = res.ResolvedModel
	resp.XSemafore.MaxSessionSeconds = realtime.PlaygroundMaxSessionSeconds
	resp.XSemafore.IdleTimeoutSeconds = realtime.PlaygroundIdleTimeoutSeconds
	resp.XSemafore.Locked = realtime.AlwaysLocked
	s.orgReply(w, http.StatusCreated, resp, nil)
}

// playgroundPreset is the session without its type and model, compacted.
func playgroundPreset(session map[string]json.RawMessage) (json.RawMessage, bool) {
	preset := make(map[string]json.RawMessage, len(session))
	for name, value := range session {
		if name != "type" && name != "model" {
			preset[name] = value
		}
	}
	data, err := json.Marshal(preset)
	if err != nil {
		return nil, false
	}
	var compact bytes.Buffer
	if json.Compact(&compact, data) != nil || compact.Len() > maxPlaygroundPreset {
		return nil, false
	}
	return compact.Bytes(), true
}
