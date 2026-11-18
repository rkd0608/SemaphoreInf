// Package placement is the pure snapshot-to-decisions scheduler (ADR-001).
// A plan is a proposal, never an ownership grant. Its caller must atomically commit
// capacity and a directory epoch before activating a runner (ADR-015).
package placement

import (
	"fmt"
	"slices"

	"github.com/semaphoreinf/platform/pkg/admission"
)

// Engine is an already-reserved Shape A container. Its budget is included in its
// host's ReservedBytes; adding a session consumes one slot, not another host budget.
type Engine struct {
	ID, ProfileKey             string
	BudgetBytes                uint64
	SessionCap, ActiveSessions uint32
	Healthy                    bool
}

// Host is a value snapshot of one GPU. Pool/Zone are mandatory locality boundaries.
// Exclusive hosts cannot share with another process or native-engine session.
type Host struct {
	ID, Pool, Zone, GPUClass     string
	MemoryBytes, ReservedBytes   uint64
	Healthy, Cordoned, Exclusive bool
	Engines                      []Engine
}

// Reservation is the capacity claim for an existing or newly planned session.
// Bytes is zero for a session joining a container whose budget is already charged.
type Reservation struct {
	SessionID, HostID, EngineID, ProfileKey string
	Bytes                                   uint64
	Exclusive                               bool
}

// FleetSnapshot is copied on entry, including slices nested inside hosts.
// Revision must be compared by the authority when committing a proposal.
type FleetSnapshot struct {
	Revision     uint64
	Hosts        []Host
	Reservations []Reservation
}

// Request selects a measured profile in one pool/zone and transport.
// Isolation forces a separate process; a non-pausable profile forces a dedicated GPU.
type Request struct {
	SessionID, ProfileKey, Pool, Zone, Transport string
	Isolation                                    bool
}

// Decision either proposes a reservation or names a reason-coded rejection.
type Decision struct {
	SessionID   string
	Reason      admission.Reason
	Reservation Reservation
}

// Plan contains input-order decisions and the hypothetical updated snapshot. The
// caller must commit against BasedOnRevision; neither snapshot is a durable ledger.
type Plan struct {
	BasedOnRevision uint64
	Next            FleetSnapshot
	Decisions       []Decision
}

// Schedule performs best-fit packing in request order with stable host/engine ties.
// Invalid inventory rejects the whole call, so no decision can trust ambiguous capacity.
func Schedule(fleet FleetSnapshot, profiles map[string]admission.Profile, requests []Request) (Plan, error) {
	if err := validate(fleet); err != nil {
		return Plan{}, err
	}
	next := fleet
	next.Hosts = slices.Clone(fleet.Hosts)
	next.Reservations = slices.Clone(fleet.Reservations)
	for i := range next.Hosts {
		next.Hosts[i].Engines = slices.Clone(next.Hosts[i].Engines)
		slices.SortFunc(next.Hosts[i].Engines, func(a, b Engine) int { return compare(a.ID, b.ID) })
	}
	slices.SortFunc(next.Hosts, func(a, b Host) int { return compare(a.ID, b.ID) })
	seen := make(map[string]bool)
	for _, reservation := range next.Reservations {
		seen[reservation.SessionID] = true
	}
	plan := Plan{BasedOnRevision: fleet.Revision}
	for _, request := range requests {
		decision := Decision{SessionID: request.SessionID}
		profile, exists := profiles[request.ProfileKey]
		switch {
		case request.SessionID == "" || request.Pool == "" || request.Zone == "" || request.Transport == "":
			decision.Reason = admission.InvalidRequest
		case seen[request.SessionID]:
			decision.Reason = admission.DuplicateSession
		case !exists || profile.Key != request.ProfileKey:
			decision.Reason = admission.InvalidProfile
		case profile.Validate() != admission.Allowed:
			decision.Reason = profile.Validate()
		case profile.Transport != request.Transport:
			decision.Reason = admission.NoEligibleHost
		default:
			decision = place(&next, profile, request)
		}
		if decision.Reason == admission.Allowed {
			seen[request.SessionID] = true
			next.Reservations = append(next.Reservations, decision.Reservation)
		}
		plan.Decisions = append(plan.Decisions, decision)
	}
	plan.Next = next
	return plan, nil
}

