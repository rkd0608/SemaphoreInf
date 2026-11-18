package appdir

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// ADR-089: a reused replica keeps its warm process after a normal session end and restarts
// after an abnormal or unknown one, without any help from the app.
func TestPgReusedReplicaRestartsOnlyAfterAnAbnormalEnd(t *testing.T) {
	ctx := context.Background()
	for i, tc := range []struct {
		reason string
		want   string
	}{
		{"closed", StateReady},
		{"client_disconnected", StateReady},
		{"idle_timeout", StateReady},
		{"max_duration", StateReady},
		{"ended_by_org", StateReady},
		{"gateway_shutdown", StateReady},
		{"upstream_disconnected", StateDraining},
		{"handshake_failed", StateDraining},
		{"something_new", StateDraining},
	} {
		s := newTestStore(t)
		agent, err := s.Join(ctx, KindAgent, "a1", "127.0.0.1", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		replica := fmt.Sprintf("r%d", i)
		r := Replica{ID: replica, App: "echo", SpecSHA256: testSpec, Endpoint: "http://127.0.0.1:9/echo", Capacity: 1}
		if err := s.AddReplica(ctx, agent, r, false); err != nil {
			t.Fatal(err)
		}
		if err := s.Transition(ctx, agent, replica, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
		g, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.Admit(ctx, g, "t1", "echo", testSpec)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Connected(ctx, g, a.SessionID); err != nil {
			t.Fatal(err)
		}
		if err := s.Release(ctx, g, a.SessionID, tc.reason, true); err != nil {
			t.Fatal(err)
		}
		if state, held, _ := replicaRow(t, s, replica); state != tc.want || held != 0 {
			t.Errorf("%s: reused replica %s held=%d, want %s", tc.reason, state, held, tc.want)
		}
	}
}
