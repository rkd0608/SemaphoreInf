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
		"local": {legacy: func() (appdir.Provider, error) {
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
		}},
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
	Config   json.RawMessage `json:"config"`
}

var catalogProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func readProviderCatalog(path, selected, requestedProvider string, adapters map[string]controllerProviderAdapter) (providerFactory, appdir.Pricing, error) {
	var empty appdir.Pricing
	file, err := os.Open(path)
	if err != nil {
		return nil, empty, err
	}
	defer file.Close()
	var catalog struct {
		Profiles []catalogProfile `json:"profiles"`
	}
	if err := decodeProviderConfig(file, &catalog); err != nil {
		return nil, empty, fmt.Errorf("invalid provider catalog: %w", err)
	}
	seen := make(map[string]bool, len(catalog.Profiles))
	var selectedFactory providerFactory
	var pricing appdir.Pricing
	for _, profile := range catalog.Profiles {
		if !catalogProfileName.MatchString(profile.Name) || seen[profile.Name] {
			return nil, empty, errors.New("provider catalog requires unique lowercase profile names")
		}
		seen[profile.Name] = true
		adapter := adapters[profile.Provider]
		if adapter.configure == nil {
			return nil, empty, fmt.Errorf("profile %q has no supported catalog provider", profile.Name)
		}
		if profile.Pricing == nil || profile.Pricing.InstanceMicrosPerHour < 0 || profile.Pricing.GPUMicrosPerHour < 0 {
			return nil, empty, fmt.Errorf("profile %q requires nonnegative declared pricing", profile.Name)
		}
		factory, err := adapter.configure(profile.Config)
		if err != nil {
			return nil, empty, fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		if profile.Name == selected {
			if requestedProvider != "" && requestedProvider != profile.Provider {
				return nil, empty, errors.New("--provider conflicts with the selected catalog profile")
			}
			selectedFactory, pricing = factory, *profile.Pricing
		}
	}
	if selectedFactory == nil {
		return nil, empty, fmt.Errorf("provider catalog has no profile %q", selected)
	}
	return selectedFactory, pricing, nil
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
