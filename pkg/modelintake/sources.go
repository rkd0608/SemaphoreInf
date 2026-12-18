package modelintake

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/time/rate"
)

// Clients are the public sources the intake reads. Now defaults to time.Now.
type Clients struct {
	HF     *HF
	GitHub *GitHub
	Pages  *Pages
	Now    func() time.Time
}

func (c Clients) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// DefaultGitHubBase is the public GitHub API.
const DefaultGitHubBase = "https://api.github.com"

// GitHub reads repo licences at pinned commits from the public API.
type GitHub struct {
	base string
	f    fetcher
}

// NewGitHub returns a GitHub client. Anonymous reads allow 60 an hour, so the default limiter
// is one a minute with a burst of 10; token (optional, from the process environment) raises
// GitHub's own limit and is sent only to the GitHub API.
func NewGitHub(base string, c *http.Client, l *rate.Limiter, token string) *GitHub {
	if base == "" {
		base = DefaultGitHubBase
	}
	if l == nil {
		l = rate.NewLimiter(rate.Every(time.Minute), 10)
	}
	g := &GitHub{base: strings.TrimRight(base, "/"), f: newFetcher(c, l)}
	g.f.header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		g.f.header.Set("Authorization", "Bearer "+token)
	}
	return g
}

var ghNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_.-]{1,100}$`)

// validGitHubRepo is owner/name with no dot-only segment (which would walk the API path).
func validGitHubRepo(repo string) bool {
	if !ghNameRE.MatchString(repo) {
		return false
	}
	for _, seg := range strings.Split(repo, "/") {
		if strings.Trim(seg, ".") == "" {
			return false
		}
	}
	return true
}

// Commit resolves ref (a branch, tag or "HEAD") of owner/repo to its full commit SHA.
func (g *GitHub) Commit(ctx context.Context, repo, ref string) (string, error) {
	if !validGitHubRepo(repo) || ref == "" || strings.ContainsAny(ref, "?#") {
		return "", fmt.Errorf("github commit %s@%s: invalid repo or ref", repo, ref)
	}
	var out struct {
		SHA string `json:"sha"`
	}
	if err := g.getJSON(ctx, g.base+"/repos/"+repo+"/commits/"+url.PathEscape(ref), &out); err != nil {
		return "", fmt.Errorf("github commit %s@%s: %w", repo, ref, err)
	}
	if !shaRE.MatchString(out.SHA) {
		return "", fmt.Errorf("github commit %s@%s: no full sha", repo, ref)
	}
	return out.SHA, nil
}

// RepoLicence is a repo's licence file at a pinned commit.
type RepoLicence struct {
	Path   string
	SPDX   string // lower case; "" when GitHub does not recognise it
	SHA256 string // of the licence text
	Text   string
}

// Licence reads the licence GitHub detects for repo at the pinned commit sha.
func (g *GitHub) Licence(ctx context.Context, repo, sha string) (RepoLicence, error) {
	if !validGitHubRepo(repo) || !shaRE.MatchString(sha) {
		return RepoLicence{}, fmt.Errorf("github licence %s@%s: invalid repo or sha", repo, sha)
	}
	var out struct {
		Path     string `json:"path"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		License  *struct {
			SPDX string `json:"spdx_id"`
		} `json:"license"`
	}
	if err := g.getJSON(ctx, g.base+"/repos/"+repo+"/license?ref="+sha, &out); err != nil {
		return RepoLicence{}, fmt.Errorf("github licence %s@%s: %w", repo, sha, err)
	}
	if out.Encoding != "base64" {
		return RepoLicence{}, fmt.Errorf("github licence %s@%s: unexpected encoding %q", repo, sha, out.Encoding)
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if err != nil {
		return RepoLicence{}, fmt.Errorf("github licence %s@%s: decode: %w", repo, sha, err)
	}
	l := RepoLicence{Path: out.Path, Text: string(text), SHA256: sha256Hex(text)}
	if out.License != nil && out.License.SPDX != "NOASSERTION" {
		l.SPDX = strings.ToLower(out.License.SPDX)
	}
	if l.SPDX == "" {
		l.SPDX = DetectSPDX(l.Text)
	}
	return l, nil
}

func (g *GitHub) getJSON(ctx context.Context, rawURL string, out any) error {
	body, status, _, err := g.f.get(ctx, rawURL, maxJSONBytes)
	if err != nil {
		return err
	}
	if status == http.StatusForbidden {
		return errors.New("HTTP 403 (anonymous rate limit or access denied)")
	}
	if err := statusErr(status); err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// Pages fetches a lab's licence page over HTTPS for its hash and text.
type Pages struct{ f fetcher }

// NewPages returns a licence-page fetcher (default: one request a second). The URL comes from
// an untrusted model card, so a nil client gets one that dials only public addresses and
// follows only https redirects.
func NewPages(c *http.Client, l *rate.Limiter) *Pages {
	if c == nil {
		c = publicHTTPSClient()
	}
	return &Pages{f: newFetcher(c, l)}
}

// publicHTTPSClient refuses loopback, private, link-local and other non-public addresses
// after name resolution, and any redirect off https.
func publicHTTPSClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("licence page dial %q: %w", address, err)
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !publicAddr(ip) {
			return fmt.Errorf("licence page: refusing non-public address %s", host)
		}
		return nil
	}}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("licence page: too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("licence page: redirect off https")
			}
			return nil
		},
	}
}

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) &&
		!netip.MustParsePrefix("fc00::/7").Contains(ip)
}

// Page is a fetched licence page.
type Page struct {
	URL    string
	SHA256 string // of Text: a page's markup carries per-request tokens, its terms do not
	Bytes  int    // of Text
	Text   string // tags stripped, whitespace collapsed
}

const maxPageBytes = 4 << 20

var (
	scriptRE = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)>`)
	tagRE    = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRE  = regexp.MustCompile(`\s+`)
)

// Fetch reads one https page.
func (p *Pages) Fetch(ctx context.Context, raw string) (Page, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return Page{}, fmt.Errorf("licence page %q: only plain https URLs", raw)
	}
	body, status, _, err := p.f.get(ctx, u.String(), maxPageBytes)
	if err != nil {
		return Page{}, fmt.Errorf("licence page: %w", err)
	}
	if err := statusErr(status); err != nil {
		return Page{}, fmt.Errorf("licence page %s: %w", u.Host, err)
	}
	text := tagRE.ReplaceAllString(scriptRE.ReplaceAllString(string(body), " "), " ")
	text = strings.TrimSpace(spaceRE.ReplaceAllString(html.UnescapeString(text), " "))
	return Page{URL: u.String(), SHA256: sha256Hex([]byte(text)), Bytes: len(text), Text: text}, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DetectSPDX recognises the common permissive and Creative Commons licence texts, or "".
func DetectSPDX(text string) string {
	t := strings.ToLower(spaceRE.ReplaceAllString(text, " "))
	switch {
	case strings.Contains(t, "apache license") && strings.Contains(t, "version 2.0"):
		return "apache-2.0"
	case strings.Contains(t, "permission is hereby granted, free of charge"):
		return "mit"
	case strings.Contains(t, "redistribution and use in source and binary forms"):
		if strings.Contains(t, "neither the name") {
			return "bsd-3-clause"
		}
		return "bsd-2-clause"
	case strings.Contains(t, "attribution-noncommercial"):
		return "cc-by-nc-4.0"
	case strings.Contains(t, "creative commons attribution 4.0") || strings.Contains(t, "attribution 4.0 international"):
		return "cc-by-4.0"
	}
	return ""
}
