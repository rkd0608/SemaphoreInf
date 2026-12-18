// Package modelintake turns new open-model releases on Hugging Face into catalog release records,
// licence evidence and draft wrappers (Plan 39 R6, ADR-152 §4.1 and §5).
//
// It reads public metadata only: model info, the file tree (names, sizes and LFS ids, never file
// contents beyond the model card) and licence texts. It never downloads weights.
package modelintake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// ErrGated means the Hub refused an unauthenticated read because the repo is gated.
var ErrGated = errors.New("modelintake: gated repo, content not readable without accepting its terms")

// ErrNotFound means the Hub or GitHub has no such repo, ref or file.
var ErrNotFound = errors.New("modelintake: not found")

// ErrTransient marks a failure worth retrying on a later run: the network, a 429 or a 5xx
// that outlasted the retries. Other failures (a malformed or oversized response, a refusal)
// would fail the same way again.
var ErrTransient = errors.New("modelintake: transient failure")

// errTooLarge is a response over its size cap: retrying cannot help.
var errTooLarge = errors.New("response too large")

const (
	// DefaultHFBase is the public Hub.
	DefaultHFBase = "https://huggingface.co"
	// maxJSONBytes caps any metadata response; maxCardBytes caps a model card.
	maxJSONBytes = 8 << 20
	maxCardBytes = 1 << 20
	maxRetries   = 3
)

var (
	repoIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}/[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)
	shaRE    = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ValidRepoID reports whether id is a Hub owner/name.
func ValidRepoID(id string) bool { return repoIDRE.MatchString(id) && !strings.Contains(id, "..") }

// fetcher does rate-limited, size-capped GETs with retries on 429 and 5xx.
type fetcher struct {
	http    *http.Client
	limiter *rate.Limiter
	agent   string
	header  http.Header
}

func newFetcher(c *http.Client, l *rate.Limiter) fetcher {
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	if l == nil {
		l = rate.NewLimiter(rate.Every(time.Second), 2)
	}
	return fetcher{http: c, limiter: l, agent: "semafore-intake/1 (+https://semafore.app)", header: http.Header{}}
}

// get returns the body, status and response headers. Non-2xx statuses other than 429/5xx are
// returned to the caller, which maps them; 429 and 5xx are retried with backoff.
func (f fetcher) get(ctx context.Context, rawURL string, limit int64) ([]byte, int, http.Header, error) {
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := f.limiter.Wait(ctx); err != nil {
			return nil, 0, nil, fmt.Errorf("rate limit wait: %w", err)
		}
		body, status, hdr, err := f.once(ctx, rawURL, limit)
		if errors.Is(err, errTooLarge) {
			return nil, 0, nil, err
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, nil, err
			}
			lastErr = fmt.Errorf("%w (%w)", err, ErrTransient)
		} else if status == http.StatusTooManyRequests || status >= 500 {
			lastErr = fmt.Errorf("GET %s: HTTP %d (%w)", redactURL(rawURL), status, ErrTransient)
		} else {
			return body, status, hdr, nil
		}
		if attempt == maxRetries {
			break
		}
		wait := backoff(attempt, hdr)
		select {
		case <-ctx.Done():
			return nil, 0, nil, fmt.Errorf("GET %s: %w", redactURL(rawURL), ctx.Err())
		case <-time.After(wait):
		}
	}
	return nil, 0, nil, lastErr
}

func (f fetcher) once(ctx context.Context, rawURL string, limit int64) ([]byte, int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("GET %s: %w", redactURL(rawURL), err)
	}
	req.Header.Set("User-Agent", f.agent)
	for k, v := range f.header {
		req.Header[k] = v
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("GET %s: %w", redactURL(rawURL), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, 0, nil, fmt.Errorf("GET %s: read: %w", redactURL(rawURL), err)
	}
	if int64(len(body)) > limit {
		return nil, 0, nil, fmt.Errorf("GET %s: over %d bytes: %w", redactURL(rawURL), limit, errTooLarge)
	}
	return body, resp.StatusCode, resp.Header, nil
}

func backoff(attempt int, hdr http.Header) time.Duration {
	if hdr != nil {
		if s, err := strconv.Atoi(hdr.Get("Retry-After")); err == nil && s > 0 && s <= 300 {
			return time.Duration(s) * time.Second
		}
	}
	return time.Duration(1<<attempt) * time.Second
}

// redactURL drops the query, which may carry a cursor, from logged URLs.
func redactURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		u.RawQuery = ""
		return u.String()
	}
	return "<url>"
}

// HF reads the public Hub API.
type HF struct {
	base string
	f    fetcher
}

