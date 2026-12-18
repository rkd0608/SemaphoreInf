package appapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeCopyStore struct {
	got appdir.CatalogCopyInput
	out appdir.CatalogCopy
	err error
}

func (f *fakeCopyStore) DeployCatalogCopy(_ context.Context, _, _ string, in appdir.CatalogCopyInput) (appdir.CatalogCopy, error) {
	f.got = in
	return f.out, f.err
}

func TestCatalogDedicatedRoute(t *testing.T) {
	cases := []struct {
		name, body string
		out        appdir.CatalogCopy
		err        error
		status     int
		code       string
	}{
		{"created", `{"ref":"qwen/qwen3-omni","app_name":"lisbon-voice","replicas":1}`, appdir.CatalogCopy{App: "lisbon-voice", Created: true}, nil, 201, ""},
		{"repeat", `{"ref":"qwen/qwen3-omni","app_name":"lisbon-voice","replicas":1}`, appdir.CatalogCopy{App: "lisbon-voice"}, nil, 200, ""},
		{"unknown field", `{"ref":"q/q","app_name":"a","replicas":1,"extra":1}`, appdir.CatalogCopy{}, nil, 400, "invalid_request"},
		{"agreement", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyAgreementRequired, 403, "licence_agreement_required"},
		{"non-commercial", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyNonCommercial, 403, "licence_non_commercial"},
		{"review", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyUnderReview, 403, "licence_under_review"},
		{"name taken", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyNameTaken, 409, "catalog_copy_name_taken"},
		{"strict", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyPayingOnly, 402, "paid_account_required"},
		{"unsupported", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrCatalogCopyUnsupported, 422, "catalog_copy_unsupported"},
		{"missing", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrNotFound, 404, "not_found"},
		{"forbidden", `{"ref":"f/f","app_name":"a","replicas":1}`, appdir.CatalogCopy{}, appdir.ErrForbidden, 403, "forbidden"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := &fakeCopyStore{out: c.out, err: c.err}
			s := &Server{models: &modelAPIs{dedicated: store}}
			mux := http.NewServeMux()
			s.catalogDedicatedRoutes(mux)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/orgs/org_x/apps:from-catalog", strings.NewReader(c.body)))
			var body envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != c.status || body.Code != c.code {
				t.Fatalf("%d %+v, want %d %s", rec.Code, body, c.status, c.code)
			}
			if c.status < 300 && (store.got.App != "lisbon-voice" || store.got.Replicas != 1 || store.got.Ref != "qwen/qwen3-omni") {
				t.Fatalf("input %+v", store.got)
			}
		})
	}
}
