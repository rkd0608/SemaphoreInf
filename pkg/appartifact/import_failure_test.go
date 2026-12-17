package appartifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Each way a public source can fail reaches the job as its own customer-readable code.
func TestPublicImportFailuresAreClassified(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		length   int64
		encoding string
		netErr   error
		want     string
	}{
		{name: "not found", status: 404, body: "", length: 0, want: ImportSourceNotFound},
		{name: "gone", status: 410, body: "", length: 0, want: ImportSourceNotFound},
		{name: "unauthorized", status: 401, body: "", length: 0, want: ImportSourceUnauthorized},
		{name: "forbidden", status: 403, body: "", length: 0, want: ImportSourceUnauthorized},
		{name: "server error", status: 502, body: "", length: 0, want: ImportSourceError},
		{name: "encoded", status: 200, body: "good!", length: 5, encoding: "gzip", want: ImportSourceError},
		{name: "corrupt", status: 200, body: "wrong", length: 5, want: ImportChecksumMismatch},
		{name: "short", status: 200, body: "goo", length: -1, want: ImportChecksumMismatch},
		{name: "length header", status: 200, body: "good!!", length: 6, want: ImportChecksumMismatch},
		{name: "network", netErr: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused to secret-host")}, want: ImportSourceUnreachable},
		{name: "timeout", netErr: context.DeadlineExceeded, want: ImportTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := importStore(t)
			spec := importSpec(t, map[string]string{"file": "good!"})
			p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
			p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
				if tc.netErr != nil {
					return nil, tc.netErr
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Encoding": {tc.encoding}}, Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: tc.length, Request: r}, nil
			})
			_, _, err := s.PreparePublic(t.Context(), "org_"+strings.Repeat("1", 64), spec, map[string]string{"file": "https://models.example/file"}, p)
			if !errors.Is(err, ErrPublicImport) {
				t.Fatalf("not a public import error: %v", err)
			}
			if got := ClassifyImportFailure(err); got != tc.want {
				t.Fatalf("classified %q, want %q (%v)", got, tc.want, err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaks transport detail: %v", err)
			}
		})
	}
}

func TestPublicImportRedirectRefusalIsClassified(t *testing.T) {
	s := importStore(t)
	spec := importSpec(t, map[string]string{"file": "data"})
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://other.example/x"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	_, _, err := s.PreparePublic(t.Context(), "org_"+strings.Repeat("1", 64), spec, map[string]string{"file": "https://models.example/file"}, p)
	if got := ClassifyImportFailure(err); got != ImportSourceRefused {
		t.Fatalf("classified %q (%v)", got, err)
	}
}

func TestClassifyImportFailureStorageAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{ErrStorageInventory, ImportStorageInventory},
		{fmt.Errorf("publish: %w", ErrStorageInventory), ImportStorageInventory},
		{ErrStorageQuota, ImportStorageQuota},
		{errors.Join(fmt.Errorf("put: %w", ErrStorageQuota), context.Canceled), ImportStorageQuota},
		{ErrObjectUploadIntegrity, ImportChecksumMismatch},
		{ErrArtifactIntegrity, ImportChecksumMismatch},
		{context.DeadlineExceeded, ImportTimeout},
		{ErrPublicImport, ImportFailed},
		{errors.New("s3: AccessDenied on bucket sema-artifacts-prod"), ImportFailed},
	} {
		if got := ClassifyImportFailure(tc.err); got != tc.want {
			t.Errorf("%v: got %q want %q", tc.err, got, tc.want)
		}
	}
}

// Every code a job can carry has a catalog entry, and no entry names infrastructure.
func TestImportFailureCatalogIsCompleteAndSafe(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z][a-z_]*[a-z]$`)
	leaky := regexp.MustCompile(`(?i)s3|bucket|amazonaws|nebius|\.internal|eu-north|arn:|cloudwatch`)
	seen := map[string]bool{}
	for _, f := range ImportFailures {
		if seen[f.Code] || !valid.MatchString(f.Code) || f.Meaning == "" || f.Docs() != "errors#"+f.Code {
			t.Errorf("bad or duplicate entry %+v", f)
		}
		seen[f.Code] = true
		if leaky.MatchString(f.Meaning) || leaky.MatchString(f.Fix) {
			t.Errorf("%s names infrastructure: %q %q", f.Code, f.Meaning, f.Fix)
		}
	}
	for _, code := range []string{ImportFailed, ImportStorageInventory, ImportStorageQuota, ImportSourceNotFound,
		ImportSourceUnauthorized, ImportSourceRefused, ImportSourceError, ImportSourceUnreachable, ImportTimeout,
		ImportChecksumMismatch, ImportScratchUnavailable, ImportScopeChanged, ImportExpired} {
		if _, ok := LookupImportFailure(code); !ok {
			t.Errorf("%s has no catalog entry", code)
		}
	}
	if _, ok := LookupImportFailure("made_up"); ok {
		t.Error("unknown code found")
	}
}
