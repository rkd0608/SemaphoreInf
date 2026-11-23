package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nebius/gosdk/auth"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
)

const nebiusArtifacts = `{"endpoint":"https://storage.eu-north1.nebius.cloud","region":"eu-north1","bucket":"sema-artifacts","credentials_env":"SEMA_PLACEMENT_NEBIUS_S3"}`

func TestCatalogArtifactStoreValidation(t *testing.T) {
	valid := catalogArtifactStore{
		Endpoint: "https://storage.eu-north1.nebius.cloud", Region: "eu-north1", Bucket: "sema-artifacts",
		CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_S3",
	}
	if err := valid.validate(); err != nil {
		t.Fatalf("valid store refused: %v", err)
	}
	for name, change := range map[string]func(*catalogArtifactStore){
		"plain http":           func(c *catalogArtifactStore) { c.Endpoint = "http://storage.example.test" },
		"endpoint path":        func(c *catalogArtifactStore) { c.Endpoint += "/bucket" },
		"no region":            func(c *catalogArtifactStore) { c.Region = "" },
		"bad bucket":           func(c *catalogArtifactStore) { c.Bucket = "Bad_Bucket" },
		"platform credentials": func(c *catalogArtifactStore) { c.CredentialsEnv = platformArtifactPrefix },
		"foreign env name":     func(c *catalogArtifactStore) { c.CredentialsEnv = "AWS_ACCESS_KEY_ID" },
	} {
		c := valid
		change(&c)
		if c.validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestPlacementArtifactStoresUseEachPlacementsOwnCredentials(t *testing.T) {
	placements := []catalogPlacement{
		{name: "aws-l4", provider: "ec2"},
		{name: "nebius-l40s", provider: "nebius", artifacts: &catalogArtifactStore{
			Endpoint: "https://storage.eu-north1.nebius.cloud", Region: "eu-north1", Bucket: "sema-artifacts",
			CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_S3",
		}},
	}
	platformCalls := 0
	platform := func() (*appartifact.ObjectStore, error) {
		platformCalls++
		return s3ArtifactStore("https://s3.us-east-1.amazonaws.com", "us-east-1", "platform", platformArtifactPrefix)
	}
	t.Setenv("SEMA_ARTIFACT_S3_ACCESS_KEY", "platform-key")
	t.Setenv("SEMA_ARTIFACT_S3_SECRET_KEY", "platform-secret")
	// The placement's own keys are missing: the fleet does not start with the platform's keys.
	if _, err := placementArtifactStores(placements, platform); err == nil {
		t.Fatal("a placement store was built without its own credentials")
	}
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY", "nebius-key")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY", "nebius-secret")
	stores, err := placementArtifactStores(placements, platform)
	if err != nil || len(stores) != 1 || platformCalls != 2 {
		t.Fatalf("stores=%v err=%v platform reads=%d", stores, err, platformCalls)
	}
	nebius := stores["nebius-l40s"]
	if nebius.Provider != "nebius" || nebius.Source == nil || nebius.Target == nil || nebius.Source == nebius.Target {
		t.Fatalf("nebius store %+v", nebius)
	}
	// A fleet whose placements all read the platform store needs no platform credentials.
	failing := func() (*appartifact.ObjectStore, error) { return nil, errors.New("no platform store") }
	if stores, err := placementArtifactStores(placements[:1], failing); err != nil || len(stores) != 0 {
		t.Fatalf("plain fleet: %v %v", stores, err)
	}
}

func TestProviderCatalogCarriesPlacementArtifacts(t *testing.T) {
	profile := `{"name":"nebius-cpu","provider":"nebius","pricing":{"instance_micros_per_hour":1},` +
		`"artifacts":` + nebiusArtifacts + `,"config":{}}`
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"profiles":[`+content+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The artifacts block is checked before the provider config, so a bad one names itself.
	write(strings.Replace(profile, "SEMA_PLACEMENT_NEBIUS_S3", platformArtifactPrefix, 1))
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	if _, err := readProviderPlacements(path, []string{"nebius-cpu"}, "", adapters); err == nil || !strings.Contains(err.Error(), "credentials_env") {
		t.Fatalf("platform prefix accepted: %v", err)
	}
	write(strings.Replace(profile, `"credentials_env"`, `"secret_key":"x","credentials_env"`, 1))
	if _, err := readProviderPlacements(path, []string{"nebius-cpu"}, "", adapters); err == nil {
		t.Fatal("a credential field in the catalog was accepted")
	}
}

func TestAPIPlacementArtifactStoresReadOnlyTheArtifactsBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"profiles":[`+content+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The API never configures providers: an EC2 profile with an empty config is ignored.
	plain := `{"name":"aws-l4","provider":"ec2","pricing":{"instance_micros_per_hour":1},"config":{}}`
	nebius := `{"name":"nebius-l40s","provider":"nebius","pricing":{"instance_micros_per_hour":1},"artifacts":` + nebiusArtifacts + `,"config":{}}`
	write(plain)
	if _, err := apiPlacementArtifactStores(path); err == nil {
		t.Fatal("a catalog with no artifact stores was accepted")
	}
	write(plain + "," + nebius)
	if _, err := apiPlacementArtifactStores(path); err == nil {
		t.Fatal("a placement store was built without its own credentials")
	}
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY", "nebius-key")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY", "nebius-secret")
	stores, err := apiPlacementArtifactStores(path)
	if err != nil || len(stores) != 1 || stores["nebius-l40s"] == nil {
		t.Fatalf("stores %v %v", stores, err)
	}
	write(nebius + "," + nebius)
	if _, err := apiPlacementArtifactStores(path); err == nil {
		t.Fatal("a duplicate placement was accepted")
	}
}

func TestPlacementRegistryNeedsItsOwnRepositoryAndCredentials(t *testing.T) {
	store := catalogArtifactStore{
		Endpoint: "https://storage.eu-north1.nebius.cloud", Region: "eu-north1", Bucket: "sema-artifacts",
		CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_S3",
		Registry:       &catalogImageRegistry{Repository: "cr.eu-north1.nebius.cloud/reg/apps", CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_CR"},
	}
	if err := store.validate(); err != nil {
		t.Fatalf("valid registry refused: %v", err)
	}
	for name, change := range map[string]func(*catalogImageRegistry){
		"tagged repository":      func(r *catalogImageRegistry) { r.Repository += ":latest" },
		"pinned repository":      func(r *catalogImageRegistry) { r.Repository += "@sha256:" + strings.Repeat("a", 64) },
		"no registry host":       func(r *catalogImageRegistry) { r.Repository = "apps" },
		"platform credentials":   func(r *catalogImageRegistry) { r.CredentialsEnv = platformArtifactPrefix },
		"object store prefix":    func(r *catalogImageRegistry) { r.CredentialsEnv = "SEMA_PLACEMENT_NEBIUS_S3" },
		"foreign variable names": func(r *catalogImageRegistry) { r.CredentialsEnv = "DOCKER_PASSWORD" },
	} {
		registry := *store.Registry
		change(&registry)
		c := store
		c.Registry = &registry
		if c.validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	placements := []catalogPlacement{{name: "nebius-l40s", provider: "nebius", artifacts: &store}}
	platform := func() (*appartifact.ObjectStore, error) {
		return s3ArtifactStore("https://s3.us-east-1.amazonaws.com", "us-east-1", "platform", platformArtifactPrefix)
	}
	t.Setenv("SEMA_ARTIFACT_S3_ACCESS_KEY", "platform-key")
	t.Setenv("SEMA_ARTIFACT_S3_SECRET_KEY", "platform-secret")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY", "nebius-key")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY", "nebius-secret")
	if _, err := placementArtifactStores(placements, platform); err == nil {
		t.Fatal("a placement registry was configured without its own credentials")
	}
	t.Setenv("SEMA_PLACEMENT_NEBIUS_CR_USERNAME", "nebius-registry")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_CR_PASSWORD", "nebius-registry-secret")
	stores, err := placementArtifactStores(placements, platform)
	if err != nil || stores["nebius-l40s"].Images == nil {
		t.Fatalf("registry mirror not configured: %+v %v", stores, err)
	}
}

// R6 per-run credentials (user decision 2026-11-22): a Nebius placement's registry may
// authenticate as the controller's service account with fresh IAM tokens, instead of a
// static username and password in the environment.
func TestNebiusRegistryCanUseTheServiceAccount(t *testing.T) {
	store := catalogArtifactStore{
		Endpoint: "https://storage.eu-north1.nebius.cloud", Region: "eu-north1", Bucket: "sema-artifacts",
		CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_S3",
		Registry:       &catalogImageRegistry{Repository: "cr.eu-north1.nebius.cloud/reg/apps", Auth: registryAuthNebiusServiceAccount},
	}
	if err := store.validate(); err != nil {
		t.Fatalf("service-account registry refused: %v", err)
	}
	for name, r := range map[string]catalogImageRegistry{
		"both modes":        {Repository: store.Registry.Repository, Auth: registryAuthNebiusServiceAccount, CredentialsEnv: "SEMA_PLACEMENT_NEBIUS_CR"},
		"neither mode":      {Repository: store.Registry.Repository},
		"unknown auth":      {Repository: store.Registry.Repository, Auth: "magic"},
		"not a nebius host": {Repository: "123.dkr.ecr.us-east-1.amazonaws.com/apps", Auth: registryAuthNebiusServiceAccount},
	} {
		c := store
		c.Registry = &r
		if c.validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	platform := func() (*appartifact.ObjectStore, error) {
		return s3ArtifactStore("https://s3.us-east-1.amazonaws.com", "us-east-1", "platform", platformArtifactPrefix)
	}
	t.Setenv("SEMA_ARTIFACT_S3_ACCESS_KEY", "platform-key")
	t.Setenv("SEMA_ARTIFACT_S3_SECRET_KEY", "platform-secret")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_ACCESS_KEY", "nebius-key")
	t.Setenv("SEMA_PLACEMENT_NEBIUS_S3_SECRET_KEY", "nebius-secret")
	called := 0
	nebiusRegistryTokens = func() (nebiusprov.TokenSource, error) { called++; return fakeTokens{}, nil }
	t.Cleanup(func() { nebiusRegistryTokens = defaultNebiusRegistryTokens })
	if _, err := placementArtifactStores([]catalogPlacement{{name: "aws-l4", provider: "ec2", artifacts: &store}}, platform); err == nil {
		t.Fatal("an AWS placement used the Nebius service account for its registry")
	}
	stores, err := placementArtifactStores([]catalogPlacement{{name: "nebius-cpu", provider: "nebius", artifacts: &store}}, platform)
	if err != nil || stores["nebius-cpu"].Images == nil || called != 1 {
		t.Fatalf("service-account mirror not configured: %+v %v (token sources %d)", stores, err, called)
	}
}

type fakeTokens struct{}

func (fakeTokens) BearerToken(context.Context) (auth.BearerToken, error) {
	return auth.BearerToken{Token: "t"}, nil
}
