package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
	"github.com/semaphoreinf/platform/pkg/provider/execprov"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
)

type providerFactory = registry.Factory

type controllerProviderAdapter = registry.Adapter

func controllerProviderAdapters(docker dockerprov.Config, command []string, stores ...*appdir.Store) map[string]controllerProviderAdapter {
	var hostStore *appdir.Store
	if len(stores) == 1 {
		hostStore = stores[0]
	}
	adapters := map[string]controllerProviderAdapter{
		"hostpool": hostPoolAdapter(hostStore),
		"docker":   {Version: registry.Version, Legacy: func() (appdir.Provider, error) { return dockerprov.New(docker) }},
		"exec":     {Version: registry.Version, Legacy: func() (appdir.Provider, error) { return execprov.New(command) }},
		"local": {
			Version: registry.Version, Legacy: func() (appdir.Provider, error) {
				binary, err := os.Executable()
				if err != nil {
					return nil, err
				}
				faults, err := parseLocalWorkerFaults(os.Getenv("SEMA_LOCAL_WORKER_FAULTS"))
				if err != nil {
					return nil, err
				}
				return newLocalWorkerProvider(localWorkerConfig{
					Binary: binary, APIURL: os.Getenv("SEMA_API_URL"), WorkDir: docker.WorkDir,
					Faults: faults,
				})
			},
			Configure: func(raw json.RawMessage) (providerFactory, error) {
				return configureLocalPlacement(raw, docker.WorkDir)
			},
		},
		"ec2": {
			Version: registry.Version, Legacy: func() (appdir.Provider, error) { return ec2Launcher() },
			Configure: configureEC2Provider, ConfigureVerifier: configureEC2Verifier,
			IdentityEnvironment: "SEMA_WORKER_EC2_REGION", IdentityPrefix: "ec2", Verifier: func(getenv func(string) string) (registry.WorkerVerifier, error) {
				return ec2WorkerVerifier(getenv("SEMA_WORKER_EC2_REGION"))
			},
		},
		// Nebius runs only from a catalog entry (ADR-104).
		"nebius":       {Version: registry.Version, Configure: configureNebiusProvider, ConfigureVerifier: configureNebiusVerifier, IdentityEnvironment: "SEMA_WORKER_NEBIUS_PROFILE_FILE", IdentityPrefix: "nebius", Verifier: func(getenv func(string) string) (registry.WorkerVerifier, error) { return nebiusWorkerVerifier(getenv) }},
		"scaleway":     {Version: registry.Version, Configure: scalewayProvider, ConfigureVerifier: configureScalewayVerifier, IdentityEnvironment: "SEMA_WORKER_SCALEWAY_PROFILE_FILE", IdentityPrefix: "scaleway", Verifier: scalewayVerifier},
		"digitalocean": {Version: registry.Version, Configure: digitalOceanProvider, ConfigureVerifier: configureDigitalOceanVerifier, IdentityEnvironment: "SEMA_WORKER_DIGITALOCEAN_PROFILE_FILE", IdentityPrefix: "digitalocean", Verifier: digitalOceanVerifier},
	}
	r := registry.New()
	for name, adapter := range adapters {
		if err := r.Register(name, adapter); err != nil {
			panic(err)
		}
	}
	return r.Adapters()
}

type catalogProfile struct {
	Name     string          `json:"name"`
	Provider string          `json:"provider"`
	Pricing  *appdir.Pricing `json:"pricing"`
	// MaxAllocations caps this placement in a fleet (ADR-106); zero uses --max-allocations.
	MaxAllocations int `json:"max_allocations,omitempty"`
	// Artifacts is the placement's own artifact store (ADR-112); omitted, its workers read the
	// platform store.
	Artifacts *catalogArtifactStore `json:"artifacts,omitempty"`
	// CUDA is the newest CUDA the placement's GPU driver supports, for the deploy preflight
	// (ADR-145); omitted, the placement's driver is unknown and never refuses an image.
	CUDA   *catalogCUDA    `json:"cuda,omitempty"`
	Config json.RawMessage `json:"config"`
}

// catalogPlacement is one selected catalog profile.
type catalogPlacement struct {
	name           string
	factory        providerFactory
	pricing        appdir.Pricing
	maxAllocations int
	provider       string
	artifacts      *catalogArtifactStore
	config         json.RawMessage
	// cuda is the placement's declared driver fact; the allocator routes by it (ADR-148).
	cuda parsedCUDA
}

