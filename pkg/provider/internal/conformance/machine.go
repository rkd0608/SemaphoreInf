// Package conformance contains the shared contract checks for prepared provider adapters.
package conformance

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type Machine interface {
	appdir.PreparedRevisionProvider
	appdir.ProfiledProvider
	appdir.Inspector
	appdir.ChildInventory
}

// CheckLifecycle exercises a prepared adapter against its recorded, isolated provider
// fixture. The fixture starts empty, makes the worker visible to direct inspection
// immediately, and returns terminal state and a detached child after terminate.
// In a lost-reply fixture the provider creates the worker before dropping the reply.
func CheckLifecycle(t *testing.T, p Machine, req appdir.CreateRequest, lostReply bool) {
	checkLifecycle(t, p, req, lostReply, true)
}

// checkLifecycle is CheckLifecycle for providers that may differ in two ways (ADR-104): a
// deleted machine may vanish (authoritative not-found) instead of reporting a terminal state,
// and a provider may delete owned disks with the machine (no detached child to clean).
func checkLifecycle(t *testing.T, p Machine, req appdir.CreateRequest, lostReply, detachedChild bool) {
	t.Helper()
	ctx := t.Context()
	before, err := p.InspectAllocation(ctx, req.Cluster, req.AllocationID)
	if err != nil || len(before) != 0 {
		t.Fatalf("expected an empty allocation before create: %+v %v", before, err)
	}
	result, err := p.CreatePreparedRevision(ctx, req)
	if lostReply {
		if appdir.ClassifyProviderCreate(err) != appdir.ProviderCreateAmbiguous || result.Ref != "" {
			t.Fatalf("lost create reply returned %+v %v", result, err)
		}
	} else if err != nil || result.Ref == "" {
		t.Fatalf("create returned %+v %v", result, err)
	}
	// Recover the identity without issuing a second create.
	observed, err := p.InspectAllocation(ctx, req.Cluster, req.AllocationID)
	if err != nil || len(observed) != 1 {
		t.Fatalf("expected exactly one allocated resource: %+v %v", observed, err)
	}
	node := observed[0]
	profile, placement := p.LaunchProfile()
	if node.AllocationID != req.AllocationID || node.Ref == "" || node.ObservedPhase() != appdir.PhaseRunning ||
		node.Profile != profile || node.Placement != placement || (!lostReply && node.Ref != result.Ref) {
		t.Fatalf("create and observed identity do not agree: %+v %+v", result, node)
	}
	listed, err := p.List(ctx, req.Cluster)
	if err != nil || len(listed) != 1 || listed[0] != node {
		t.Fatalf("cluster listing did not recover the same worker: %+v %v", listed, err)
	}
	if direct, found, err := p.InspectRef(ctx, node.Ref); err != nil || !found || direct != node {
		t.Fatalf("direct inspection did not confirm the worker: %+v %t %v", direct, found, err)
	}
	for range 2 {
		if err := p.Terminate(ctx, node.Ref); err != nil {
			t.Fatal(err)
		}
	}
	if terminal, found, err := p.InspectRef(ctx, node.Ref); err != nil || (found && terminal.ObservedPhase() != appdir.PhaseTerminal) {
		t.Fatalf("termination receipt lacks independent terminal evidence: %+v %t %v", terminal, found, err)
	}
	if !detachedChild {
		if children, err := p.InspectChildren(ctx, req.Cluster, req.AllocationID); err != nil || len(children) != 0 {
			t.Fatalf("owned children outlived the machine: %+v %v", children, err)
		}
		return
	}
	children, err := p.InspectChildren(ctx, req.Cluster, req.AllocationID)
	if err != nil || len(children) != 1 || !children[0].Deletable || children[0].Gone {
		t.Fatalf("terminal worker should retain a detached child: %+v %v", children, err)
	}
	for range 2 {
		if err := p.DeleteChild(ctx, children[0]); err != nil {
			t.Fatal(err)
		}
	}
	if remaining, err := p.InspectChildren(ctx, req.Cluster, req.AllocationID); err != nil || len(remaining) != 0 {
		t.Fatalf("owned child cleanup remains unresolved: %+v %v", remaining, err)
	}
}
