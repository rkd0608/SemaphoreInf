package placement

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/semaphoreinf/platform/pkg/admission"
)

func fixture() (FleetSnapshot, map[string]admission.Profile, Request) {
	host := Host{ID: "a", Pool: "primary", Zone: "east", GPUClass: "gpu", MemoryBytes: 1000, Healthy: true}
	profile := admission.Profile{Key: "rev-1", GPUClass: "gpu", Transport: "ws", Measured: true, FixedBytes: 100, SessionP95Bytes: 50, PauseCapable: true}
	return FleetSnapshot{Revision: 7, Hosts: []Host{host}}, map[string]admission.Profile{profile.Key: profile}, Request{SessionID: "s1", ProfileKey: profile.Key, Pool: "primary", Zone: "east", Transport: "ws"}
}

func schedule(t *testing.T, f FleetSnapshot, p map[string]admission.Profile, r ...Request) Plan {
	t.Helper()
	plan, err := Schedule(f, p, r)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestBestFitAndImmutableSnapshot(t *testing.T) {
	fleet, profiles, r := fixture()
	b := fleet.Hosts[0]
	b.ID = "b"
	b.ReservedBytes = 400
	fleet.Hosts = append(fleet.Hosts, b)
	// Clone with a second plan so we compare all slices without sharing with the caller.
	before := schedule(t, fleet, profiles).Next
	plan := schedule(t, fleet, profiles, r)
	if plan.Decisions[0].Reservation.HostID != "b" || plan.Next.Hosts[1].ReservedBytes != 550 {
		t.Fatalf("not best fit: %+v", plan)
	}
	if !reflect.DeepEqual(before, fleet) || plan.BasedOnRevision != 7 || plan.Next.Revision != 7 {
		t.Fatal("mutated snapshot or revision")
	}
	plan.Next.Hosts[0].ID = "changed"
	if fleet.Hosts[0].ID != "a" {
		t.Fatal("aliases input")
	}
}

func TestNativeContainerAccountingAndCap(t *testing.T) {
	fleet, profiles, r := fixture()
	p := profiles[r.ProfileKey]
	p.MultiSession = true
	p.NativeBudgetBytes = 300
	p.NativeSessionCap = 2
	profiles[p.Key] = p
	var requests []Request
	for i := range 5 {
		q := r
		q.SessionID = strconv.Itoa(i)
		requests = append(requests, q)
	}
	plan := schedule(t, fleet, profiles, requests...)
	if plan.Next.Hosts[0].ReservedBytes != 600 || len(plan.Next.Hosts[0].Engines) != 2 {
		t.Fatalf("budget counted incorrectly: %+v", plan.Next)
	}
	for i, decision := range plan.Decisions {
		want := admission.Allowed
		if i == 4 {
			want = admission.Capacity
		}
		if decision.Reason != want {
			t.Fatalf("decision %d: %+v", i, decision)
		}
	}
	if plan.Decisions[1].Reservation.Bytes != 0 || plan.Decisions[0].Reservation.EngineID != plan.Decisions[1].Reservation.EngineID {
		t.Fatal("did not reuse reserved container")
	}
	before := plan.Next.Hosts[0].Engines[0].ActiveSessions
	next := schedule(t, plan.Next, profiles)
	next.Next.Hosts[0].Engines[0].ActiveSessions = 99
	if plan.Next.Hosts[0].Engines[0].ActiveSessions != before {
		t.Fatal("nested engine slice aliases input")
	}
}

func TestNonPauseAndIsolation(t *testing.T) {
	for _, pause := range []bool{false, true} {
		fleet, profiles, r := fixture()
		p := profiles[r.ProfileKey]
		p.MultiSession = true
		p.PauseCapable = pause
		p.NativeBudgetBytes = 300
		p.NativeSessionCap = 3
		profiles[p.Key] = p
		r.Isolation = true
		q := r
		q.SessionID = "s2"
		plan := schedule(t, fleet, profiles, r, q)
		if plan.Decisions[0].Reservation.EngineID != "" {
			t.Fatal("isolated session joined engine")
		}
		if pause {
			if plan.Next.Hosts[0].ReservedBytes != 300 {
				t.Fatal("fixed memory not charged per process")
			}
		} else if plan.Decisions[1].Reason != admission.NoEligibleHost || !plan.Next.Hosts[0].Exclusive {
			t.Fatal("non-pausable model was packed")
		}
	}
}

func TestAdmissionRejects(t *testing.T) {
	tests := []struct {
		name string
		edit func(*FleetSnapshot, map[string]admission.Profile, *Request)
		want admission.Reason
	}{
		{"invalid", func(_ *FleetSnapshot, _ map[string]admission.Profile, r *Request) { r.SessionID = "" }, admission.InvalidRequest},
		{"unknown profile", func(_ *FleetSnapshot, _ map[string]admission.Profile, r *Request) { r.ProfileKey = "absent" }, admission.InvalidProfile},
		{"profile key mismatch", func(_ *FleetSnapshot, p map[string]admission.Profile, _ *Request) {
			v := p["rev-1"]
			v.Key = "different"
			p["rev-1"] = v
		}, admission.InvalidProfile},
		{"unmeasured", func(_ *FleetSnapshot, p map[string]admission.Profile, _ *Request) {
			v := p["rev-1"]
			v.Measured = false
			p["rev-1"] = v
		}, admission.Unmeasured},
		{"transport", func(_ *FleetSnapshot, _ map[string]admission.Profile, r *Request) { r.Transport = "webrtc" }, admission.NoEligibleHost},
		{"zone", func(_ *FleetSnapshot, _ map[string]admission.Profile, r *Request) { r.Zone = "west" }, admission.NoEligibleHost},
		{"pool", func(_ *FleetSnapshot, _ map[string]admission.Profile, r *Request) { r.Pool = "burst" }, admission.NoEligibleHost},
		{"gpu", func(f *FleetSnapshot, _ map[string]admission.Profile, _ *Request) { f.Hosts[0].GPUClass = "different" }, admission.NoEligibleHost},
		{"cordoned", func(f *FleetSnapshot, _ map[string]admission.Profile, _ *Request) { f.Hosts[0].Cordoned = true }, admission.NoEligibleHost},
		{"lost", func(f *FleetSnapshot, _ map[string]admission.Profile, _ *Request) { f.Hosts[0].Healthy = false }, admission.NoEligibleHost},
		{"capacity", func(f *FleetSnapshot, _ map[string]admission.Profile, _ *Request) { f.Hosts[0].ReservedBytes = 700 }, admission.Capacity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, p, r := fixture()
			tt.edit(&f, p, &r)
			if got := schedule(t, f, p, r).Decisions[0].Reason; got != tt.want {
				t.Fatalf("%s != %s", got, tt.want)
			}
		})
	}
	f, p, r := fixture()
	plan := schedule(t, f, p, r, r)
	if plan.Decisions[1].Reason != admission.DuplicateSession {
		t.Fatal("duplicate batch session")
	}
	if schedule(t, plan.Next, p, r).Decisions[0].Reason != admission.DuplicateSession {
		t.Fatal("duplicate resident session")
	}
}

