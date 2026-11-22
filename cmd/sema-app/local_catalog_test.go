package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

// R6 local rehearsal: the local stack runs a two-placement fleet (ADR-106) with local workers
// standing in for two clouds. Each placement has its own platform name, its own worker
// directory, and can be told to refuse new workers while a file exists (a definite capacity
// refusal, as a cloud gives), so MC-01..04 run before any spend.
func TestLocalCatalogPlacementsAreDistinctAndCanRefuse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:9")
	refuse := filepath.Join(dir, "refuse-b")
	catalog := filepath.Join(dir, "providers.json")
	profile := func(name, sim, extra string) string {
		return `{"name":"` + name + `","provider":"local","pricing":{"instance_micros_per_hour":23000},` +
			`"config":{"provider_name":"` + sim + `"` + extra + `}}`
	}
	write := func(entries ...string) {
		t.Helper()
		if err := os.WriteFile(catalog, []byte(`{"profiles":[`+strings.Join(entries, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapters := controllerProviderAdapters(dockerprov.Config{WorkDir: filepath.Join(dir, "workers")}, nil)
	write(profile("sim-a", "local-aws", ""), profile("sim-b", "local-nebius", `,"refuse_file":"`+refuse+`"`))
	placements, err := readProviderPlacements(catalog, []string{"sim-a", "sim-b"}, "", adapters)
	if err != nil || len(placements) != 2 {
		t.Fatalf("placements %+v %v", placements, err)
	}
	providers := make([]*localWorkerProvider, 2)
	for i, pl := range placements {
		made, err := pl.factory()
		if err != nil {
			t.Fatal(err)
		}
		providers[i] = made.(*localWorkerProvider)
	}
	if providers[0].ProviderName() != "local-aws" || providers[1].ProviderName() != "local-nebius" {
		t.Fatalf("names %q %q", providers[0].ProviderName(), providers[1].ProviderName())
	}
	if providers[0].cfg.WorkDir == providers[1].cfg.WorkDir {
		t.Fatal("two placements share a worker directory and would adopt each other's workers")
	}
	spec := appspec.Spec{Placement: &appspec.Placement{Providers: []string{"local-nebius"}}}
	if !spec.AllowsProvider(providers[1].ProviderName()) || spec.AllowsProvider(providers[0].ProviderName()) {
		t.Fatal("a revision limited to one simulated provider is not matched by name")
	}
	if err := os.WriteFile(refuse, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	req := appdir.CreateRequest{AllocationID: "a1", Revision: "r1", ResolvedImage: &appspec.ResolvedImage{}}
	_, err = providers[1].CreatePreparedRevision(context.Background(), req)
	if !errors.Is(err, appdir.ProviderCapacityUnavailable) {
		t.Fatalf("refusal file present: %v, want a capacity refusal", err)
	}
	for name, config := range map[string]string{
		"real cloud name":  `{"provider_name":"aws"}`,
		"empty name":       `{"provider_name":""}`,
		"path in name":     `{"provider_name":"local-../x"}`,
		"relative refusal": `{"provider_name":"local-x","refuse_file":"refuse"}`,
		"unknown field":    `{"provider_name":"local-x","surprise":1}`,
	} {
		write(`{"name":"bad","provider":"local","pricing":{"instance_micros_per_hour":1},"config":` + config + `}`)
		if _, err := readProviderPlacements(catalog, []string{"bad"}, "", adapters); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
