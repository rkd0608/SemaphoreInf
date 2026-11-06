package sessions

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/placement"
)

type memoryAuthority struct {
	items       map[string]directory.ManagedSession
	err         error
	fleetErr    error
	foreignHost bool
}

func (m *memoryAuthority) Fleet(context.Context) (placement.FleetSnapshot, error) {
	id := "h"
	if m.foreignHost {
		id = "other"
	}
	return placement.FleetSnapshot{Hosts: []placement.Host{{ID: id}}}, m.fleetErr
}

func (m *memoryAuthority) Activate(_ context.Context, _ uint64, r directory.ActivationRequest, _ map[string]admission.Profile, _ time.Time) (directory.ActivationReceipt, error) {
	if m.err != nil {
		return directory.ActivationReceipt{}, m.err
	}
	m.items[r.Placement.SessionID] = directory.ManagedSession{Intent: directory.ActivationIntent{Request: r}, Status: "RESERVED"}
	return directory.ActivationReceipt{}, nil
}

func (m *memoryAuthority) ManagedSession(_ context.Context, tenant, id string) (directory.ManagedSession, error) {
	s, ok := m.items[id]
	if !ok || s.Intent.Request.TenantID != tenant {
		return s, directory.ErrUnknownSession
	}
	return s, nil
}

func (m *memoryAuthority) RequestClose(_ context.Context, tenant, id string) error {
	s, ok := m.items[id]
	if !ok || s.Intent.Request.TenantID != tenant {
		return directory.ErrUnknownSession
	}
	s.Status = "DRAINING"
	m.items[id] = s
	return nil
}

type fakeLauncher struct {
	m   *memoryAuthority
	err error
}

func (l fakeLauncher) Sync(_ context.Context, _, id string) error {
	if l.err != nil {
		return l.err
	}
	s := l.m.items[id]
	s.Status = "ACTIVE"
	l.m.items[id] = s
	return nil
}

func configForTest() Config {
	m := &memoryAuthority{items: map[string]directory.ManagedSession{}}
	return Config{Authority: m, Launcher: fakeLauncher{m: m}, AgentID: "a", HostID: "h", Policies: []Policy{{TenantID: "tenant", Token: strings.Repeat("t", 32), Models: map[string]Model{"fake": {Revision: "fake@1", SLO: "test", Memory: "bounded", Pool: "p", Zone: "z", Transport: "ws", PriceVersion: 1, Profile: admission.Profile{Key: "p", GPUClass: "fake", Transport: "ws", Measured: true, FixedBytes: 1, SessionP95Bytes: 1}}}}}}
}

func TestHTTPTrustBoundary(t *testing.T) {
	c := configForTest()
	h, err := NewHandler(c)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	token := "Bearer " + strings.Repeat("t", 32)
	for _, tc := range []struct {
		method, path, body, auth string
		status                   int
	}{
		{"POST", "/v1/sessions", `{"id":"one","model":"fake"}`, "", 401},
		{"POST", "/v1/sessions", `{"id":"one","model":"fake"}`, "Bearer wrong", 401},
		{"POST", "/v1/sessions", `{"id":"one","model":"fake","TenantID":"other"}`, token, 400},
		{"POST", "/v1/sessions", `{"id":"one","model":"fake","OwnerAgent":"evil"}`, token, 400},
		{"POST", "/v1/sessions", `{"id":"one","model":"fake"} {}`, token, 400},
		{"POST", "/v1/sessions", `{"id":"../one","model":"fake"}`, token, 400},
		{"POST", "/v1/sessions", `{"id":"one","model":"unknown"}`, token, 403},
		{"POST", "/v1/sessions", strings.Repeat("x", 5000), token, 400},
		{"GET", "/v1/sessions/missing", "", token, 404},
		{"DELETE", "/v1/sessions/missing", "", token, 404},
		{"GET", "/something", "", token, 404},
		{"PUT", "/v1/sessions/one", "", token, 405},
		{"POST", "/v1/sessions", `{"id":"one","model":"fake"}`, token, 200},
		{"GET", "/v1/sessions/one", "", token, 200},
	} {
		w := call(tc.method, tc.path, tc.body, tc.auth)
		if w.Code != tc.status {
			t.Fatalf("%+v => %d %s", tc, w.Code, w.Body)
		}
	}
	m := c.Authority.(*memoryAuthority)
	saved := m.items[sessionID("tenant", "one")].Intent.Request
	if saved.TenantID != "tenant" || saved.OwnerAgent != "a" || saved.ModelRevision != "fake@1" {
		t.Fatalf("untrusted policy: %+v", saved)
	}
	// Caller mutation of policy configuration cannot change an already-created handler.
	delete(c.Policies[0].Models, "fake")
	if w := call("POST", "/v1/sessions", `{"id":"two","model":"fake"}`, token); w.Code != 200 {
		t.Fatal(w)
	}
	// Spawn/readiness failure is a pending response, never a successful ready response.
	h.config.Launcher = fakeLauncher{m: m, err: errors.New("not ready")}
	w := call("POST", "/v1/sessions", `{"id":"pending","model":"fake"}`, token)
	if w.Code != 202 || !strings.Contains(w.Body.String(), "RESERVED") {
		t.Fatal(w)
	}
	w = call("DELETE", "/v1/sessions/pending", "", token)
	if w.Code != 202 || !strings.Contains(w.Body.String(), "DRAINING") {
		t.Fatal(w)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{directory.ErrActivationConflict, 409}, {directory.ErrSessionClosed, 409}, {directory.ErrFleetRevision, 503}, {&directory.AdmissionError{Reason: admission.Capacity}, 429}, {errors.New("private database detail"), 503},
	} {
		m.err = tc.err
		w = call("POST", "/v1/sessions", `{"id":"err","model":"fake"}`, token)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private database") {
			t.Fatal(w)
		}
	}
	m.err = nil
	m.fleetErr = errors.New("offline")
	if w = call("POST", "/v1/sessions", `{"id":"err","model":"fake"}`, token); w.Code != 503 {
		t.Fatal(w)
	}
	m.fleetErr = nil
	m.foreignHost = true
	if w = call("POST", "/v1/sessions", `{"id":"err","model":"fake"}`, token); w.Code != 503 {
		t.Fatal(w)
	}
}

func TestInvalidServiceConfiguration(t *testing.T) {
	configs := []Config{{}, configForTest(), configForTest(), configForTest(), configForTest(), configForTest()}
	configs[1].Policies[0].Token = "short"
	configs[2].Policies = append(configs[2].Policies, configs[2].Policies[0])
	configs[3].Policies = nil
	m := configs[4].Policies[0].Models["fake"]
	m.Profile.Measured = false
	configs[4].Policies[0].Models["fake"] = m
	configs[5].HostID = ""
	for _, c := range configs {
		if _, err := NewHandler(c); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}
