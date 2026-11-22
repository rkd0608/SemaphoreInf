package appdir

import (
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// namedFake is a prepared provider that declares its platform name and profile GPU.
type namedFake struct {
	*preparedFake
	name string
	gpu  appspec.GPU
}

func (p *namedFake) ProviderName() string    { return p.name }
func (p *namedFake) ProfileGPU() appspec.GPU { return p.gpu }

// A revision placed only on a provider it does not allow is refused before any intent or
// provider call (ADR-104, P22-B1 acceptance).
func TestPgRevisionAllowListRefusesBeforeIntent(t *testing.T) {
	provider := &namedFake{preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}, name: "aws"}
	f := newPreparedFleetWith(t, provider)
	stage := func(name string, providers ...string) string {
		t.Helper()
		spec := f.spec
		spec.Placement = &appspec.Placement{Providers: providers}
		candidate, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, name, f.specJSON(spec), f.digest(spec), nil, f.proof)
		if err != nil {
			t.Fatal(err)
		}
		f.prepare(candidate.RevisionID)
		return candidate.RevisionID
	}
	nebiusOnly := stage("nebius-only", "nebius")
	if _, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, nebiusOnly, 1); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("revision not allowing aws: %v", err)
	}
	report, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.CandidateAllocated != 0 {
		t.Fatalf("scale placed a disallowed revision: %+v %v", report, err)
	}
	var intents int
	if err := f.s.pool.QueryRow(f.ctx, "SELECT count(*) FROM app_allocations WHERE org_revision_id=$1", nebiusOnly).Scan(&intents); err != nil || intents != 0 {
		t.Fatalf("refusal wrote %d intents: %v", intents, err)
	}
	provider.mu.Lock()
	for _, rev := range provider.revisions {
		if rev == nebiusOnly {
			t.Fatal("the disallowed revision reached the provider")
		}
	}
	provider.mu.Unlock()
	// A provider that does not declare its name cannot satisfy an allow-list.
	if err := CheckPreparedPlacement(provider.preparedFake, appspec.Spec{Protocol: "websocket", Placement: &appspec.Placement{Providers: []string{"aws"}}}); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("unnamed provider: %v", err)
	}
	both := stage("aws-or-nebius", "aws", "nebius")
	alloc, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, both, 1)
	provider.mu.Lock()
	launched := provider.revisions[alloc.ID]
	provider.mu.Unlock()
	if err != nil || launched != both {
		t.Fatalf("allowed revision did not launch: %+v %v", alloc, err)
	}
}

func TestRevisionGPUAllowList(t *testing.T) {
	provider := &namedFake{
		preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}, name: "nebius",
		gpu: appspec.GPU{Type: "L40S", Count: 1},
	}
	spec := appspec.Spec{Protocol: "websocket", GPU: appspec.GPU{Type: "L4", Count: 1}}
	if err := CheckPreparedPlacement(provider, spec); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("L4-only revision on L40S: %v", err)
	}
	spec.Placement = &appspec.Placement{GPUTypes: []string{"L4", "L40S"}}
	if err := CheckPreparedPlacement(provider, spec); err != nil {
		t.Fatalf("revision allowing L40S: %v", err)
	}
	spec.GPU.Count = 2
	if err := CheckPreparedPlacement(provider, spec); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("count mismatch: %v", err)
	}
}

// CORE-03f: a prepared worker may serve an HTTP-streaming revision; a transport the platform
// does not implement is still refused before any reservation.
func TestPreparedPlacementServesHTTPStreaming(t *testing.T) {
	provider := &namedFake{
		preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}, name: "nebius",
	}
	if err := CheckPreparedPlacement(provider, appspec.Spec{Protocol: "http_stream"}); err != nil {
		t.Fatalf("http_stream revision refused: %v", err)
	}
	if err := CheckPreparedPlacement(provider, appspec.Spec{Protocol: "grpc"}); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("unsupported transport accepted: %v", err)
	}
}
