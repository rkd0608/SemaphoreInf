package appapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeWorkerActions struct {
	got []string
	err error
}

func (f *fakeWorkerActions) note(parts ...string) { f.got = append(f.got, strings.Join(parts, "|")) }

func (f *fakeWorkerActions) DrainOrgWorker(_ context.Context, token, org, app, worker string) (appdir.WorkerRelease, error) {
	f.note("drain", org, app, worker)
	if f.err != nil {
		return appdir.WorkerRelease{}, f.err
	}
	return appdir.WorkerRelease{Allocation: worker, RequestedAt: time.Unix(1, 0).UTC()}, nil
}

func (f *fakeWorkerActions) ReplaceOrgWorker(_ context.Context, token, org, app, worker string, _ bool) (appdir.WorkerReplacement, error) {
	f.note("replace", org, app, worker)
	if f.err != nil {
		return appdir.WorkerReplacement{}, f.err
	}
	return appdir.WorkerReplacement{ID: "rpl_1", Worker: worker, App: app, Revision: "rev_1", State: "pending"}, nil
}

func (f *fakeWorkerActions) OrgWorkerReplacement(_ context.Context, token, org, app, worker string) (appdir.WorkerReplacement, error) {
	f.note("replacement", org, app, worker)
	if f.err != nil {
		return appdir.WorkerReplacement{}, f.err
	}
	return appdir.WorkerReplacement{ID: "rpl_1", Worker: worker, App: app, State: "done"}, nil
}

func workerActionHandler(t *testing.T, store workerActionStore) http.Handler {
	t.Helper()
	srv, err := New(&fakeStore{}, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv.workerActionRoutes(mux, store)
	return mux
}

func TestWorkerActionRoutes(t *testing.T) {
	store := &fakeWorkerActions{}
	h := workerActionHandler(t, store)
	for _, c := range []struct {
		method, path string
		want         int
		got          string
	}{
		{http.MethodPost, "/v1/orgs/o1/workers/w-1/drain?app=voice", 202, "drain|o1|voice|w-1"},
		{http.MethodPost, "/v1/orgs/o1/workers/w-1/replace?app=voice", 202, "replace|o1|voice|w-1"},
		{http.MethodGet, "/v1/orgs/o1/workers/w-1/replacement", 200, "replacement|o1||w-1"},
		{http.MethodPost, "/v1/orgs/o1/workers/w-1/drain?app=a&app=b", 400, ""},
		{http.MethodPost, "/v1/orgs/o1/workers/w-1/drain?extra=1", 400, ""},
	} {
		store.got = nil
		code, _, raw := call(t, h, c.method, c.path, "tok", nil)
		if code != c.want {
			t.Errorf("%s %s: %d want %d: %s", c.method, c.path, code, c.want, raw)
		}
		if got := strings.Join(store.got, ","); got != c.got {
			t.Errorf("%s %s reached the store as %q, want %q", c.method, c.path, got, c.got)
		}
	}
}

func TestWorkerActionRoutesMapStoreErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{appdir.ErrNotFound, http.StatusNotFound},
		{appdir.ErrStateConflict, http.StatusConflict},
		{appdir.ErrForbidden, http.StatusForbidden},
	} {
		h := workerActionHandler(t, &fakeWorkerActions{err: c.err})
		if code, _, raw := call(t, h, http.MethodPost, "/v1/orgs/o1/workers/w-1/drain", "tok", nil); code != c.want {
			t.Fatalf("%v: %d want %d: %s", c.err, code, c.want, raw)
		}
	}
}
