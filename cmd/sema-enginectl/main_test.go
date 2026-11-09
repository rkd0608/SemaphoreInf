package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type fakeRestarter struct {
	count int
	fail  error
}

func (f *fakeRestarter) Restart(context.Context) error {
	if f.fail != nil {
		return f.fail
	}
	f.count++
	return nil
}
func (f *fakeRestarter) Restarts() int            { return f.count }
func (f *fakeRestarter) Baseline() map[string]int { return map[string]int{"0": 4} }

const token = "0123456789abcdef0123456789abcdef"

func call(t *testing.T, h http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRestartEndpointRequiresTheTokenAndReportsFailure(t *testing.T) {
	fake := &fakeRestarter{}
	h := handler(fake, token)
	if rec := call(t, h, "POST", "/restart", "wrong"); rec.Code != http.StatusUnauthorized || fake.count != 0 {
		t.Fatalf("unauthorized restart ran: %d", rec.Code)
	}
	if rec := call(t, h, "POST", "/restart", token); rec.Code != http.StatusOK || fake.count != 1 {
		t.Fatalf("restart failed: %d %s", rec.Code, rec.Body)
	}
	fake.fail = errors.New("device memory did not return to baseline")
	rec := call(t, h, "POST", "/restart", token)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "baseline") {
		t.Fatalf("failed restart not reported: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "GET", "/status", token); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"restarts":1`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
}

func TestServeRefusesWeakTokensAndNonLoopbackControl(t *testing.T) {
	dir := t.TempDir()
	plan := dir + "/launch.json"
	body := `{"argv":["sleep","1"],"env":[],"health_url":"http://127.0.0.1:1/health","gpus":["0"],` +
		`"startup_timeout_s":1,"baseline_tolerance_mib":0,"baseline_wait_s":0,"release_mode":"process_restart"}`
	if err := os.WriteFile(plan, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"validate", "--launch", plan}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_ENGINECTL_TOKEN", "short")
	if err := run([]string{"serve", "--launch", plan}); err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Fatalf("weak token accepted: %v", err)
	}
	t.Setenv("SEMA_ENGINECTL_TOKEN", token)
	if err := run([]string{"serve", "--launch", plan, "--control", "0.0.0.0:8098"}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback control accepted: %v", err)
	}
}
