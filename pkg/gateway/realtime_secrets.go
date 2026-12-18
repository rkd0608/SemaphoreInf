package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Client secret bounds (ADR-151 §4.1).
const (
	connectDefaultSeconds = 60
	connectMinSeconds     = 10
	connectMaxSeconds     = 600
	maxEndUserIDLength    = 128
	maxClientSecretBody   = 32 << 10
	// claimsReserve is the encoded room kept for the claims fields other than preset and
	// locked, so a preset accepted at mint always fits the 16 KiB claims header at connect.
	claimsReserve = 2 << 10
)

// RealtimeGrants stores realtime client secrets (ADR-151 §4). Refusals are typed
// realtime errors; anything else is internal.
type RealtimeGrants interface {
	// Minter authenticates a minting key: models:invoke, realtime:mint or an app-bound
	// sessions:mint key. Anything else is realtime.ErrInvalidAPIKey.
	Minter(ctx context.Context, key string) (realtime.Minter, error)
	// Issue mints a grant carrying terms (ExpiresAt and PayerOrgID are set by the store), open
	// to connect for connect, never past the key's own expiry. A resolution whose app is gone
	// is realtime.ErrModelNotFound.
	Issue(ctx context.Context, key string, terms realtime.GrantTerms, connect time.Duration) (value string, expiresAt time.Time, err error)
	// Revoke revokes an unused grant the key minted; anything else changes nothing.
	Revoke(ctx context.Context, key, grant string) error
}

// RealtimeICE issues TURN credentials for a minted grant, valid until expires.
type RealtimeICE interface {
	ICEServers(ctx context.Context, grant string, expires time.Time) ([]appcontrol.ICEServer, error)
}

type expiresAfter struct {
	Anchor  string `json:"anchor"`
	Seconds *int   `json:"seconds"`
}

type xSemafore struct {
	MaxSessionSeconds *int     `json:"max_session_seconds"`
	MaxSpendMicros    *int64   `json:"max_spend_micros"`
	EndUserID         *string  `json:"end_user_id"`
	Locked            []string `json:"locked"`
	// Simulate is accepted from test keys only and passed to the adapter in the claims.
	Simulate json.RawMessage `json:"simulate"`
}

type clientSecretRequest struct {
	ExpiresAfter *expiresAfter              `json:"expires_after"`
	Session      map[string]json.RawMessage `json:"session"`
	XSemafore    *xSemafore                 `json:"x_semafore"`
}

type clientSecretTerms struct {
	ResolvedModel     string `json:"resolved_model"`
	MaxSessionSeconds int    `json:"max_session_seconds"`
	// IdleTimeoutSeconds is the resolved model's idle timeout, so a client can show its caps.
	IdleTimeoutSeconds int                    `json:"idle_timeout_seconds"`
	MaxSpendMicros     int64                  `json:"max_spend_micros,omitempty"`
	Locked             []string               `json:"locked"`
	EndUserID          string                 `json:"end_user_id,omitempty"`
	ICEServers         []appcontrol.ICEServer `json:"ice_servers,omitempty"`
}

type clientSecretResponse struct {
	Value     string                     `json:"value"`
	ExpiresAt int64                      `json:"expires_at"`
	Session   map[string]json.RawMessage `json:"session"`
	XSemafore clientSecretTerms          `json:"x_semafore"`
}

func (rp *RealtimeProxy) serveClientSecrets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		rp.writeError(w, &realtime.Error{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "use POST"})
		return
	}
	key, refusal := bearerCredential(r.Header.Values("Authorization"))
	if refusal != nil || key == "" || validGrantToken(key) {
		// A grant is never a minting credential (§4.4).
		rp.writeError(w, realtime.ErrInvalidAPIKey)
		return
	}
	ctx := r.Context()
	minter, err := rp.cfg.Grants.Minter(ctx, key)
	if err != nil {
		rp.writeError(w, credentialError(err, realtime.ErrInvalidAPIKey))
		return
	}
	setKeyMode(w, minter.Test)
	if minter.Test && r.URL.Path != "/v1/realtime/client_secrets/revoke" && !rp.allowTest(minter.OrgID) {
		// Test mints share the test-session rate, so a test key cannot fill the grant table.
		rp.writeError(w, realtime.ErrTestRateLimited)
		return
	}
	if r.URL.Path == "/v1/realtime/client_secrets/revoke" {
		rp.revokeClientSecret(w, r, key)
		return
	}
	if err := rp.takeShared(ctx, "mint:org:"+minter.OrgID, rp.cfg.OrgMintsPerMinute, rp.cfg.OrgMintBurst); err != nil {
		rp.writeError(w, err)
		return
	}
	var req clientSecretRequest
	if err := decodeStrict(w, r, &req); err != nil {
		rp.writeError(w, err)
		return
	}
	resp, err := rp.mintClientSecret(ctx, key, minter, req)
	if err != nil {
		rp.cfg.Logger.Info("realtime client secret refused", "org", minter.OrgID, "error", err)
		rp.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(resp)
}

