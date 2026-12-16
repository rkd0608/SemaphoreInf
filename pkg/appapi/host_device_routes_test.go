package appapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type deviceHealthFake struct {
	Store
	calls              int
	host, uuid, op, rs string
	err                error
}

func (f *deviceHealthFake) UnhealthyHostDevices(context.Context) ([]appdir.HostDeviceHealth, error) {
	f.calls++
	return []appdir.HostDeviceHealth{{Host: "host-a", UUID: "GPU-1", Health: "quarantined", Reason: "xid_79", Events: []appdir.HostDeviceEvent{}}}, nil
}

func (f *deviceHealthFake) RequestHostDeviceClear(_ context.Context, host, uuid, operator, reason string) (appdir.HostDeviceHealth, error) {
	f.calls++
	f.host, f.uuid, f.op, f.rs = host, uuid, operator, reason
	return appdir.HostDeviceHealth{Host: host, UUID: uuid, Health: "clearing"}, f.err
}

// Plan 38 M7: only the operator credential lists GPUs out of service or asks to return one,
// and each refusal is a clear status.
func TestOperatorGPUClearRoutes(t *testing.T) {
	f := &deviceHealthFake{}
	admin := strings.Repeat("a", 32)
	s, err := New(f, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	call := func(method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const clear = "/v1/operator/hosts/host-a/gpus/GPU-1/clear"
	const body = `{"operator":"rakshit","reason":"GPU reset and diagnostics passed"}`
	for _, key := range []string{"", "org-user-key", strings.Repeat("b", 32)} {
		if w := call("GET", "/v1/operator/gpu-devices", key, ""); w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("list", key, w.Code)
		}
		if w := call("POST", clear, key, body); w.Code != http.StatusUnauthorized {
			t.Fatal("clear", key, w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatal("an unauthenticated call reached the directory")
	}
	if w := call("GET", "/v1/operator/gpu-devices", admin, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"reason":"xid_79"`) {
		t.Fatal("list", w.Code, w.Body.String())
	}
	w := call("POST", clear, admin, body)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"health":"clearing"`) || w.Header().Get("X-Request-ID") == "" {
		t.Fatal("clear", w.Code, w.Body.String())
	}
	if f.host != "host-a" || f.uuid != "GPU-1" || f.op != "rakshit" || f.rs != "GPU reset and diagnostics passed" {
		t.Fatal("clear passed", f.host, f.uuid, f.op, f.rs)
	}
	if w := call("POST", clear, admin, `{"operator":`); w.Code != http.StatusBadRequest {
		t.Fatal("malformed body", w.Code)
	}
	for err, code := range map[error]int{appdir.ErrInvalid: 400, appdir.ErrNotFound: 404, appdir.ErrStateConflict: 409} {
		f.err = err
		if w := call("POST", clear, admin, body); w.Code != code {
			t.Fatal(err, w.Code)
		}
	}
}