func compare(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

type candidate struct {
	host, engine int
	bytes, free  uint64
}

func place(fleet *FleetSnapshot, profile admission.Profile, request Request) Decision {
	decision := Decision{SessionID: request.SessionID, Reason: admission.NoEligibleHost}
	best := candidate{host: -1}
	native := profile.MultiSession && profile.PauseCapable && !request.Isolation
	newEngineAvailable := !native || !engineExists(*fleet, "engine:"+request.SessionID)
	for hi, host := range fleet.Hosts {
		if !host.Healthy || host.Cordoned || host.Exclusive || host.Pool != request.Pool || host.Zone != request.Zone || host.GPUClass != profile.GPUClass {
			continue
		}
		decision.Reason = admission.Capacity
		// No pause means no packing, even when an engine advertises multiple sessions.
		if !profile.PauseCapable && host.ReservedBytes != 0 {
			continue
		}
		bytes := profile.FixedBytes + profile.SessionP95Bytes
		if native {
			bytes = profile.NativeBudgetBytes
		}
		consider := func(engine int, added uint64) {
			free := admission.Limit(host.MemoryBytes) - host.ReservedBytes - added
			c := candidate{host: hi, engine: engine, bytes: added, free: free}
			if betterCandidate(*fleet, c, best) {
				best = c
			}
		}
		if native {
			for ei, engine := range host.Engines {
				if engine.ProfileKey == profile.Key && engine.Healthy && engine.BudgetBytes == profile.NativeBudgetBytes && engine.SessionCap == profile.NativeSessionCap && engine.ActiveSessions < engine.SessionCap {
					consider(ei, 0)
				}
			}
		}
		if admission.Fits(host.MemoryBytes, host.ReservedBytes, bytes) && newEngineAvailable {
			consider(-1, bytes)
		}
	}
	if best.host < 0 {
		return decision
	}
	host := &fleet.Hosts[best.host]
	reservation := Reservation{SessionID: request.SessionID, HostID: host.ID, ProfileKey: profile.Key, Bytes: best.bytes, Exclusive: !profile.PauseCapable}
	if native {
		if best.engine >= 0 {
			host.Engines[best.engine].ActiveSessions++
			reservation.EngineID = host.Engines[best.engine].ID
		} else {
			reservation.EngineID = "engine:" + request.SessionID
			host.Engines = append(host.Engines, Engine{ID: reservation.EngineID, ProfileKey: profile.Key, BudgetBytes: profile.NativeBudgetBytes, SessionCap: profile.NativeSessionCap, ActiveSessions: 1, Healthy: true})
		}
	}
	host.ReservedBytes += best.bytes
	host.Exclusive = reservation.Exclusive
	decision.Reason, decision.Reservation = admission.Allowed, reservation
	return decision
}

func betterCandidate(fleet FleetSnapshot, a, b candidate) bool {
	if b.host < 0 {
		return true
	}
	if (a.bytes == 0) != (b.bytes == 0) {
		return a.bytes == 0
	}
	if a.free != b.free {
		return a.free < b.free
	}
	return lessCandidate(fleet, a, b)
}

func lessCandidate(fleet FleetSnapshot, a, b candidate) bool {
	ah, bh := fleet.Hosts[a.host], fleet.Hosts[b.host]
	if ah.ID != bh.ID {
		return ah.ID < bh.ID
	}
	// Prefer reusing a container over opening another with equal remaining space.
	if a.engine < 0 || b.engine < 0 {
		return a.engine > b.engine
	}
	return ah.Engines[a.engine].ID < bh.Engines[b.engine].ID
}

func engineExists(fleet FleetSnapshot, id string) bool {
	for _, host := range fleet.Hosts {
		for _, engine := range host.Engines {
			if engine.ID == id {
				return true
			}
		}
	}
	return false
}

func validate(fleet FleetSnapshot) error {
	hosts, engines, sessions := map[string]Host{}, map[string]Engine{}, map[string]bool{}
	engineHosts := map[string]string{}
	processBytes := map[string]uint64{}
	for _, host := range fleet.Hosts {
		if host.ID == "" || hosts[host.ID].ID != "" || host.Pool == "" || host.Zone == "" || host.GPUClass == "" || host.MemoryBytes == 0 || host.ReservedBytes >= admission.Limit(host.MemoryBytes) {
			return fmt.Errorf("placement: invalid host inventory %q", host.ID)
		}
		hosts[host.ID] = host
		var engineBytes uint64
		for _, engine := range host.Engines {
			if engine.ID == "" || engines[engine.ID].ID != "" || engine.ProfileKey == "" || engine.BudgetBytes == 0 || engine.SessionCap == 0 || engine.ActiveSessions > engine.SessionCap || engine.BudgetBytes > host.ReservedBytes-engineBytes {
				return fmt.Errorf("placement: invalid engine inventory %q", engine.ID)
			}
			engines[engine.ID] = engine
			engineHosts[engine.ID] = host.ID
			engineBytes += engine.BudgetBytes
		}
	}
	for _, reservation := range fleet.Reservations {
		if reservation.SessionID == "" || sessions[reservation.SessionID] || hosts[reservation.HostID].ID == "" || reservation.ProfileKey == "" {
			return fmt.Errorf("placement: invalid reservation %q", reservation.SessionID)
		}
		host := hosts[reservation.HostID]
		if reservation.EngineID != "" {
			engine := engines[reservation.EngineID]
			if engineHosts[reservation.EngineID] != host.ID || engine.ProfileKey != reservation.ProfileKey || (reservation.Bytes != 0 && reservation.Bytes != engine.BudgetBytes) {
				return fmt.Errorf("placement: invalid engine reservation %q", reservation.SessionID)
			}
		} else {
			if reservation.Bytes == 0 || reservation.Bytes > host.ReservedBytes-processBytes[host.ID] {
				return fmt.Errorf("placement: invalid process reservation %q", reservation.SessionID)
			}
			processBytes[host.ID] += reservation.Bytes
		}
		if reservation.Exclusive && !host.Exclusive {
			return fmt.Errorf("placement: missing host exclusivity %q", reservation.SessionID)
		}
		sessions[reservation.SessionID] = true
	}
	for _, host := range fleet.Hosts {
		remaining := host.ReservedBytes - processBytes[host.ID]
		for _, engine := range host.Engines {
			if engine.BudgetBytes > remaining {
				return fmt.Errorf("placement: under-reserved host %q", host.ID)
			}
			remaining -= engine.BudgetBytes
		}
	}
	return nil
}