func (rp *RealtimeProxy) revokeClientSecret(w http.ResponseWriter, r *http.Request, key string) {
	var body struct {
		Value string `json:"value"`
	}
	if err := decodeStrict(w, r, &body); err != nil {
		rp.writeError(w, err)
		return
	}
	if body.Value == "" {
		rp.writeError(w, realtime.ErrInvalidValue.With("value is required", "value"))
		return
	}
	if err := rp.cfg.Grants.Revoke(r.Context(), key, body.Value); err != nil {
		rp.writeError(w, credentialError(err, realtime.ErrInvalidAPIKey))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// decodeStrict reads one JSON object, refusing unknown fields as unsupported_parameter.
func decodeStrict(w http.ResponseWriter, r *http.Request, into any) error {
	if mediaType(r.Header.Get("Content-Type")) != "application/json" {
		return realtime.ErrInvalidValue.With("Content-Type must be application/json", "")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxClientSecretBody))
	if err != nil {
		return realtime.ErrInvalidValue.With("request body too large or unreadable", "")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			name := strings.Trim(field, `"`)
			return realtime.ErrUnsupportedParameter.With("unknown parameter "+name, name)
		}
		return realtime.ErrInvalidValue.With("the body is not a valid JSON request", "")
	}
	if dec.More() {
		return realtime.ErrInvalidValue.With("the body holds more than one JSON value", "")
	}
	return nil
}

func mediaType(value string) string {
	media, _, _ := strings.Cut(value, ";")
	return strings.ToLower(strings.TrimSpace(media))
}

func (rp *RealtimeProxy) mintClientSecret(ctx context.Context, key string, minter realtime.Minter, req clientSecretRequest) (clientSecretResponse, error) {
	connect, err := connectWindow(req.ExpiresAfter)
	if err != nil {
		return clientSecretResponse{}, err
	}
	ref, preset, err := sessionPreset(req.Session)
	if err != nil {
		return clientSecretResponse{}, err
	}
	x := req.XSemafore
	if x == nil {
		x = &xSemafore{}
	}
	simulate, err := simulateTerms(x.Simulate, minter.Test)
	if err != nil {
		return clientSecretResponse{}, err
	}
	caller := realtime.Caller{OrgID: minter.OrgID, Purpose: realtime.PurposeAPI, Test: minter.Test}
	res, err := rp.cfg.Resolver.Resolve(ctx, ref, caller)
	if err != nil {
		return clientSecretResponse{}, mintError(err)
	}
	if minter.App != "" && (res.App != minter.App || res.OwnerOrgID != minter.OrgID) {
		// An app-bound key mints only for its own app; another model is not found to it.
		return clientSecretResponse{}, mintError(realtime.ErrModelNotFound)
	}
	if res.AdapterVersion == "" {
		return clientSecretResponse{}, mintError(realtime.ErrModelNotRealtime)
	}
	if minter.Test && !res.TestMode {
		return clientSecretResponse{}, mintError(realtime.ErrTestModelOnly)
	}
	terms := realtime.GrantTerms{
		OwnerOrgID: res.OwnerOrgID, App: res.App, ModelRef: ref.Raw, Revision: res.Revision,
		Purpose: realtime.PurposeAPI, Preset: preset, Test: minter.Test, Simulate: simulate,
	}
	if !res.Metered {
		terms.Revision = ""
	}
	if terms.MaxSessionSeconds, err = sessionSeconds(x.MaxSessionSeconds, res); err != nil {
		return clientSecretResponse{}, err
	}
	if terms.MaxSpendMicros, err = spendCap(x.MaxSpendMicros, res); err != nil {
		return clientSecretResponse{}, err
	}
	if terms.EndUserID, err = endUserID(x.EndUserID); err != nil {
		return clientSecretResponse{}, err
	}
	if terms.Locked, err = lockedPaths(x.Locked, req.Session); err != nil {
		return clientSecretResponse{}, err
	}
	if err := presetFits(terms); err != nil {
		return clientSecretResponse{}, err
	}
	value, expires, err := rp.cfg.Grants.Issue(ctx, key, terms, connect)
	if err != nil {
		return clientSecretResponse{}, credentialError(err, realtime.ErrInvalidAPIKey)
	}
	resp := clientSecretResponse{
		Value: value, ExpiresAt: expires.Unix(), Session: req.Session,
		XSemafore: clientSecretTerms{
			ResolvedModel: res.ResolvedModel, MaxSessionSeconds: terms.MaxSessionSeconds,
			IdleTimeoutSeconds: res.IdleTimeoutSeconds, MaxSpendMicros: terms.MaxSpendMicros, Locked: terms.Locked, EndUserID: terms.EndUserID,
		},
	}
	if rp.cfg.ICE != nil {
		until := expires.Add(time.Duration(terms.MaxSessionSeconds) * time.Second)
		ice, err := rp.cfg.ICE.ICEServers(ctx, value, until)
		if err != nil {
			// The grant still works with direct ICE; the relay is an aid, not a requirement.
			rp.cfg.Logger.Warn("realtime client secret without TURN", "app", res.App, "error", err)
		} else {
			resp.XSemafore.ICEServers = ice
		}
	}
	return resp, nil
}

