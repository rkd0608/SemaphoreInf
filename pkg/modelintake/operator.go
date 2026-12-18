package modelintake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OperatorAPI is the catalog operator API (/v1/operator/catalog, admin token) as a Store.
type OperatorAPI struct {
	base  string
	token string
	http  *http.Client
}

// NewOperatorAPI returns a client for base (e.g. https://api.semafore.app). The admin token
// comes from the caller's process environment and is sent only to base.
func NewOperatorAPI(base, token string, c *http.Client) (*OperatorAPI, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("operator API %q: want an http(s) base URL", base)
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return nil, fmt.Errorf("operator API %q: plain http only to a loopback host", base)
	}
	if token == "" {
		return nil, errors.New("operator API: the admin token is empty")
	}
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	return &OperatorAPI{base: strings.TrimRight(base, "/"), token: token, http: c}, nil
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// apiError is a non-2xx answer.
type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("operator API: HTTP %d: %s", e.Status, e.Msg) }

func (o *OperatorAPI) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("operator API %s %s: encode: %w", method, path, err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.base+path, rd)
	if err != nil {
		return 0, fmt.Errorf("operator API %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+o.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("operator API %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("operator API %s %s: read: %w", method, path, err)
	}
	if len(raw) > maxJSONBytes {
		return resp.StatusCode, fmt.Errorf("operator API %s %s: response over %d bytes", method, path, maxJSONBytes)
	}
	var env struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	envErr := json.Unmarshal(raw, &env)
	// Only the API's own envelope says "not found"; a bare 404 is a missing route or a proxy.
	if resp.StatusCode == http.StatusNotFound && envErr == nil && !env.OK {
		return resp.StatusCode, fmt.Errorf("operator API %s %s: %w", method, path, ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := env.Error
		if msg == "" {
			msg = strings.TrimSpace(string(raw[:min(len(raw), 300)]))
		}
		return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, &apiError{Status: resp.StatusCode, Msg: msg})
	}
	if envErr != nil || !env.OK {
		return resp.StatusCode, fmt.Errorf("operator API %s %s: HTTP %d without an ok envelope", method, path, resp.StatusCode)
	}
	if out != nil {
		if len(env.Data) == 0 {
			return resp.StatusCode, fmt.Errorf("operator API %s %s: no data", method, path)
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("operator API %s %s: decode: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// FindRelease implements Store.
func (o *OperatorAPI) FindRelease(ctx context.Context, repo, revision, digest string) (ReleaseMatch, error) {
	q := url.Values{"source": {"huggingface"}, "repo": {repo}, "revision": {revision}}
	if digest != "" {
		q.Set("weights_digest", digest)
	}
	var m ReleaseMatch
	if _, err := o.do(ctx, http.MethodGet, "/v1/operator/catalog/releases?"+q.Encode(), nil, &m); err != nil {
		return m, err
	}
	if m.Release.ID == "" {
		return m, errors.New("operator API: release lookup answered without a release id")
	}
	return m, nil
}

// CreateRelease implements Store.
func (o *OperatorAPI) CreateRelease(ctx context.Context, r Release) (StoredRelease, error) {
	var out StoredRelease
	if _, err := o.do(ctx, http.MethodPost, "/v1/operator/catalog/releases", r, &out); err != nil {
		return out, err
	}
	if out.ID == "" {
		return out, errors.New("operator API: release created without an id")
	}
	return out, nil
}

// RecordIntake implements Store.
func (o *OperatorAPI) RecordIntake(ctx context.Context, releaseID, revision string, ob Observation) error {
	body := map[string]any{
		"revision": revision, "pipeline_tag": ob.PipelineTag, "library": ob.Library, "base_models": ob.BaseModels,
		"licence_tag": ob.LicenceTag, "licence_name": ob.LicenceName, "licence_link": ob.LicenceLink,
		"gated_mode": ob.GatedMode, "has_licence_file": ob.HasLicenceFile, "licence_files": ob.LicenceFiles,
		"weights_digest": ob.WeightsDigest, "weight_files": ob.WeightFiles, "card_sha256": ob.CardSHA256,
		"likes": ob.Likes, "downloads_30d": ob.Downloads30d, "observed_at": ob.ObservedAt, "observed_by": IntakeActor,
	}
	if !ob.LastModified.IsZero() {
		body["last_modified"] = ob.LastModified
	}
	_, err := o.do(ctx, http.MethodPut, "/v1/operator/catalog/releases/"+url.PathEscape(releaseID)+"/intake", body, nil)
	return err
}

// Cursor implements Store.
func (o *OperatorAPI) Cursor(ctx context.Context, watcher, filter string) (time.Time, bool, error) {
	var out struct {
		HighWater time.Time `json:"high_water"`
	}
	_, err := o.do(ctx, http.MethodGet, cursorPath(watcher, filter), nil, &out)
	if errors.Is(err, ErrNotFound) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if out.HighWater.IsZero() {
		return time.Time{}, false, errors.New("operator API: cursor answered without high_water")
	}
	return out.HighWater, true, nil
}

// SetCursor implements Store.
func (o *OperatorAPI) SetCursor(ctx context.Context, watcher, filter string, at time.Time) error {
	_, err := o.do(ctx, http.MethodPut, cursorPath(watcher, filter), map[string]any{"high_water": at}, nil)
	return err
}

func cursorPath(watcher, filter string) string {
	return "/v1/operator/catalog/intake/cursors/" + url.PathEscape(watcher) + "/" + url.PathEscape(filter)
}

// ProposeLicence implements Store.
func (o *OperatorAPI) ProposeLicence(ctx context.Context, releaseID string, p Proposal) (StoredProposal, error) {
	body := map[string]any{
		"proposed_class": p.Class, "family": p.Family, "families": p.Families, "reasons": p.Reasons,
		"conflicts": p.Conflicts, "evidence": p.Evidence, "evidence_sha256": p.EvidenceSHA256,
		"collected_at": p.Evidence.CollectedAt, "proposed_by": IntakeActor,
	}
	var out StoredProposal
	status, err := o.do(ctx, http.MethodPost, "/v1/operator/catalog/releases/"+url.PathEscape(releaseID)+"/licence-proposals", body, &out)
	if err != nil {
		return out, err
	}
	if out.ID == "" {
		return out, errors.New("operator API: proposal recorded without an id")
	}
	out.Created = status == http.StatusCreated
	return out, nil
}

// Decide confirms or rejects a proposal (the operator's step; not used by the watcher).
func (o *OperatorAPI) Decide(ctx context.Context, proposalID string, confirm bool, class, reviewer, reason string) (map[string]any, error) {
	var out map[string]any
	_, err := o.do(ctx, http.MethodPost, "/v1/operator/catalog/licence-proposals/"+url.PathEscape(proposalID)+"/decision",
		map[string]any{"confirm": confirm, "class": class, "reviewer": reviewer, "reason": reason}, &out)
	return out, err
}
