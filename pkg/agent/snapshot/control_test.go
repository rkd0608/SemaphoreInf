package snapshot

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeEngine mimics track A's control gate: every control route needs the current bearer
// token; /snapshot/resume applies <dir>/refresh-environment before it answers.
type fakeEngine struct {
	mu       sync.Mutex
	token    string
	dir      string
	resumeAs []string // the token each resume was authorised with
	calls    []string
	// ignoreRefresh models an engine that cannot read refresh-environment (wrong owner).
	ignoreRefresh bool
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, r.URL.Path)
	if r.URL.Path == "/live" || r.URL.Path == "/health" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if len(e.token) < MinControlTokenChars {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(presented), []byte(e.token)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/snapshot/resume" {
		e.resumeAs = append(e.resumeAs, presented)
		if data, err := os.ReadFile(filepath.Join(e.dir, RefreshEnvironmentFile)); err == nil && !e.ignoreRefresh {
			for _, kv := range bytes.Split(data, []byte{0}) {
				if v, ok := strings.CutPrefix(string(kv), ControlTokenEnv+"="); ok {
					e.token = v
				}
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (e *fakeEngine) current() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.token
}

func newToken(t *testing.T) ControlToken {
	t.Helper()
	tok, err := NewControlToken()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestNewControlTokenIsRandomAndNeverPrinted(t *testing.T) {
	a, b := newToken(t), newToken(t)
	if a == b || len(a.Reveal()) != 43 || a.Validate() != nil {
		t.Fatalf("tokens %d chars, equal %v, valid %v", len(a.Reveal()), a == b, a.Validate())
	}
	req := CheckpointRequest{ContainerID: "src", ControlToken: a}
	rreq := RestoreRequest{NewID: "new", ControlToken: a, ControlDir: "/c"}
	js, _ := json.Marshal(rreq)
	for _, out := range []string{fmt.Sprint(a), fmt.Sprintf("%v %+v %#v %v", req, req, req, rreq), string(js)} {
		if strings.Contains(out, a.Reveal()) {
			t.Errorf("token printed: %s", out)
		}
	}
	if a.EnvEntry() != ControlTokenEnv+"="+a.Reveal() {
		t.Error("env entry")
	}
	for _, bad := range []ControlToken{"short", "has a space in it ok", ControlToken(strings.Repeat("x", 15)), "line\nbreak-1234567890"} {
		if bad.Validate() == nil {
			t.Errorf("%q accepted", bad.Reveal())
		}
	}
}

func TestHooksSendTheControlToken(t *testing.T) {
	good := newToken(t)
	engine := &fakeEngine{token: good.Reveal(), dir: t.TempDir()}
	srv := httptest.NewServer(engine)
	defer srv.Close()
	hook := HTTPHook{PauseURL: srv.URL + "/snapshot/prepare", ResumeURL: srv.URL + "/snapshot/resume"}
	ctx := context.Background()

	if err := hook.Pause(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("missing token: %v", err)
	}
	if err := hook.WithControlToken(newToken(t)).Pause(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("wrong token: %v", err)
	}
	bound := hook.WithControlToken(good)
	if err := bound.Pause(ctx); err != nil {
		t.Errorf("pause with the token: %v", err)
	}
	if err := bound.Resume(ctx); err != nil {
		t.Errorf("resume with the token: %v", err)
	}
	disabled := &fakeEngine{dir: t.TempDir()}
	dsrv := httptest.NewServer(disabled)
	defer dsrv.Close()
	if err := (HTTPHook{PauseURL: dsrv.URL + "/snapshot/prepare"}).WithControlToken(good).Pause(ctx); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("engine without a token: %v", err)
	}

	var seen []string
	vsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if r.URL.Path == "/is_sleeping" {
			_, _ = w.Write([]byte(`{"is_sleeping": true}`))
		}
	}))
	defer vsrv.Close()
	if err := (VLLMSleep{BaseURL: vsrv.URL}).WithControlToken(good).Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "Bearer "+good.Reveal() || seen[1] != seen[0] {
		t.Errorf("vLLM hook headers %d", len(seen))
	}
}

