package appapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestErrorCodesAreUniqueAndDocumented(t *testing.T) {
	seen := map[string]bool{}
	valid := regexp.MustCompile(`^[a-z][a-z_]*[a-z]$`)
	for _, code := range ErrorCodes {
		if seen[code.Code] || !valid.MatchString(code.Code) || code.Meaning == "" || code.Status < 400 {
			t.Errorf("bad or duplicate code %+v", code)
		}
		seen[code.Code] = true
		if code.Docs() != "errors#"+code.Code {
			t.Errorf("docs slug %q", code.Docs())
		}
	}
	for status, code := range statusCodes {
		if code.Status != status || !seen[code.Code] {
			t.Errorf("status %d maps to %+v", status, code)
		}
	}
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) envelope {
	t.Helper()
	var body envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestReplyCarriesCodeOnlyOnErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	reply(rec, http.StatusOK, map[string]int{"n": 1}, "")
	if body := decodeEnvelope(t, rec); !body.OK || body.Code != "" || body.Docs != "" {
		t.Fatalf("success envelope %+v", body)
	}
	for status, want := range map[int]string{400: "invalid_request", 401: "unauthenticated", 404: "not_found", 409: "conflict", 418: "invalid_request", 502: "internal", 503: "unavailable"} {
		rec := httptest.NewRecorder()
		reply(rec, status, nil, "nope")
		body := decodeEnvelope(t, rec)
		if rec.Code != status || body.OK || body.Error != "nope" || body.Code != want || body.Docs != "errors#"+want {
			t.Errorf("status %d: %d %+v, want code %s", status, rec.Code, body, want)
		}
	}
}

// The organization errors the CLI explains each have their own code.
func TestOrgReplySpecificCodes(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{appdir.ErrUnauthorized, 401, "unauthenticated"},
		{appdir.ErrForbidden, 403, "forbidden"},
		{appdir.ErrNotFound, 404, "not_found"},
		{appdir.ErrOrgStageRequired, 409, "stage_required"},
		{appdir.ErrCandidateUnready, 409, "candidate_unready"},
		{appdir.ErrRevisionSecretsUnavailable, 409, "secret_unavailable"},
		{appdir.ErrSuspensionPending, 409, "suspension_pending"},
		{appdir.ErrStagedDeploymentQuota, 429, "staged_deployment_limit"},
		{appdir.ErrInsufficientCredit, 402, "insufficient_credit"},
		{appdir.ErrSpendLimitReached, 402, "spend_limit_reached"},
		{fmt.Errorf("wrapped: %w", appdir.ErrOrgStageRequired), 409, "stage_required"},
		{&appdir.ImageCUDAError{}, 422, "image_cuda_incompatible"},
	} {
		rec := httptest.NewRecorder()
		s.orgReply(rec, http.StatusOK, nil, tc.err)
		body := decodeEnvelope(t, rec)
		if rec.Code != tc.status || body.Code != tc.code || body.Error == "" {
			t.Errorf("%v: %d %+v, want %d %s", tc.err, rec.Code, body, tc.status, tc.code)
		}
	}
	if errors.Is(nil, appdir.ErrNotFound) {
		t.Fatal("unreachable")
	}
}