// simulateTerms accepts x_semafore.simulate on a test key's mint only: a JSON object, at most
// MaxSimulateBytes, compacted. A live key naming it is refused, so a simulated outcome can
// never reach a metered session.
func simulateTerms(raw json.RawMessage, test bool) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if !test {
		return nil, realtime.ErrUnsupportedParameter.With("x_semafore.simulate needs a test key", "x_semafore.simulate")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil || compact.Len() > realtime.MaxSimulateBytes || compact.Bytes()[0] != '{' {
		return nil, realtime.ErrInvalidValue.With("x_semafore.simulate must be a JSON object of at most 2 KiB", "x_semafore.simulate")
	}
	return compact.Bytes(), nil
}

// setKeyMode echoes the credential's mode so a client can tell a test session from a live one.
func setKeyMode(w http.ResponseWriter, test bool) {
	mode := "live"
	if test {
		mode = "test"
	}
	w.Header().Set(realtime.KeyModeHeader, mode)
}

// mintError names session.model, where the mint request carries the model, in a model refusal.
func mintError(err error) error {
	var e *realtime.Error
	if errors.As(err, &e) {
		if e.Param == "model" {
			return e.With(e.Message, "session.model")
		}
		return e
	}
	return fmt.Errorf("realtime resolve: %w", err)
}

func connectWindow(after *expiresAfter) (time.Duration, error) {
	if after == nil || after.Seconds == nil {
		if after != nil && after.Anchor != "" && after.Anchor != "created_at" {
			return 0, realtime.ErrInvalidValue.With("expires_after.anchor must be created_at", "expires_after.anchor")
		}
		return connectDefaultSeconds * time.Second, nil
	}
	if after.Anchor != "" && after.Anchor != "created_at" {
		return 0, realtime.ErrInvalidValue.With("expires_after.anchor must be created_at", "expires_after.anchor")
	}
	if s := *after.Seconds; s < connectMinSeconds || s > connectMaxSeconds {
		return 0, realtime.ErrInvalidValue.With(fmt.Sprintf("expires_after.seconds must be %d to %d", connectMinSeconds, connectMaxSeconds), "expires_after.seconds")
	}
	return time.Duration(*after.Seconds) * time.Second, nil
}

