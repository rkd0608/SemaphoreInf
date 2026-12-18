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

type fakeFunnel struct {
	got      appdir.FunnelEventInput
	recorded bool
	err      error
}

func (f *fakeFunnel) RecordFunnelEvent(_ context.Context, _, _ string, in appdir.FunnelEventInput) (bool, error) {
	f.got = in
	return f.recorded, f.err
}

func TestConsoleFunnelRoute(t *testing.T) {
	cases := []struct {
		name, body string
		recorded   bool
		err        error
		status     int
	}{
		{"recorded", `{"event":"model_page_view","model":"qwen/qwen3-omni"}`, true, nil, 202},
		{"repeat", `{"event":"model_page_view","model":"qwen/qwen3-omni"}`, false, nil, 202},
		{"extra field", `{"event":"key_created","org":"x"}`, false, nil, 400},
		{"invalid", `{"event":"purchase"}`, false, appdir.ErrFunnelInvalid, 400},
		{"service key", `{"event":"key_created"}`, false, appdir.ErrForbidden, 403},
		{"signed out", `{"event":"key_created"}`, false, appdir.ErrUnauthorized, 401},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := &fakeFunnel{recorded: c.recorded, err: c.err}
			s := &Server{funnel: store}
			mux := http.NewServeMux()
			s.consoleFunnelRoutes(mux)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/orgs/org_x/funnel", strings.NewReader(c.body)))
			if rec.Code != c.status {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if c.status == 202 {
				var body struct {
					Data struct{ Recorded bool } `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Data.Recorded != c.recorded || store.got.Model != "qwen/qwen3-omni" {
					t.Fatalf("%s %v %+v", rec.Body, err, store.got)
				}
			}
		})
	}
}