// NewHF returns a Hub client. base defaults to DefaultHFBase; the limiter defaults to one
// request a second (the anonymous API allows 500 per 5 minutes).
func NewHF(base string, c *http.Client, l *rate.Limiter) *HF {
	if base == "" {
		base = DefaultHFBase
	}
	return &HF{base: strings.TrimRight(base, "/"), f: newFetcher(c, l)}
}

// GatedMode is the Hub's gated field: "" (open), "auto" or "manual".
type GatedMode string

// UnmarshalJSON accepts false or a string.
func (g *GatedMode) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*g = GatedMode(s)
		return nil
	}
	var on bool
	if err := json.Unmarshal(b, &on); err != nil {
		return fmt.Errorf("gated: %w", err)
	}
	if on {
		*g = "manual"
	} else {
		*g = ""
	}
	return nil
}

// StringList accepts a JSON string or a list of strings.
type StringList []string

// UnmarshalJSON accepts a string, a list or null.
func (l *StringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		if one != "" {
			*l = StringList{one}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("string list: %w", err)
	}
	*l = many
	return nil
}

// CardData is the subset of the model card's YAML the intake reads.
type CardData struct {
	License     StringList `json:"license"`
	LicenseName string     `json:"license_name"`
	LicenseLink string     `json:"license_link"`
	BaseModel   StringList `json:"base_model"`
	PipelineTag string     `json:"pipeline_tag"`
}

// ModelInfo is the Hub's model record with the expanded fields the intake asks for.
type ModelInfo struct {
	ID           string    `json:"id"`
	Author       string    `json:"author"`
	SHA          string    `json:"sha"`
	Likes        int64     `json:"likes"`
	Downloads    int64     `json:"downloads"` // the Hub's rolling 30-day count
	PipelineTag  string    `json:"pipeline_tag"`
	LibraryName  string    `json:"library_name"`
	Tags         []string  `json:"tags"`
	Gated        GatedMode `json:"gated"`
	LastModified time.Time `json:"lastModified"`
	CreatedAt    time.Time `json:"createdAt"`
	CardData     CardData  `json:"cardData"`
	Safetensors  *struct {
		Total int64 `json:"total"`
	} `json:"safetensors"`
	Siblings []struct {
		RFilename string `json:"rfilename"`
	} `json:"siblings"`
}

// TreeEntry is one path of the repo tree at a commit.
type TreeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	OID  string `json:"oid"`
	LFS  *struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

// ListItem is one entry of a model search.
type ListItem struct {
	ID           string    `json:"id"`
	SHA          string    `json:"sha"`
	LastModified time.Time `json:"lastModified"`
	PipelineTag  string    `json:"pipeline_tag"`
}

// ListQuery selects repos by pipeline tag or author, newest change first.
type ListQuery struct {
	PipelineTag string
	Author      string
	PageSize    int
}

var modelExpand = []string{"sha", "likes", "downloads", "cardData", "pipeline_tag", "tags", "gated",
	"lastModified", "createdAt", "siblings", "safetensors", "author", "library_name"}

// Model reads one repo's metadata.
func (h *HF) Model(ctx context.Context, repo string) (ModelInfo, error) {
	if !ValidRepoID(repo) {
		return ModelInfo{}, fmt.Errorf("hf model %q: invalid repo id", repo)
	}
	q := url.Values{}
	for _, e := range modelExpand {
		q.Add("expand[]", e)
	}
	var info ModelInfo
	if err := h.getJSON(ctx, h.base+"/api/models/"+repo+"?"+q.Encode(), &info); err != nil {
		return ModelInfo{}, fmt.Errorf("hf model %s: %w", repo, err)
	}
	if !shaRE.MatchString(info.SHA) {
		return ModelInfo{}, fmt.Errorf("hf model %s: no full commit sha in the response", repo)
	}
	return info, nil
}

// Tree lists every file of repo at sha, following the Hub's pagination.
func (h *HF) Tree(ctx context.Context, repo, sha string) ([]TreeEntry, error) {
	if !ValidRepoID(repo) || !shaRE.MatchString(sha) {
		return nil, fmt.Errorf("hf tree %s@%s: invalid repo or sha", repo, sha)
	}
	next := h.base + "/api/models/" + repo + "/tree/" + sha + "?recursive=true&expand=false"
	var out []TreeEntry
	for pages := 0; next != ""; pages++ {
		if pages >= 50 {
			return nil, fmt.Errorf("hf tree %s: more than 50 pages", repo)
		}
		body, status, hdr, err := h.f.get(ctx, next, maxJSONBytes)
		if err != nil {
			return nil, fmt.Errorf("hf tree %s: %w", repo, err)
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, fmt.Errorf("hf tree %s: %w", repo, ErrGated)
		}
		if err := statusErr(status); err != nil {
			return nil, fmt.Errorf("hf tree %s: %w", repo, err)
		}
		var page []TreeEntry
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("hf tree %s: decode: %w", repo, err)
		}
		out = append(out, page...)
		if next, err = h.nextLink(hdr); err != nil {
			return nil, fmt.Errorf("hf tree %s: %w", repo, err)
		}
	}
	return out, nil
}