// tokenRig is the snapshotter rig with an HTTP engine that enforces the control token.
func tokenRig(t *testing.T) (*rig, *fakeEngine, ControlToken) {
	t.Helper()
	r := newRig(t, GPUModePlugin)
	first := newToken(t)
	engine := &fakeEngine{token: first.Reveal(), dir: t.TempDir()}
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	r.s.Hook = HTTPHook{HookName: "semafore", PauseURL: srv.URL + "/snapshot/prepare", ResumeURL: srv.URL + "/snapshot/resume", CheckURL: srv.URL + "/snapshot"}
	return r, engine, first
}

func TestRestoreRotatesTheControlToken(t *testing.T) {
	r, engine, first := tokenRig(t)
	ctx := context.Background()
	m, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: first})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := r.s.Store.Dir(m.Key)
	raw, _ := os.ReadFile(filepath.Join(dir, manifestFile))
	if !m.ControlAuth || bytes.Contains(raw, []byte(first.Reveal())) || bytes.Contains(raw, []byte(controlTokenFile)) {
		t.Errorf("manifest carries the token or its file: %s", raw)
	}
	if info, err := os.Stat(filepath.Join(dir, controlTokenFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored token %v %v", info, err)
	}
	if err := r.s.Store.Check(m, true); err != nil {
		t.Errorf("token file breaks the snapshot check: %v", err)
	}

	second := newToken(t)
	req := restoreReq("new")
	req.ControlToken, req.ControlDir = second, engine.dir
	res, err := r.s.Restore(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if engine.current() != second.Reveal() {
		t.Error("engine still on the snapshot's token")
	}
	if last := engine.calls[len(engine.calls)-1]; last != "/snapshot" {
		t.Errorf("new token not verified after the resume: last call %s", last)
	}
	if len(engine.resumeAs) != 1 || engine.resumeAs[0] != first.Reveal() {
		t.Error("resume was not authorised with the snapshotted token")
	}
	if _, err := os.Stat(filepath.Join(engine.dir, RefreshEnvironmentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refresh-environment left behind: %v", err)
	}
	if js, _ := json.Marshal(res); bytes.Contains(js, []byte(second.Reveal())) || bytes.Contains(js, []byte(first.Reveal())) {
		t.Error("result carries a token")
	}
	// The old token no longer works; the new one does.
	if err := r.s.hookFor(first).Pause(ctx); err == nil {
		t.Error("old token still accepted after the restore")
	}
	if err := r.s.hookFor(second).Pause(ctx); err != nil {
		t.Errorf("new token refused: %v", err)
	}
}

func TestRestoreRefusesWithoutRotation(t *testing.T) {
	r, engine, first := tokenRig(t)
	ctx := context.Background()
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: first}); err != nil {
		t.Fatal(err)
	}
	cases := map[string]RestoreRequest{
		"no new token":   restoreReq("a"),
		"same token":     withToken(restoreReq("b"), first, engine.dir),
		"no control dir": withToken(restoreReq("c"), newToken(t), ""),
		"relative dir":   withToken(restoreReq("d"), newToken(t), "control"),
		"bad token":      withToken(restoreReq("e"), "short", engine.dir),
	}
	for name, req := range cases {
		_, err := r.s.Restore(ctx, req)
		var fb *FallbackError
		if !errors.As(err, &fb) || fb.Reason != ReasonControlToken {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(r.rt.restored) != 0 || len(r.layer.prepared) != 0 {
		t.Errorf("refused restores still ran: restored %v prepared %v", r.rt.restored, r.layer.prepared)
	}
	if engine.current() != first.Reveal() {
		t.Error("engine token changed by a refused restore")
	}
}

func TestRestoreWithAStaleTokenFallsBackAndCleansUp(t *testing.T) {
	r, engine, first := tokenRig(t)
	ctx := context.Background()
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: first}); err != nil {
		t.Fatal(err)
	}
	// The engine moved on (as after another rotation): the snapshot's token is refused.
	engine.mu.Lock()
	engine.token = newToken(t).Reveal()
	engine.mu.Unlock()
	_, err := r.s.Restore(ctx, withToken(restoreReq("new"), newToken(t), engine.dir))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonResume || !strings.Contains(err.Error(), "401") {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(engine.dir, RefreshEnvironmentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refresh-environment left behind after a failed restore: %v", err)
	}
	if len(r.rt.deleted) == 0 || r.rt.deleted[len(r.rt.deleted)-1] != "new" {
		t.Errorf("restored container not deleted: %v", r.rt.deleted)
	}
}

func TestCheckpointWithTokenResumesWithIt(t *testing.T) {
	r, engine, first := tokenRig(t)
	r.rt.checkpointErr = errors.New("criu failed")
	_, err := r.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: first})
	if err == nil || strings.Contains(err.Error(), "401") {
		t.Fatalf("checkpoint: %v", err)
	}
	// The failed dump resumed the live engine with the replica's token.
	if len(engine.resumeAs) != 1 || engine.resumeAs[0] != first.Reveal() {
		t.Errorf("undo resume not authorised: %d resumes", len(engine.resumeAs))
	}
	if _, err := r.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: "short"}); err == nil {
		t.Error("invalid token accepted")
	}
}

