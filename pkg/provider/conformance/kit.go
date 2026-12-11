package conformance

import (
	"context"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The provider conformance kit (ADR-104, PROV-07). An adapter's test package supplies a
// Fixture: the adapter wired to an in-memory recorded fake of its provider that speaks the
// provider's real request and reply shapes. Run checks the shared contract and fault matrix.

// Fault is one provider misbehaviour a fixture can arm for its next matching call.
type Fault int

const (
	// LostCreateReply: the provider makes the machine, then the reply is lost.
	LostCreateReply Fault = iota
	// RefuseCapacity, RefuseQuota and RefuseInvalidProfile: a definite refusal; nothing made.
	RefuseCapacity
	RefuseQuota
	RefuseInvalidProfile
	// PagedListing: listings return an empty first page and one resource per page after it.
	PagedListing
	// SlowTermination: a terminated machine reports stopping until Settle.
	SlowTermination
	// ChildDeleteFailsOnce: the next child deletion fails without deleting.
	ChildDeleteFailsOnce
)

// Fixture is an adapter and its provider's recorded fake. A fresh fixture holds no machines.
type Fixture interface {
	Adapter() Machine
	// Request is a valid prepared create request for this fixture's cluster.
	Request() appdir.CreateRequest
	// Inject arms a fault.
	Inject(Fault)
	// Machines counts machines the fake holds that are not yet terminated, in any cluster.
	Machines() int
	// AddForeign adds a running machine of another cluster and one carrying no ownership tag.
	AddForeign()
	// Settle completes any termination still in progress.
	Settle()
	// UnknownRef is a well-formed reference the provider has never issued.
	UnknownRef() string
	// DetachedChildren reports whether a terminated machine leaves owned children (EC2 volumes)
	// for the allocator to delete; false when the provider deletes them with the machine.
	DetachedChildren() bool
}

// Identity is an adapter's worker identity verifier and its fixture's proofs.
type Identity interface {
	Verifier() interface {
		VerifyWorker(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)
	}
	// Challenge is a challenge for a worker the fake holds; Prove makes its genuine proof.
	Challenge() appdir.WorkerChallenge
	Prove(appdir.WorkerChallenge) string
	// ProveOther proves a different machine of the same provider.
	ProveOther(appdir.WorkerChallenge) string
	// Route is the route the verifier must return for the genuine proof.
	Route() appdir.WorkerRoute
}

// Run checks the contract and the fault matrix, each on a fresh fixture.
func Run(t *testing.T, fresh func(*testing.T) Fixture) {
	t.Run("lifecycle", func(t *testing.T) {
		f := fresh(t)
		checkLifecycle(t, f.Adapter(), f.Request(), false, f.DetachedChildren())
	})
	t.Run("lost create reply", func(t *testing.T) {
		f := fresh(t)
		f.Inject(LostCreateReply)
		checkLifecycle(t, f.Adapter(), f.Request(), true, f.DetachedChildren())
		if n := f.Machines(); n != 0 {
			t.Fatalf("%d machines left after the lifecycle", n)
		}
	})
	t.Run("repeated create makes one machine", func(t *testing.T) { checkRepeatedCreate(t, fresh(t)) })
	for _, c := range []struct {
		name  string
		fault Fault
		want  appdir.ProviderCreateFailure
	}{
		{"capacity refusal", RefuseCapacity, appdir.ProviderCapacityUnavailable},
		{"quota refusal", RefuseQuota, appdir.ProviderQuotaExceeded},
		{"invalid profile refusal", RefuseInvalidProfile, appdir.ProviderInvalidProfile},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := fresh(t)
			if opaque, ok := f.(interface{ OpaqueCreateRefusals() bool }); ok && opaque.OpaqueCreateRefusals() && c.fault != RefuseInvalidProfile {
				t.Skip("provider has no stable capacity/quota error discriminator; generic refusal is tested separately")
			}
			checkRefusal(t, f, c.fault, c.want)
		})
	}
	t.Run("paged listing", func(t *testing.T) {
		f := fresh(t)
		f.Inject(PagedListing)
		checkLifecycle(t, f.Adapter(), f.Request(), false, f.DetachedChildren())
	})
	t.Run("foreign machines are never claimed", func(t *testing.T) { checkForeign(t, fresh(t)) })
	t.Run("termination in progress", func(t *testing.T) { checkSlowTermination(t, fresh(t)) })
	t.Run("child deletion retried", func(t *testing.T) {
		f := fresh(t)
		if !f.DetachedChildren() {
			t.Skip("the provider deletes owned children with the machine")
		}
		checkChildRetry(t, f)
	})
	t.Run("unknown reference", func(t *testing.T) {
		f := fresh(t)
		if r, found, err := f.Adapter().InspectRef(t.Context(), f.UnknownRef()); err != nil || found {
			t.Fatalf("unknown reference: %+v %t %v", r, found, err)
		}
	})
}

