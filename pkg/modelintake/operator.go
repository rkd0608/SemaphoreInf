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
	"slices"
	"strconv"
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
	return o.doWith(ctx, method, path, body, out, "")
}

// licenceApprovalHeader carries R4's user-held licence approval token.
const licenceApprovalHeader = "X-Sema-Licence-Approval"

func (o *OperatorAPI) doWith(ctx context.Context, method, path string, body, out any, approval string) (int, error) {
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
	if approval != "" {
		req.Header.Set(licenceApprovalHeader, approval)
	}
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

// intakeTag marks a licence record proposed by intake with the evidence it rests on, so a
// re-run finds its own proposal instead of proposing again (R4's records do not dedupe).
func intakeTag(sha string) string { return "intake evidence sha256 " + sha }

// licenceRecord is the part of R4's catalog licence record (0115) the watcher reads.
type licenceRecord struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Class  string `json:"class"`
	Note   string `json:"note"`
}

// ProposeLicence implements Store: it proposes a licence record through R4's route (0115),
// once per evidence hash. Intake only proposes; an operator confirms or rejects.
func (o *OperatorAPI) ProposeLicence(ctx context.Context, releaseID string, p Proposal) (StoredProposal, error) {
	base := "/v1/operator/catalog/releases/" + url.PathEscape(releaseID)
	var have struct {
		Records []licenceRecord `json:"records"`
	}
	if _, err := o.do(ctx, http.MethodGet, base+"/licence-records", nil, &have); err != nil {
		return StoredProposal{}, err
	}
	tag := intakeTag(p.EvidenceSHA256)
	for _, r := range have.Records {
		if r.Status == "proposed" && strings.Contains(r.Note, tag) {
			return StoredProposal{ID: strconv.FormatInt(r.ID, 10), Class: r.Class, State: r.Status}, nil
		}
	}
	var out licenceRecord
	status, err := o.do(ctx, http.MethodPost, base+"/licence-proposals", LicenceProposalBody(p), &out)
	if err != nil {
		return StoredProposal{}, err
	}
	if out.ID <= 0 {
		return StoredProposal{}, errors.New("operator API: proposal recorded without an id")
	}
	return StoredProposal{ID: strconv.FormatInt(out.ID, 10), Class: out.Class, State: out.Status, Created: status == http.StatusCreated}, nil
}

// LicenceProposalBody maps a proposal onto R4's LicenceProposal: one text source, one base
// model, narrowing phrases; the evidence hash, reasons, conflicts and further families go in
// the note.
func LicenceProposalBody(p Proposal) map[string]any {
	ev := p.Evidence
	declared := ev.Declared
	if declared == "" {
		declared = ev.DeclaredTag
	}
	if declared == "" {
		declared = "unknown"
	}
	body := map[string]any{
		"declared_tag": declared, "proposed_class": p.Class, "family": p.Family, "proposed_by": IntakeActor,
		"narrowing": narrowingPhrases(ev.Narrowing),
	}
	if src := ev.TextSource; src.Kind != "" && strings.HasPrefix(src.URL, "https://") {
		kind := src.Kind
		if kind == SourceHFFile {
			kind = "hf_file"
		}
		body["text_source"] = map[string]any{"kind": kind, "url": src.URL, "pinned_ref": src.PinnedRef,
			"sha256": src.SHA256, "licence": src.SPDX}
	}
	if len(ev.BaseModels) > 0 {
		b := ev.BaseModels[0]
		lic := b.Declared
		if lic == "" {
			lic = "unknown"
		}
		body["base_model"], body["base_licence"] = b.Repo, lic
	}
	note := []string{intakeTag(p.EvidenceSHA256)}
	for _, r := range p.Reasons {
		note = append(note, "reason: "+r)
	}
	for _, c := range p.Conflicts {
		note = append(note, "conflict: "+c)
	}
	if len(p.Families) > 1 {
		note = append(note, "families: "+strings.Join(p.Families, ", "))
	}
	for _, b := range ev.BaseModels[min(len(ev.BaseModels), 1):] {
		note = append(note, "base model: "+b.Repo+" ("+b.Declared+")")
	}
	for _, pr := range ev.Problems {
		note = append(note, "problem: "+pr)
	}
	body["note"] = truncateRunes(strings.Join(note, "\n"), 4000)
	return body
}

func narrowingPhrases(ns []Narrowing) []string {
	out := []string{}
	for _, n := range ns {
		if len(out) == 20 {
			break
		}
		out = append(out, truncateRunes(n.Phrase+": "+n.Excerpt, 500))
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Families implements Families from R4's catalog_licence_families: the catalog decides which
// families exist and which are approved; DefaultFamilies adds the marker text and official
// URLs of the ones it knows.
func (o *OperatorAPI) Families(ctx context.Context) ([]Family, error) {
	var resp struct {
		Families []struct {
			ID          string     `json:"id"`
			DisplayName string     `json:"display_name"`
			LicenceIDs  []string   `json:"licence_ids"`
			ApprovedAt  *time.Time `json:"approved_at"`
		} `json:"families"`
	}
	if _, err := o.do(ctx, http.MethodGet, "/v1/operator/catalog/licence-families", nil, &resp); err != nil {
		return nil, err
	}
	local := map[string]Family{}
	for _, f := range DefaultFamilies() {
		local[f.ID] = f
	}
	out := make([]Family, 0, len(resp.Families))
	for _, rf := range resp.Families {
		f, ok := local[rf.ID]
		if !ok {
			f = Family{ID: rf.ID, Name: rf.DisplayName, Class: ClassCommercialConditions}
		}
		for _, id := range rf.LicenceIDs {
			if !slices.Contains(f.Names, id) {
				f.Names = append(slices.Clone(f.Names), id)
			}
		}
		f.Approved = rf.ApprovedAt != nil
		out = append(out, f)
	}
	return out, nil
}

// Call sends one operator request and returns the envelope's data: for the operator's own CLI
// commands. approval, when set, is the user-held licence approval token.
func (o *OperatorAPI) Call(ctx context.Context, method, path string, body any, approval string) (json.RawMessage, error) {
	var out json.RawMessage
	_, err := o.doWith(ctx, method, path, body, &out, approval)
	return out, err
}

// Decide confirms or rejects a proposal through R4's routes: the operator's step, never the
// watcher's. approvalToken (the user-held licence approval token, from the operator's own
// environment) is sent only when set; R4 asks for it where a decision loosens a class.
func (o *OperatorAPI) Decide(ctx context.Context, recordID string, confirm bool, decidedBy, note, approvalToken string) (map[string]any, error) {
	if _, err := strconv.ParseInt(recordID, 10, 64); err != nil {
		return nil, fmt.Errorf("proposal %q: want the record id", recordID)
	}
	action := "reject"
	if confirm {
		action = "confirm"
	}
	var out map[string]any
	_, err := o.doWith(ctx, http.MethodPost, "/v1/operator/catalog/licence-proposals/"+recordID+"/"+action,
		map[string]any{"decided_by": decidedBy, "note": note}, &out, approvalToken)
	return out, err
}
