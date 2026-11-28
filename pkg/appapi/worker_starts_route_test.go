package appapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type startsStore struct {
	workerEnrollmentStore
}

func (startsStore) PreparedWorkerStarts(_ context.Context, id string) (map[string][]appdir.ReplicaStart, error) {
	if id != "alloc-1" {
		return nil, appdir.ErrNotFound
	}
	seconds := 1.5
	return map[string][]appdir.ReplicaStart{"r1": {{
		Kind: appdir.StartRecycle, Generation: 2, Outcome: appdir.StateReady,
		Steps: []appdir.StartStep{{Name: "app_stop", Seconds: &seconds}},
	}}}, nil
}

// Plan 24 B1: the operator reads every recorded start, recycle steps included.
func TestOperatorReadsEveryReplicaStartOfAnAllocation(t *testing.T) {
	admin := strings.Repeat("a", 32)
	s := &Server{adminToken: admin, workerIdentity: &bindingVerifier{}, log: slog.Default()}
	mux := http.NewServeMux()
	s.workerEnrollmentRoutes(mux, startsStore{})
	get := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := get("/v1/worker-enrollment/alloc-1/starts", "sk_not_the_operator_xxxxxxxxxxxxxxxx"); w.Code != http.StatusUnauthorized {
		t.Fatalf("non-operator read: %d", w.Code)
	}
	w := get("/v1/worker-enrollment/alloc-1/starts", admin)
	var env struct {
		Data map[string][]appdir.ReplicaStart `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &env) != nil || len(env.Data["r1"]) != 1 ||
		env.Data["r1"][0].Steps[0].Name != "app_stop" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("starts read: %d %s", w.Code, w.Body.String())
	}
	if w := get("/v1/worker-enrollment/alloc-gone/starts", admin); w.Code != http.StatusNotFound {
		t.Fatalf("unknown allocation: %d", w.Code)
	}
}
