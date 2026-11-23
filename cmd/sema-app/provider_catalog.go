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
)

type providerFactory func() (appdir.Provider, error)

type controllerProviderAdapter struct {
	legacy    providerFactory
	configure func(json.RawMessage) (providerFactory, error)
}

func controllerProviderAdapters(docker dockerprov.Config, command []string) map[string]controllerProviderAdapter {
	return map[string]controllerProviderAdapter{
		"docker": {legacy: func() (appdir.Provider, error) { return dockerprov.New(docker) }},
		"exec":   {legacy: func() (appdir.Provider, error) { return execprov.New(command) }},
		"local": {
			legacy: func() (appdir.Provider, error) {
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
			configure: func(raw json.RawMessage) (providerFactory, error) {
				return configureLocalPlacement(raw, docker.WorkDir)
			},
		},
		"ec2": {
			legacy:    func() (appdir.Provider, error) { return ec2Launcher() },
			configure: configureEC2Provider,
		},
		// Nebius runs only from a catalog entry (ADR-104).
		"nebius": {configure: configureNebiusProvider},
	}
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
	Config    json.RawMessage       `json:"config"`
}

// catalogPlacement is one selected catalog profile.
type catalogPlacement struct {
	name           string
	factory        providerFactory
	pricing        appdir.Pricing
	maxAllocations int
	provider       string
	artifacts      *catalogArtifactStore
}

// A placement with its own artifact store needs the fleet's copy and grant path,
// even when the catalog selection has only one profile.
func needsFleetController(placements []catalogPlacement) bool {
	return len(placements) > 1 || (len(placements) == 1 && placements[0].artifacts != nil)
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
	var catalog struct {
		Profiles []catalogProfile `json:"profiles"`
	}
	if err := decodeProviderConfig(file, &catalog); err != nil {
		return nil, fmt.Errorf("invalid provider catalog: %w", err)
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
		if adapter.configure == nil {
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
		factory, err := adapter.configure(profile.Config)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		byName[profile.Name] = catalogPlacement{
			name: profile.Name, factory: factory, pricing: *profile.Pricing, maxAllocations: profile.MaxAllocations,
			provider: profile.Provider, artifacts: profile.Artifacts,
		}
		providers[profile.Name] = profile.Provider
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