// sessionPreset reads session.type and session.model and returns everything else as the preset.
func sessionPreset(session map[string]json.RawMessage) (realtime.ModelRef, json.RawMessage, error) {
	if raw, ok := session["type"]; ok {
		var kind string
		if json.Unmarshal(raw, &kind) != nil || kind != "realtime" {
			return realtime.ModelRef{}, nil, realtime.ErrInvalidValue.With(`session.type must be "realtime"`, "session.type")
		}
	}
	var model string
	if raw, ok := session["model"]; !ok || json.Unmarshal(raw, &model) != nil || model == "" {
		return realtime.ModelRef{}, nil, realtime.ErrInvalidModel.With("session.model is required", "session.model")
	}
	ref, err := realtime.ParseModelRef(model)
	if err != nil {
		return realtime.ModelRef{}, nil, realtime.ErrInvalidModel.With("session.model is not a model reference", "session.model")
	}
	preset := make(map[string]json.RawMessage, len(session))
	for name, value := range session {
		if name != "type" && name != "model" {
			preset[name] = value
		}
	}
	data, err := json.Marshal(preset)
	if err != nil {
		return realtime.ModelRef{}, nil, realtime.ErrInvalidValue.With("session is not valid JSON", "session")
	}
	return ref, data, nil
}

func sessionSeconds(asked *int, res realtime.Resolution) (int, error) {
	limit := res.MaxSessionSeconds
	if limit <= 0 {
		limit = defaultMaxSessionSeconds
	}
	if asked == nil {
		return limit, nil
	}
	if *asked < 1 || *asked > limit {
		return 0, realtime.ErrInvalidValue.With(fmt.Sprintf("x_semafore.max_session_seconds must be 1 to %d", limit), "x_semafore.max_session_seconds")
	}
	return *asked, nil
}

// defaultMaxSessionSeconds is ADR-151's catalog maximum, used when a resolution names none.
const defaultMaxSessionSeconds = 3600

func spendCap(asked *int64, res realtime.Resolution) (int64, error) {
	if asked == nil {
		return 0, nil
	}
	if !res.Metered {
		return 0, realtime.ErrUnsupportedParameter.With("x_semafore.max_spend_micros applies to catalog models only", "x_semafore.max_spend_micros")
	}
	if *asked < res.PriceMicrosPerMinute || *asked <= 0 {
		return 0, realtime.ErrInvalidValue.With(fmt.Sprintf("x_semafore.max_spend_micros must be at least %d (60 s of this model)", res.PriceMicrosPerMinute), "x_semafore.max_spend_micros")
	}
	return *asked, nil
}

func endUserID(asked *string) (string, error) {
	if asked == nil {
		return "", nil
	}
	id := *asked
	if len(id) < 1 || len(id) > maxEndUserIDLength {
		return "", realtime.ErrInvalidValue.With("x_semafore.end_user_id must be 1 to 128 printable ASCII characters", "x_semafore.end_user_id")
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] > 0x7e {
			return "", realtime.ErrInvalidValue.With("x_semafore.end_user_id must be 1 to 128 printable ASCII characters", "x_semafore.end_user_id")
		}
	}
	return id, nil
}

// lockedPaths returns the always-locked paths, then the asked ones in a fixed order. A preset
// that sets tools locks tools and tool_choice.
func lockedPaths(asked []string, session map[string]json.RawMessage) ([]string, error) {
	want := map[string]bool{}
	for _, path := range asked {
		if !slices.Contains(realtime.LockablePaths, path) {
			return nil, realtime.ErrInvalidValue.With("x_semafore.locked may not name "+path, "x_semafore.locked")
		}
		want[path] = true
	}
	if _, ok := session["tools"]; ok {
		want["tools"], want["tool_choice"] = true, true
	}
	locked := slices.Clone(realtime.AlwaysLocked)
	for _, path := range realtime.LockablePaths {
		if want[path] {
			locked = append(locked, path)
		}
	}
	return locked, nil
}

// presetFits refuses a preset that could not travel in the claims header at connect.
func presetFits(terms realtime.GrantTerms) error {
	encoded, err := realtime.EncodeClaims(realtime.Claims{Preset: terms.Preset, Locked: terms.Locked, EndUserID: terms.EndUserID})
	if errors.Is(err, realtime.ErrClaimsTooLarge) || (err == nil && len(encoded) > realtime.MaxClaimsHeaderBytes-claimsReserve) {
		return realtime.ErrInvalidValue.With("the session preset is too large", "session")
	}
	return err
}
