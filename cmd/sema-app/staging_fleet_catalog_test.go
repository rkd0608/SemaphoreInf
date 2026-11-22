package main

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

// The staging runner writes the fleet catalog in Python (infra/validation/staging_nebius.py);
// its test pins the same fixture byte for byte. This test reads that fixture through the
// controller's own catalog reader, so the two languages cannot drift apart (R6).
func TestStagingFleetCatalogFixture(t *testing.T) {
	const fixture = "../../infra/validation/testdata/staging-fleet-catalog.json"
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	placements, err := readProviderPlacements(fixture, []string{"aws-cpu", "nebius-cpu"}, "", adapters)
	if err != nil {
		t.Fatalf("the controller refuses the staging fleet catalog: %v", err)
	}
	if len(placements) != 2 || placements[0].provider != "ec2" || placements[1].provider != "nebius" {
		t.Fatalf("placements %+v", placements)
	}
	if placements[0].artifacts != nil {
		t.Fatal("the AWS placement must read the platform store")
	}
	nebius := placements[1]
	if nebius.artifacts == nil || nebius.artifacts.Registry == nil ||
		nebius.artifacts.Registry.Auth != registryAuthNebiusServiceAccount || nebius.artifacts.CredentialsEnv != "SEMA_PLACEMENT_NEBIUS_S3" {
		t.Fatalf("nebius artifacts %+v", nebius.artifacts)
	}
	if placements[0].pricing.InstanceMicrosPerHour >= nebius.pricing.InstanceMicrosPerHour || placements[0].maxAllocations != 2 {
		t.Fatalf("pricing or caps %+v %+v", placements[0], nebius)
	}
}