func TestInvalidInventory(t *testing.T) {
	tests := []func(*FleetSnapshot){
		func(f *FleetSnapshot) { f.Hosts = append(f.Hosts, f.Hosts[0]) },
		func(f *FleetSnapshot) { f.Hosts[0].ReservedBytes = 800 },
		func(f *FleetSnapshot) {
			f.Hosts[0].Engines = []Engine{{ID: "engine", ProfileKey: "rev-1", BudgetBytes: 1, SessionCap: 1}}
		},
		func(f *FleetSnapshot) {
			f.Reservations = []Reservation{{SessionID: "s", HostID: "absent", ProfileKey: "rev-1"}}
		},
		func(f *FleetSnapshot) {
			f.Reservations = []Reservation{{SessionID: "s", HostID: "a", ProfileKey: "rev-1"}, {SessionID: "s", HostID: "a", ProfileKey: "rev-1"}}
		},
	}
	for _, edit := range tests {
		f, p, r := fixture()
		edit(&f)
		if _, err := Schedule(f, p, []Request{r}); err == nil {
			t.Fatal("invalid snapshot accepted")
		}
	}
}

func TestDeterministicFleetInductiveness(t *testing.T) {
	rng := rand.New(rand.NewPCG(14, 2026))
	for trial := range 200 {
		fleet, profiles, r := fixture()
		p := profiles[r.ProfileKey]
		p.MultiSession = trial%2 == 0
		p.NativeBudgetBytes = 300
		p.NativeSessionCap = 3
		profiles[p.Key] = p
		for i := range 5 {
			h := fleet.Hosts[0]
			h.ID = strconv.Itoa(i)
			h.MemoryBytes = uint64(500 + rng.IntN(1500))
			h.Cordoned = i == 0
			fleet.Hosts = append(fleet.Hosts, h)
		}
		var requests []Request
		for i := range 40 {
			q := r
			q.SessionID = strconv.Itoa(i)
			requests = append(requests, q)
		}
		a := schedule(t, fleet, profiles, requests...)
		slices.Reverse(fleet.Hosts)
		b := schedule(t, fleet, profiles, requests...)
		if !reflect.DeepEqual(a, b) {
			t.Fatal("depends on inventory order")
		}
		if _, err := Schedule(a.Next, profiles, nil); err != nil {
			t.Fatal("not inductive", err)
		}
		for _, host := range a.Next.Hosts {
			if host.ReservedBytes >= admission.Limit(host.MemoryBytes) {
				t.Fatal("overcommitted memory")
			}
			for _, e := range host.Engines {
				if e.ActiveSessions > e.SessionCap {
					t.Fatal("overcommitted slots")
				}
			}
			if host.Cordoned && host.ReservedBytes != 0 {
				t.Fatal("placed on cordoned GPU")
			}
		}
	}
}

