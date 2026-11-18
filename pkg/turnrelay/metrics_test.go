package turnrelay

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// OPS-04 slice 3: relay metrics are relay-wide running totals and live gauges with fixed
// labels only; a session ID never appears.
func TestRelayMetricsCountSessionsTrafficAndRefusals(t *testing.T) {
	r, _ := newTestRelay(t, 1, false)
	reg := prometheus.NewRegistry()
	if err := RegisterMetrics(reg, r); err != nil {
		t.Fatal(err)
	}
	worker, workerGot := udpPeer(t, true)
	peer := addrPort(t, worker.LocalAddr())
	a, err := r.Assign(Grant{Session: testSession, Peer: peer, Expires: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	cred := a.ICE.ICEServers[0]
	s, err := allocateUDP(t, a, cred.Username, cred.Credential)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	roundTrip(t, s, worker.LocalAddr(), "media-1")
	roundTrip(t, s, worker.LocalAddr(), "media-22")
	<-workerGot
	<-workerGot
	if _, err := r.Assign(Grant{Session: strings.Repeat("ab", 16), Peer: peer, Expires: time.Now().Add(time.Minute)}); !errors.Is(err, ErrNoPorts) {
		t.Fatalf("assignment beyond the port range: %v", err)
	}
	if _, err := r.Assign(Grant{Session: "not-a-session", Peer: peer, Expires: time.Now().Add(time.Minute)}); err == nil {
		t.Fatal("invalid grant assigned")
	}

	expect := func(name string, want float64) {
		t.Helper()
		got, err := testutil.GatherAndCount(reg, name)
		if err != nil || got == 0 {
			t.Fatalf("%s not exposed: %v", name, err)
		}
		if v := gathered(t, reg, name, nil); v != want {
			t.Fatalf("%s = %v, want %v", name, v, want)
		}
	}
	expect("semaphore_relay_sessions", 1)
	expect("semaphore_relay_ports_in_use", 1)
	expect("semaphore_relay_port_capacity", 1)
	expect("semaphore_relay_assigned_total", 1)
	if v := gathered(t, reg, "semaphore_relay_assign_failures_total", map[string]string{"reason": "no_ports"}); v != 1 {
		t.Fatalf("no_ports failures = %v", v)
	}
	if v := gathered(t, reg, "semaphore_relay_assign_failures_total", map[string]string{"reason": "invalid_grant"}); v != 1 {
		t.Fatalf("invalid grant failures = %v", v)
	}
	if v := gathered(t, reg, "semaphore_relay_peer_bytes_total", map[string]string{"direction": "to_worker"}); v != float64(len("media-1")+len("media-22")) {
		t.Fatalf("bytes to worker = %v", v)
	}
	if v := gathered(t, reg, "semaphore_relay_peer_bytes_total", map[string]string{"direction": "from_worker"}); v != float64(len("media-1")+len("media-22")) {
		t.Fatalf("bytes from worker = %v", v)
	}
	if n := histogramSamples(t, reg, "semaphore_relay_first_worker_datagram_seconds"); n != 1 {
		t.Fatalf("first worker datagram observations = %d", n)
	}

	if err := r.Revoke(testSession); err != nil {
		t.Fatal(err)
	}
	if err := r.Revoke(testSession); err != nil {
		t.Fatal(err)
	}
	expect("semaphore_relay_revoked_total", 1)
	expect("semaphore_relay_sessions", 0)
	expect("semaphore_relay_ports_in_use", 0)
	// Totals survive the closed session being pruned from the relay's table.
	r.mu.Lock()
	r.pruneLocked(time.Now().Add(closedRetention + time.Minute))
	r.mu.Unlock()
	if v := gathered(t, reg, "semaphore_relay_peer_bytes_total", map[string]string{"direction": "to_worker"}); v != float64(len("media-1")+len("media-22")) {
		t.Fatalf("bytes lost with the pruned session: %v", v)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if strings.Contains(f.String(), testSession) {
			t.Fatalf("%s exposes the session ID", f.GetName())
		}
	}
}

func gathered(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
	metric:
		for _, m := range f.GetMetric() {
			for _, pair := range m.GetLabel() {
				if want, ok := labels[pair.GetName()]; ok && want != pair.GetValue() {
					continue metric
				}
			}
			switch {
			case m.GetCounter() != nil:
				sum += m.GetCounter().GetValue()
			case m.GetGauge() != nil:
				sum += m.GetGauge().GetValue()
			}
		}
	}
	return sum
}

func histogramSamples(t *testing.T, reg *prometheus.Registry, name string) uint64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var n uint64
	for _, f := range families {
		if f.GetName() == name {
			for _, m := range f.GetMetric() {
				n += m.GetHistogram().GetSampleCount()
			}
		}
	}
	return n
}
