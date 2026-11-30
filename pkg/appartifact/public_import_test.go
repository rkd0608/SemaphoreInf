package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type publicRoundTrip func(*http.Request) (*http.Response, error)

func (f publicRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func importSpec(t *testing.T, contents map[string]string) appspec.Spec {
	t.Helper()
	s, e := appspec.Load("../../apps/examples/echo.json")
	if e != nil {
		t.Fatal(e)
	}
	s.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot}
	for path, data := range contents {
		s.Artifacts.Files = append(s.Artifacts.Files, appspec.ArtifactFile{Path: path, Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(data)))})
	}
	*s.Artifacts = s.Artifacts.Canonical()
	return s
}
func importStore(t *testing.T) *LocalStore {
	t.Helper()
	root := filepath.Join(t.TempDir(), "store")
	if e := os.Mkdir(root, 0o700); e != nil {
		t.Fatal(e)
	}
	s, e := OpenLocal(root)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func TestPublicImportRetryIdentityAndTenantIsolation(t *testing.T) {
	s := importStore(t)
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	contents := map[string]string{"a": "weights", "b": "config"}
	spec := importSpec(t, contents)
	sources := map[string]string{"a": "https://models.example/a", "b": "https://models.example/b"}
	hits := map[string]int{}
	fail := true
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		hits[key]++
		if key == "b" && fail {
			return nil, errors.New("interrupted secret URL must not escape")
		}
		data := contents[key]
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data)), Request: r}, nil
	})
	org := "org_" + strings.Repeat("1", 64)
	if _, _, err := s.PreparePublic(t.Context(), org, spec, sources, p); !errors.Is(err, ErrPublicImport) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failure: %v", err)
	}
	if _, err := s.Verify(t.Context(), org, spec); err == nil {
		t.Fatal("partial publication")
	}
	fail = false
	id, report, err := s.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.Reused != 1 || report.Downloaded != 1 || hits["a"] != 1 {
		t.Fatalf("retry %s %+v %v hits %v", id, report, err, hits)
	}
	expected, _ := spec.Artifacts.Digest()
	if id != expected {
		t.Fatal("identity differs")
	}
	// An equivalent local upload has the same manifest ID and can use the same bundle.
	status, err := s.StartUpload(t.Context(), org, spec.Name, *spec.Artifacts)
	if err != nil || !status.Complete || status.ID != id {
		t.Fatalf("local upload: %+v %v", status, err)
	}
	other := "org_" + strings.Repeat("2", 64)
	if _, err := s.Verify(t.Context(), other, spec); err == nil {
		t.Fatal("foreign bundle visible")
	}
	_, report, err = s.PreparePublic(t.Context(), other, spec, sources, p)
	if err != nil || report.Reused != 0 || report.Downloaded != 2 {
		t.Fatalf("tenant reuse %+v %v", report, err)
	}
	// Only the changed file transfers in a new manifest.
	contents["b"] = "new config"
	spec = importSpec(t, contents)
	_, report, err = s.PreparePublic(t.Context(), org, spec, sources, p)
	if err != nil || report.Reused != 1 || report.Downloaded != 1 {
		t.Fatalf("changed %+v %v", report, err)
	}
}
func TestPublicImportRejectsInvalidBytesAndResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body, encoding string
		status               int
		length               int64
	}{
		{"corrupt", "wrong", "", 200, 5}, {"short", "goo", "", 200, -1}, {"oversize", "good!!", "", 200, -1}, {"encoded", "good!", "gzip", 200, 5}, {"status", "good!", "", 403, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := importStore(t)
			spec := importSpec(t, map[string]string{"file": "good!"})
			p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
			p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Encoding": {tc.encoding}}, Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: tc.length, Request: r}, nil
			})
			org := "org_" + strings.Repeat("1", 64)
			if _, _, err := s.PreparePublic(t.Context(), org, spec, map[string]string{"file": "https://models.example/file"}, p); !errors.Is(err, ErrPublicImport) {
				t.Fatal(err)
			}
			if _, err := s.Verify(t.Context(), org, spec); err == nil {
				t.Fatal("bad bytes published")
			}
		})
	}
}
func TestPublicImportURLRedirectAndAddressPolicy(t *testing.T) {
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	for _, raw := range []string{"http://models.example/a", "https://models.example:444/a", "https://user:pass@models.example/a", "https://other.example/a", "https://models.example/a#fragment", "https://127.0.0.1/a"} {
		u, _ := url.Parse(raw)
		if p.validURL(u) {
			t.Fatal(raw)
		}
		req := &http.Request{URL: u}
		if p.client.CheckRedirect(req, []*http.Request{{}}) == nil {
			t.Fatalf("redirect accepted %s", raw)
		}
	}
	for _, ip := range []string{"0.0.0.0", "127.0.0.1", "10.1.1.1", "169.254.169.254", "100.100.100.200", "192.0.2.1", "198.19.1.1", "224.0.0.1", "255.255.255.255", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2001:db8::1", "2002:7f00:1::1"} {
		if publicImportIP(netip.MustParseAddr(ip)) {
			t.Fatal(ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicImportIP(netip.MustParseAddr(ip)) {
			t.Fatal(ip)
		}
	}
	// Exercise the production dialer: even an operator allowlist cannot admit loopback.
	local, _ := NewPublicImporter([]string{"127.0.0.1"}, time.Second)
	tr := local.client.Transport.(*http.Transport)
	if c, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:443"); err == nil {
		c.Close()
		t.Fatal("dialed loopback")
	}
	if tr.Proxy != nil || !tr.DisableCompression {
		t.Fatal("proxy/compression enabled")
	}
}
func TestPublicImportRejectsSourceQueriesAndCancellation(t *testing.T) {
	s := importStore(t)
	spec := importSpec(t, map[string]string{"file": "data"})
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() })
	org := "org_" + strings.Repeat("1", 64)
	if _, _, err := s.PreparePublic(t.Context(), org, spec, map[string]string{"file": "https://models.example/file?token=secret"}, p); !errors.Is(err, ErrPublicImport) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.PreparePublic(ctx, org, spec, map[string]string{"file": "https://models.example/file"}, p); err == nil {
		t.Fatal("cancel accepted")
	}
}

