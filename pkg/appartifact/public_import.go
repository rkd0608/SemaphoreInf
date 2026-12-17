package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var ErrPublicImport = errors.New("public artifact import refused or failed")

// PublicImporter fetches pinned bytes from operator-approved public origins. It is
// a preparation primitive, not an authenticated API or a source revision resolver.
type PublicImporter struct {
	hosts   map[string]bool
	client  *http.Client
	timeout time.Duration
}

func NewPublicImporter(hosts []string, timeout time.Duration) (*PublicImporter, error) {
	if len(hosts) == 0 || timeout <= 0 || timeout > 2*time.Hour {
		return nil, ErrPublicImport
	}
	p := &PublicImporter{hosts: map[string]bool{}, timeout: timeout}
	for _, host := range hosts {
		u, err := url.Parse("https://" + host)
		if err != nil || host == "" || host != strings.ToLower(host) || u.Hostname() != host || strings.HasSuffix(host, ".") || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, ErrPublicImport
		}
		p.hosts[host] = true
	}
	tr := &http.Transport{Proxy: nil, DisableCompression: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10, DisableKeepAlives: true}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil || port != "443" || !p.hosts[host] {
			return nil, ErrImportSourceRefused
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, ErrImportSourceUnreachable
		}
		for _, ip := range ips {
			if !publicImportIP(ip) {
				return nil, ErrImportSourceRefused
			}
		}
		d := net.Dialer{Timeout: 10 * time.Second}
		// Dial numeric addresses, so DNS cannot change between validation and connect.
		for _, ip := range ips {
			c, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return c, nil
			}
		}
		return nil, ErrImportSourceUnreachable
	}
	p.client = &http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !p.validURL(r.URL) {
			return ErrImportSourceRefused
		}
		return nil
	}}
	return p, nil
}

func (p *PublicImporter) validURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && p.hosts[u.Hostname()] && (u.Port() == "" || u.Port() == "443") && u.Fragment == "" && u.Opaque == ""
}

// Block special-use ranges in addition to netip's private/loopback/link-local tests.
var importDeniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicImportIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range importDeniedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// PreparePublic shares the existing verified bundle identity and organization blob
// cache. Only fully verified files survive failed attempts; no partial bundle publishes.
func (s *LocalStore) PreparePublic(ctx context.Context, org string, spec appspec.Spec, sources map[string]string, p *PublicImporter) (string, PrepareReport, error) {
	var report PrepareReport
	if spec.Artifacts == nil || p == nil || p.validateSources(*spec.Artifacts, sources) != nil {
		return "", report, ErrPublicImport
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	populated := false
	id, err := s.prepare(ctx, org, spec, func(payload string, files []appspec.ArtifactFile) error {
		populated = true
		b, err := s.blobs(org)
		if err != nil {
			return err
		}
		for _, f := range files {
			reused, err := b.reuse(ctx, payload, f)
			if err != nil {
				return err
			}
			if reused {
				report.Reused++
				report.ReusedBytes += f.Size
				continue
			}
			if err := p.fetch(ctx, payload, f, sources[f.Path]); err != nil {
				return err
			}
			if err := b.keep(payload, f); err != nil {
				return err
			}
			report.Downloaded++
			report.DownloadedBytes += f.Size
		}
		return nil
	})
	if err == nil && !populated {
		for _, f := range spec.Artifacts.Files {
			report.Reused++
			report.ReusedBytes += f.Size
		}
	}
	return id, report, err
}

func (p *PublicImporter) fetch(ctx context.Context, payload string, f appspec.ArtifactFile, source string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return ErrPublicImport
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := p.client.Do(req)
	if err != nil {
		return transportFailure(ctx, err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return ErrImportSourceNotFound
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return ErrImportSourceUnauthorized
	case res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" && res.Header.Get("Content-Encoding") != "identity":
		return ErrImportSourceError
	case res.ContentLength >= 0 && res.ContentLength != f.Size:
		return ErrImportChecksum
	}
	name := filepath.Join(payload, filepath.FromSlash(f.Path))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(res.Body, f.Size+1))
	closeErr := out.Close()
	switch {
	case copyErr != nil:
		return transportFailure(ctx, copyErr)
	case ctx.Err() != nil:
		return transportFailure(ctx, ctx.Err())
	case closeErr != nil:
		return ErrPublicImport
	case n != f.Size || "sha256:"+fmt.Sprintf("%x", h.Sum(nil)) != f.SHA256:
		return ErrImportChecksum
	}
	return os.Chmod(name, 0o444)
}

func (p *PublicImporter) validateSources(manifest appspec.ArtifactManifest, sources map[string]string) error {
	if manifest.Validate() != nil || len(sources) != len(manifest.Files) {
		return ErrPublicImport
	}
	for _, f := range manifest.Files {
		u, err := url.Parse(sources[f.Path])
		if err != nil || !p.validURL(u) || u.RawQuery != "" || u.ForceQuery {
			return ErrPublicImport
		}
	}
	return nil
}

// Validate checks a request against the operator's source policy without networking.
func (p *PublicImporter) Validate(manifest appspec.ArtifactManifest, sources map[string]string) error {
	if p == nil {
		return ErrPublicImport
	}
	return p.validateSources(manifest, sources)
}
