package appapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// copyStore adds the operator allocation reads to the fake store.
type copyStore struct {
	*fakeStore
	copies map[string]*appdir.PlacementArtifact
}

func (copyStore) RequestPreparedWorkerRelease(context.Context, string) (appdir.WorkerRelease, error) {
	return appdir.WorkerRelease{}, appdir.ErrNotFound
}

func (copyStore) PreparedWorkerStatus(context.Context, string) (appdir.PreparedWorkerStatus, error) {
	return appdir.PreparedWorkerStatus{}, appdir.ErrNotFound
}

func (c copyStore) WorkerPlacementCopy(_ context.Context, allocation string) (string, *appdir.PlacementArtifact, error) {
	switch allocation {
	case "alloc-nebius":
		return "nebius-cpu", c.copies[allocation], nil
	case "alloc-aws":
		return "", nil, nil
	}
	return "", nil, appdir.ErrNotFound
}

// R6 MC-05: the operator reads which placement copy a fleet worker runs from.
func TestOperatorReadsAWorkersPlacementCopy(t *testing.T) {
	copied := &appdir.PlacementArtifact{
		RevisionID: "rev-1", Placement: "nebius-cpu", Provider: "nebius",
		ImageDigest: "sha256:abc", ImageRef: "cr.us-north1.nebius.cloud/r/apps@sha256:abc",
	}
	store := copyStore{
		fakeStore: &fakeStore{keys: map[string]string{}, apps: map[string]appdir.AppRecord{}},
		copies:    map[string]*appdir.PlacementArtifact{"alloc-nebius": copied},
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	const path = "/v1/operator/allocations/alloc-nebius/placement-copy"
	if code, _, _ := call(t, h, http.MethodGet, path, "sk_tenant_not_the_operator_xxxxxxxx", nil); code != http.StatusUnauthorized {
		t.Fatalf("non-operator read: %d", code)
	}
	code, _, body := call(t, h, http.MethodGet, path, admin, nil)
	var got struct {
		Data struct {
			Placement string                    `json:"placement"`
			Copy      *appdir.PlacementArtifact `json:"copy"`
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil ||
		got.Data.Placement != "nebius-cpu" || got.Data.Copy == nil || got.Data.Copy.ImageRef != copied.ImageRef {
		t.Fatalf("placement copy read: %d %s", code, body)
	}
	code, _, body = call(t, h, http.MethodGet, "/v1/operator/allocations/alloc-aws/placement-copy", admin, nil)
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Data.Placement != "" || got.Data.Copy != nil {
		t.Fatalf("platform-store worker: %d %s", code, body)
	}
	if code, _, _ := call(t, h, http.MethodGet, "/v1/operator/allocations/alloc-gone/placement-copy", admin, nil); code != http.StatusNotFound {
		t.Fatalf("unknown allocation: %d", code)
	}
}