// Card reads the model card (README.md) at sha. A gated repo answers ErrGated.
func (h *HF) Card(ctx context.Context, repo, sha string) (string, error) {
	return h.rawFile(ctx, repo, sha, "README.md", maxCardBytes)
}

// File reads a small text file (a LICENSE) at sha.
func (h *HF) File(ctx context.Context, repo, sha, path string) (string, error) {
	if strings.Contains(path, "..") || strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("hf file %q: invalid path", path)
	}
	return h.rawFile(ctx, repo, sha, path, maxCardBytes)
}

// RawURL is the pinned public URL of a file at a commit.
func (h *HF) RawURL(repo, sha, path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return h.base + "/" + repo + "/raw/" + sha + "/" + strings.Join(parts, "/")
}

func (h *HF) rawFile(ctx context.Context, repo, sha, path string, limit int64) (string, error) {
	if !ValidRepoID(repo) || !shaRE.MatchString(sha) {
		return "", fmt.Errorf("hf %s %s@%s: invalid repo or sha", path, repo, sha)
	}
	body, status, _, err := h.f.get(ctx, h.RawURL(repo, sha, path), limit)
	if err != nil {
		return "", fmt.Errorf("hf %s %s: %w", path, repo, err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "", fmt.Errorf("hf %s %s: %w", path, repo, ErrGated)
	}
	if err := statusErr(status); err != nil {
		return "", fmt.Errorf("hf %s %s: %w", path, repo, err)
	}
	return string(body), nil
}

// List returns one page of a search and the next page's URL ("" at the end). Pass "" as
// cursor for the first page.
func (h *HF) List(ctx context.Context, q ListQuery, cursor string) ([]ListItem, string, error) {
	page := cursor
	if page == "" {
		v := url.Values{}
		if q.PipelineTag != "" {
			v.Set("pipeline_tag", q.PipelineTag)
		}
		if q.Author != "" {
			v.Set("author", q.Author)
		}
		if q.PipelineTag == "" && q.Author == "" {
			return nil, "", errors.New("hf list: a pipeline tag or an author is required")
		}
		size := q.PageSize
		if size <= 0 || size > 100 {
			size = 50
		}
		v.Set("sort", "lastModified")
		v.Set("direction", "-1")
		v.Set("limit", strconv.Itoa(size))
		for _, e := range []string{"sha", "lastModified", "pipeline_tag"} {
			v.Add("expand[]", e)
		}
		page = h.base + "/api/models?" + v.Encode()
	} else if !h.sameHost(page) {
		return nil, "", errors.New("hf list: cursor is not a Hub URL")
	}
	body, status, hdr, err := h.f.get(ctx, page, maxJSONBytes)
	if err != nil {
		return nil, "", fmt.Errorf("hf list: %w", err)
	}
	if err := statusErr(status); err != nil {
		return nil, "", fmt.Errorf("hf list: %w", err)
	}
	var items []ListItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, "", fmt.Errorf("hf list: decode: %w", err)
	}
	next, err := h.nextLink(hdr)
	if err != nil {
		return nil, "", fmt.Errorf("hf list: %w", err)
	}
	return items, next, nil
}

var linkNextRE = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextLink returns the rel="next" URL, refusing one on another host.
func (h *HF) nextLink(hdr http.Header) (string, error) {
	m := linkNextRE.FindStringSubmatch(hdr.Get("Link"))
	if m == nil {
		return "", nil
	}
	if !h.sameHost(m[1]) {
		return "", errors.New("pagination link points off the Hub")
	}
	return m[1], nil
}

func (h *HF) sameHost(raw string) bool {
	u, err := url.Parse(raw)
	b, berr := url.Parse(h.base)
	return err == nil && berr == nil && u.Scheme == b.Scheme && u.Host == b.Host
}

func (h *HF) getJSON(ctx context.Context, rawURL string, out any) error {
	body, status, _, err := h.f.get(ctx, rawURL, maxJSONBytes)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return ErrGated
	}
	if err := statusErr(status); err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

func statusErr(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusNotFound:
		return ErrNotFound
	default:
		return fmt.Errorf("HTTP %d", status)
	}
}