func TestRefreshEnvironmentFile(t *testing.T) {
	dir := t.TempDir()
	tok := newToken(t)
	if err := writeRefreshEnvironment(dir, tok); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, RefreshEnvironmentFile)
	data, err := os.ReadFile(p)
	if err != nil || string(data) != ControlTokenEnv+"="+tok.Reveal()+"\x00" {
		t.Errorf("refresh-environment %q %v", data, err)
	}
	if info, _ := os.Stat(p); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary file left: %v", entries)
	}
	if err := writeRefreshEnvironment(filepath.Join(dir, "missing"), tok); err == nil {
		t.Error("missing control directory accepted")
	}
	if err := writeRefreshEnvironment(p, tok); err == nil {
		t.Error("a file as the control directory accepted")
	}
}

func withToken(req RestoreRequest, tok ControlToken, dir string) RestoreRequest {
	req.ControlToken, req.ControlDir = tok, dir
	return req
}

func TestRestoreFailsWhenTheEngineKeepsTheOldToken(t *testing.T) {
	r, engine, first := tokenRig(t)
	ctx := context.Background()
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}, ControlToken: first}); err != nil {
		t.Fatal(err)
	}
	engine.ignoreRefresh = true
	_, err := r.s.Restore(ctx, withToken(restoreReq("new"), newToken(t), engine.dir))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonControlToken {
		t.Fatalf("restore with an unrotated engine: %v", err)
	}
	if len(r.rt.deleted) == 0 || r.rt.deleted[len(r.rt.deleted)-1] != "new" {
		t.Errorf("container still holding the old token was kept: %v", r.rt.deleted)
	}
}

func TestAppendEnv(t *testing.T) {
	out, err := AppendEnv([]byte(`{"process":{"env":["A=1"]},"root":{"path":"rootfs"}}`), "B=2")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Process struct {
			Env []string `json:"env"`
		} `json:"process"`
		Root map[string]any `json:"root"`
	}
	if err := json.Unmarshal(out, &s); err != nil || strings.Join(s.Process.Env, ",") != "A=1,B=2" || s.Root["path"] != "rootfs" {
		t.Errorf("spec %s %v", out, err)
	}
	if same, _ := AppendEnv([]byte("{}")); string(same) != "{}" {
		t.Error("no entries changed the spec")
	}
	for _, bad := range []string{"NOVALUE", "=x"} {
		if _, err := AppendEnv([]byte("{}"), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := AppendEnv([]byte("{"), "A=1"); err == nil {
		t.Error("bad spec accepted")
	}
}