func TestPublicImportRedirectNeverContactsUnapprovedHost(t *testing.T) {
	s := importStore(t)
	spec := importSpec(t, map[string]string{"file": "data"})
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	calls := 0
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://169.254.169.254/latest?secret=hidden"}}, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0, Request: r}, nil
	})
	_, _, err := s.PreparePublic(t.Context(), "org_"+strings.Repeat("1", 64), spec, map[string]string{"file": "https://models.example/file"}, p)
	if !errors.Is(err, ErrPublicImport) || calls != 1 || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestPublicImportExistingBundleIsReusedWithoutNetwork(t *testing.T) {
	s := importStore(t)
	spec := importSpec(t, map[string]string{"file": "data"})
	org := "org_" + strings.Repeat("1", 64)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := s.Prepare(t.Context(), org, spec, source)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		t.Fatal("network used for verified bundle")
		return nil, ErrPublicImport
	})
	got, report, err := s.PreparePublic(t.Context(), org, spec, map[string]string{"file": "https://models.example/file"}, p)
	if err != nil || got != want || report.Reused != 1 || report.ReusedBytes != 4 || report.Downloaded != 0 {
		t.Fatalf("%s %+v %v", got, report, err)
	}
}

func TestPublicImporterRequiresBoundedOperatorConfiguration(t *testing.T) {
	for _, hosts := range [][]string{nil, {""}, {"Models.example"}, {"models.example:443"}, {"user@models.example"}, {"models.example/path"}, {"models.example."}} {
		if _, err := NewPublicImporter(hosts, time.Minute); err == nil {
			t.Fatalf("accepted %v", hosts)
		}
	}
	for _, timeout := range []time.Duration{0, -time.Second, 3 * time.Hour} {
		if _, err := NewPublicImporter([]string{"models.example"}, timeout); err == nil {
			t.Fatal(timeout)
		}
	}
}
