package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
)

func TestPlacementCUDAFactsReadTheCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(profiles ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"profiles":[`+strings.Join(profiles, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h100 := `{"name":"nebius-h100","provider":"nebius","pricing":{"instance_micros_per_hour":1},"cuda":{"driver_max":"12.9"},"config":{"gpu":{"type":"H100","count":1}}}`
	cpu := `{"name":"aws-cpu","provider":"ec2","pricing":{"instance_micros_per_hour":1},"config":{}}`
	l4 := `{"name":"aws-l4","provider":"ec2","pricing":{"instance_micros_per_hour":1},"config":{"gpu":{"type":"L4","count":1}}}`
	pool := `{"name":"pool","provider":"hostpool","pricing":{"instance_micros_per_hour":1},"config":{"pool":"p"}}`
	write(h100, cpu, l4, pool)
	facts, err := placementCUDAFacts(path)
	want := []appdir.PlacementCUDA{
		{Name: "nebius-h100", Provider: "nebius", GPU: appspec.GPU{Type: "H100", Count: 1}, DriverMax: appspec.CUDAVersion{Major: 12, Minor: 9}},
		{Name: "aws-l4", Provider: "aws", GPU: appspec.GPU{Type: "L4", Count: 1}},
		{Name: "pool", Provider: "hostpool", AnyRevision: true},
	}
	if err != nil || len(facts) != len(want) {
		t.Fatalf("facts %+v %v", facts, err)
	}
	for i := range want {
		if facts[i] != want[i] {
			t.Errorf("fact %d: %+v, want %+v", i, facts[i], want[i])
		}
	}
	for _, bad := range []string{`{"driver_max":"thirteen"}`, `{"driver_max":"12.9","forward_compatible_major":12}`, `{"driver_max":"12.9","extra":1}`} {
		write(strings.Replace(h100, `{"driver_max":"12.9"}`, bad, 1))
		if _, err := placementCUDAFacts(path); err == nil {
			t.Errorf("cuda %s accepted", bad)
		}
	}
	// The controller reads the same catalog and refuses a malformed fact too.
	broken := `{"profiles":[` + strings.Replace(h100, `"12.9"`, `"x"`, 1) + `]}`
	if _, err := parseProviderPlacements(strings.NewReader(broken), nil, "", controllerProviderAdapters(dockerprov.Config{}, nil), true); err == nil ||
		!strings.Contains(err.Error(), "driver_max") {
		t.Fatalf("controller accepted a malformed CUDA fact: %v", err)
	}
}

// ADR-146: the controller keeps each selected placement's driver fact for its allocator.
func TestControllerPlacementsCarryTheirDriverFact(t *testing.T) {
	cpu := `{"name":"aws-cpu","provider":"ec2","pricing":{"instance_micros_per_hour":1},"cuda":{"driver_max":"13.2","forward_compatible_major":14},"config":{}}`
	catalog := `{"profiles":[` + cpu + `]}`
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	ec2 := adapters["ec2"]
	ec2.Configure = func(json.RawMessage) (registry.Factory, error) { return nil, nil }
	adapters["ec2"] = ec2
	placements, err := parseProviderPlacements(strings.NewReader(catalog), nil, "", adapters, true)
	if err != nil || len(placements) != 1 {
		t.Fatalf("%+v %v", placements, err)
	}
	if got := placements[0].cuda; got.driverMax != (appspec.CUDAVersion{Major: 13, Minor: 2}) || got.forward != 14 {
		t.Fatalf("driver fact %+v", got)
	}
}