func TestReservationInventoryIntegrity(t *testing.T) {
	tests := []func(*FleetSnapshot){
		func(f *FleetSnapshot) { f.Reservations[0].Bytes = 801 },
		func(f *FleetSnapshot) { f.Reservations[0].Bytes = 0 },
		func(f *FleetSnapshot) { f.Reservations[0].Exclusive = true },
		func(f *FleetSnapshot) { f.Reservations[0].EngineID = "nonexistent" },
		func(f *FleetSnapshot) {
			f.Hosts[0].Engines = []Engine{{ID: "e", ProfileKey: "rev-1", BudgetBytes: 600, SessionCap: 1}}
		},
	}
	for _, edit := range tests {
		f, p, r := fixture()
		f.Hosts[0].ReservedBytes = 700
		f.Reservations = []Reservation{{SessionID: "old", HostID: "a", ProfileKey: "rev-1", Bytes: 200}}
		edit(&f)
		if _, err := Schedule(f, p, []Request{r}); err == nil {
			t.Fatal("inconsistent reservations accepted")
		}
	}
	f, p, r := fixture()
	v := p[r.ProfileKey]
	v.MultiSession = true
	v.NativeSessionCap = 1
	v.NativeBudgetBytes = 200
	p[v.Key] = v
	f.Hosts[0].ReservedBytes = 200
	f.Hosts[0].Engines = []Engine{{ID: "engine:s1", ProfileKey: v.Key, BudgetBytes: 200, SessionCap: 1, ActiveSessions: 1, Healthy: true}}
	plan := schedule(t, f, p, r)
	if plan.Decisions[0].Reason != admission.Capacity {
		t.Fatal("created a duplicate engine ID")
	}
}

func TestReuseNativeContainerBeforeOpeningAnother(t *testing.T) {
	f, p, r := fixture()
	v := p[r.ProfileKey]
	v.MultiSession = true
	v.NativeSessionCap = 3
	v.NativeBudgetBytes = 200
	p[v.Key] = v
	f.Hosts[0].ReservedBytes = 200
	f.Hosts[0].Engines = []Engine{{ID: "original", ProfileKey: v.Key, BudgetBytes: 200, SessionCap: 3, ActiveSessions: 1, Healthy: true}}
	plan := schedule(t, f, p, r)
	if plan.Decisions[0].Reservation.EngineID != "original" || plan.Decisions[0].Reservation.Bytes != 0 {
		t.Fatal("opened a redundant container")
	}
}

func TestFaultSnapshotRejectsNewWorkWithoutMovingOldSessions(t *testing.T) {
	f, p, r := fixture()
	active := schedule(t, f, p, r).Next
	active.Hosts[0].Cordoned = true
	spare := f.Hosts[0]
	spare.ID = "spare"
	active.Hosts = append(active.Hosts, spare)
	q := r
	q.SessionID = "s2"
	plan := schedule(t, active, p, q, r)
	if plan.Decisions[0].Reservation.HostID != "spare" || plan.Decisions[1].Reason != admission.DuplicateSession {
		t.Fatal("ignored cordon or silently moved a resident session")
	}
	if plan.Next.Reservations[0].HostID != "a" {
		t.Fatal("moved old session without ownership transition")
	}
}

func BenchmarkSchedule(b *testing.B) {
	host := Host{Pool: "primary", Zone: "east", GPUClass: "gpu", MemoryBytes: 80000, Healthy: true}
	f := FleetSnapshot{}
	for i := range 100 {
		h := host
		h.ID = strconv.Itoa(i)
		f.Hosts = append(f.Hosts, h)
	}
	p := admission.Profile{Key: "measured", GPUClass: "gpu", Transport: "ws", Measured: true, FixedBytes: 10000, SessionP95Bytes: 5000, PauseCapable: true}
	profiles := map[string]admission.Profile{p.Key: p}
	requests := make([]Request, 100)
	for i := range requests {
		requests[i] = Request{SessionID: strconv.Itoa(i), ProfileKey: p.Key, Pool: "primary", Zone: "east", Transport: "ws"}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Schedule(f, profiles, requests); err != nil {
			b.Fatal(err)
		}
	}
}

func TestEngineTieBreakIsIndependentOfInventoryOrder(t *testing.T) {
	f, p, r := fixture()
	v := p[r.ProfileKey]
	v.MultiSession = true
	v.NativeSessionCap = 3
	v.NativeBudgetBytes = 300
	p[v.Key] = v
	f.Hosts[0].ReservedBytes = 600
	f.Hosts[0].Engines = []Engine{
		{ID: "z", ProfileKey: v.Key, BudgetBytes: 300, SessionCap: 3, ActiveSessions: 1, Healthy: true},
		{ID: "a", ProfileKey: v.Key, BudgetBytes: 300, SessionCap: 3, ActiveSessions: 1, Healthy: true},
	}
	first := schedule(t, f, p, r)
	slices.Reverse(f.Hosts[0].Engines)
	second := schedule(t, f, p, r)
	if first.Decisions[0].Reservation.EngineID != "a" || !reflect.DeepEqual(first, second) {
		t.Fatal("engine tie depends on snapshot ordering")
	}
}