// Cloud placements need the operational supply monitor, even for one profile.
// A placement with its own artifact store also needs the fleet's copy and grant path.
func needsFleetController(placements []catalogPlacement) bool {
	return len(placements) > 1 || (len(placements) == 1 && (placements[0].artifacts != nil || placements[0].provider != "local"))
}

var catalogProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func readProviderCatalog(path, selected, requestedProvider string, adapters map[string]controllerProviderAdapter) (providerFactory, appdir.Pricing, error) {
	placements, err := readProviderPlacements(path, []string{selected}, requestedProvider, adapters)
	if err != nil {
		return nil, appdir.Pricing{}, err
	}
	return placements[0].factory, placements[0].pricing, nil
}

// readProviderPlacements validates the whole catalog and returns the selected profiles in the
// order named. Several selected profiles form one fleet (ADR-106).
func readProviderPlacements(path string, selected []string, requestedProvider string, adapters map[string]controllerProviderAdapter) ([]catalogPlacement, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > 1<<20 {
		return nil, errors.New("provider catalog exceeds 1 MiB")
	}
	return parseProviderPlacements(io.LimitReader(file, (1<<20)+1), selected, requestedProvider, adapters, false)
}

func parseProviderPlacements(source io.Reader, selected []string, requestedProvider string, adapters map[string]controllerProviderAdapter, all bool) ([]catalogPlacement, error) {
	var catalog struct {
		Profiles []catalogProfile `json:"profiles"`
	}
	if err := decodeProviderConfig(source, &catalog); err != nil {
		return nil, fmt.Errorf("invalid provider catalog: %w", err)
	}
	if len(catalog.Profiles) > 64 {
		return nil, errors.New("provider catalog allows at most 64 profiles")
	}
	seen := make(map[string]bool, len(catalog.Profiles))
	byName := map[string]catalogPlacement{}
	providers := map[string]string{}
	for _, profile := range catalog.Profiles {
		if !catalogProfileName.MatchString(profile.Name) || seen[profile.Name] {
			return nil, errors.New("provider catalog requires unique lowercase profile names")
		}
		seen[profile.Name] = true
		adapter := adapters[profile.Provider]
		if adapter.Configure == nil {
			return nil, fmt.Errorf("profile %q has no supported catalog provider", profile.Name)
		}
		if profile.Pricing == nil || profile.Pricing.InstanceMicrosPerHour < 0 || profile.Pricing.GPUMicrosPerHour < 0 {
			return nil, fmt.Errorf("profile %q requires nonnegative declared pricing", profile.Name)
		}
		if profile.MaxAllocations < 0 {
			return nil, fmt.Errorf("profile %q: max_allocations must not be negative", profile.Name)
		}
		if profile.Artifacts != nil {
			if err := profile.Artifacts.validate(); err != nil {
				return nil, fmt.Errorf("profile %q: %w", profile.Name, err)
			}
		}
		cuda, err := profile.CUDA.parse()
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		factory, err := adapter.Configure(profile.Config)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		byName[profile.Name] = catalogPlacement{
			name: profile.Name, factory: factory, pricing: *profile.Pricing, maxAllocations: profile.MaxAllocations,
			provider: profile.Provider, artifacts: profile.Artifacts, config: append(json.RawMessage(nil), profile.Config...),
			cuda: cuda,
		}
		providers[profile.Name] = profile.Provider
	}
	if all {
		for _, p := range catalog.Profiles {
			selected = append(selected, p.Name)
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("select at least one provider catalog profile")
	}
	out := make([]catalogPlacement, 0, len(selected))
	picked := map[string]bool{}
	for _, name := range selected {
		placement, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("provider catalog has no profile %q", name)
		}
		if picked[name] {
			return nil, fmt.Errorf("provider catalog profile %q selected twice", name)
		}
		picked[name] = true
		if requestedProvider != "" && requestedProvider != providers[name] {
			return nil, errors.New("--provider conflicts with the selected catalog profile")
		}
		out = append(out, placement)
	}
	return out, nil
}

func configureEC2Provider(raw json.RawMessage) (providerFactory, error) {
	var profile ec2prov.LaunchProfile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return nil, err
	}
	if profile.AvailabilityZone == "" {
		return nil, errors.New("EC2 catalog profile requires an availability zone")
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	return func() (appdir.Provider, error) { return newEC2Launcher(profile) }, nil
}

func decodeProviderConfig(source io.Reader, dst any) error {
	decoder := json.NewDecoder(source)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return errors.New("expected one JSON object")
	}
	return nil
}

func providerName(provider appdir.Provider, fallback string) string {
	if named, ok := provider.(appdir.NamedProvider); ok {
		return named.ProviderName()
	}
	return fallback
}