func create(t *testing.T, f Fixture) (appdir.CreateRequest, appdir.ProviderResource) {
	t.Helper()
	req := f.Request()
	if _, err := f.Adapter().CreatePreparedRevision(t.Context(), req); err != nil {
		t.Fatalf("create: %v", err)
	}
	nodes, err := f.Adapter().InspectAllocation(t.Context(), req.Cluster, req.AllocationID)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("inspect after create: %+v %v", nodes, err)
	}
	return req, nodes[0]
}

func checkRepeatedCreate(t *testing.T, f Fixture) {
	req := f.Request()
	first, err := f.Adapter().CreatePreparedRevision(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.Adapter().CreatePreparedRevision(t.Context(), req)
	if err != nil || second.Ref != first.Ref || f.Machines() != 1 {
		t.Fatalf("repeated create: %+v then %+v, %d machines, %v", first, second, f.Machines(), err)
	}
}

func checkRefusal(t *testing.T, f Fixture, fault Fault, want appdir.ProviderCreateFailure) {
	f.Inject(fault)
	req := f.Request()
	result, err := f.Adapter().CreatePreparedRevision(t.Context(), req)
	if got := appdir.ClassifyProviderCreate(err); got != want || result.Ref != "" {
		t.Fatalf("refusal classified %q (want %q): %+v %v", got, want, result, err)
	}
	if nodes, err := f.Adapter().InspectAllocation(t.Context(), req.Cluster, req.AllocationID); err != nil || len(nodes) != 0 || f.Machines() != 0 {
		t.Fatalf("a refused create left a machine: %+v %d %v", nodes, f.Machines(), err)
	}
}

func checkForeign(t *testing.T, f Fixture) {
	f.AddForeign()
	req, node := create(t, f)
	listed, err := f.Adapter().List(t.Context(), req.Cluster)
	if err != nil || len(listed) != 1 || listed[0].Ref != node.Ref {
		t.Fatalf("listing claimed a foreign machine: %+v %v", listed, err)
	}
}

func checkSlowTermination(t *testing.T, f Fixture) {
	_, node := create(t, f)
	f.Inject(SlowTermination)
	if err := f.Adapter().Terminate(t.Context(), node.Ref); err != nil {
		t.Fatal(err)
	}
	mid, found, err := f.Adapter().InspectRef(t.Context(), node.Ref)
	if err != nil || !found || mid.ObservedPhase() == appdir.PhaseTerminal {
		t.Fatalf("a termination in progress was reported terminal: %+v %t %v", mid, found, err)
	}
	if err := f.Adapter().Terminate(t.Context(), node.Ref); err != nil {
		t.Fatalf("repeated terminate during shutdown: %v", err)
	}
	f.Settle()
	done, found, err := f.Adapter().InspectRef(t.Context(), node.Ref)
	if err != nil || (found && done.ObservedPhase() != appdir.PhaseTerminal) {
		t.Fatalf("settled termination not terminal: %+v %t %v", done, found, err)
	}
}

func checkChildRetry(t *testing.T, f Fixture) {
	req, node := create(t, f)
	if err := f.Adapter().Terminate(t.Context(), node.Ref); err != nil {
		t.Fatal(err)
	}
	children, err := f.Adapter().InspectChildren(t.Context(), req.Cluster, req.AllocationID)
	if err != nil || len(children) == 0 {
		t.Fatalf("expected a detached child: %+v %v", children, err)
	}
	f.Inject(ChildDeleteFailsOnce)
	if err := f.Adapter().DeleteChild(t.Context(), children[0]); err == nil {
		t.Fatal("a failed child deletion reported success")
	}
	if still, err := f.Adapter().InspectChildren(t.Context(), req.Cluster, req.AllocationID); err != nil || len(still) != len(children) {
		t.Fatalf("a failed deletion changed the inventory: %+v %v", still, err)
	}
	for _, c := range children {
		if err := f.Adapter().DeleteChild(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := f.Adapter().InspectChildren(t.Context(), req.Cluster, req.AllocationID); err != nil || len(left) != 0 {
		t.Fatalf("children left after retry: %+v %v", left, err)
	}
}

// CheckIdentity checks the adapter's worker identity verifier against its fixture.
func CheckIdentity(t *testing.T, id Identity) {
	t.Helper()
	ctx := t.Context()
	v, q := id.Verifier(), id.Challenge()
	route, err := v.VerifyWorker(ctx, q, id.Prove(q))
	if err != nil || route != id.Route() || route.Validate() != nil {
		t.Fatalf("genuine proof: %+v %v (want %+v)", route, err, id.Route())
	}
	other := q
	other.Nonce += "x"
	for name, proof := range map[string]string{
		"another machine":   id.ProveOther(q),
		"another challenge": id.Prove(other),
		"empty":             "",
	} {
		if r, err := v.VerifyWorker(ctx, q, proof); err == nil {
			t.Errorf("%s proof accepted: %+v", name, r)
		}
	}
}
