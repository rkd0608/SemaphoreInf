package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

type fakeRelay struct {
	mu       sync.Mutex
	url      string
	fail     error
	revoked  []string
	activity time.Time
}

func (f *fakeRelay) Assign(_ context.Context, req turnrelay.AssignRequest) (turnrelay.AssignResponse, error) {
	if f.fail != nil {
		return turnrelay.AssignResponse{}, f.fail
	}
	return turnrelay.AssignResponse{Session: req.Session, ICE: appcontrol.ICEConfiguration{
		ICEServers: []appcontrol.ICEServer{{URLs: []string{f.url}}}, ICETransportPolicy: "relay"}}, nil
}

func (f *fakeRelay) Revoke(_ context.Context, session string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, session)
	return f.fail
}

func (f *fakeRelay) Stats(context.Context, string) (turnrelay.Stats, error) {
	if f.fail != nil {
		return turnrelay.Stats{}, f.fail
	}
	return turnrelay.Stats{LastPeerActivity: f.activity}, nil
}

func relayLease() appcontrol.Lease {
	return appcontrol.Lease{SessionID: "s1", ICEAddress: "10.0.0.5:50000"}
}

// Both relays' ICE servers reach the client, so a browser can fall back to the other zone.
func TestTURNRelaysReturnEveryRelay(t *testing.T) {
	a, b := &fakeRelay{url: "turn:a"}, &fakeRelay{url: "turn:b"}
	ice, err := TURNRelays{Relays: []RelayControl{a, b}}.SetUp(t.Context(), relayLease(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ice.ICEServers) != 2 || ice.ICEServers[0].URLs[0] != "turn:a" || ice.ICEServers[1].URLs[0] != "turn:b" || ice.ICETransportPolicy != "relay" {
		t.Fatalf("%+v", ice)
	}
}

// One relay down still admits the session on the other; its half-made assignment is revoked.
func TestTURNRelaysSurviveOneRelayDown(t *testing.T) {
	a, b := &fakeRelay{url: "turn:a", fail: errors.New("down")}, &fakeRelay{url: "turn:b"}
	ice, err := TURNRelays{Relays: []RelayControl{a, b}}.SetUp(t.Context(), relayLease(), time.Now().Add(time.Hour))
	if err != nil || len(ice.ICEServers) != 1 || ice.ICEServers[0].URLs[0] != "turn:b" {
		t.Fatalf("%+v %v", ice, err)
	}
	if len(a.revoked) != 1 {
		t.Fatal("the failed relay's assignment was not revoked")
	}
	both := TURNRelays{Relays: []RelayControl{a, &fakeRelay{fail: errors.New("down")}}}
	if _, err := both.SetUp(t.Context(), relayLease(), time.Now().Add(time.Hour)); err == nil {
		t.Fatal("admitted with no relay")
	}
}

// Revoke is confirmed only when every relay confirms; activity is the latest seen anywhere.
func TestTURNRelaysRevokeAllAndLatestActivity(t *testing.T) {
	now := time.Now()
	a, b := &fakeRelay{activity: now.Add(-time.Minute)}, &fakeRelay{activity: now}
	r := TURNRelays{Relays: []RelayControl{a, b}}
	if err := r.Revoke(t.Context(), "s1"); err != nil || len(a.revoked) != 1 || len(b.revoked) != 1 {
		t.Fatalf("revoke: %v", err)
	}
	got, err := r.LastActivity(t.Context(), "s1")
	if err != nil || !got.Equal(now) {
		t.Fatalf("activity %v %v", got, err)
	}
	b.fail = errors.New("down")
	if err := r.Revoke(t.Context(), "s1"); err == nil {
		t.Fatal("revoke confirmed with a relay unanswered")
	}
}
