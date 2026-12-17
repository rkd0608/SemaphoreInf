package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// catalogCUDA is a placement's GPU driver fact (ADR-145), such as {"driver_max": "12.9"} for
// the H100 workers whose image pins driver 575.57.08.
type catalogCUDA struct {
	DriverMax string `json:"driver_max"`
	// ForwardCompatibleMajor is set only when the placement's workers are verified to run newer
	// CUDA majors through NVIDIA's forward-compatibility libraries.
	ForwardCompatibleMajor int `json:"forward_compatible_major,omitempty"`
}

type parsedCUDA struct {
	driverMax appspec.CUDAVersion
	forward   int
}

func (c *catalogCUDA) parse() (parsedCUDA, error) {
	if c == nil {
		return parsedCUDA{}, nil
	}
	v, err := appspec.ParseCUDAVersion(c.DriverMax)
	if err != nil {
		return parsedCUDA{}, fmt.Errorf("cuda.driver_max: %w", err)
	}
	if c.ForwardCompatibleMajor != 0 && c.ForwardCompatibleMajor <= v.Major {
		return parsedCUDA{}, errors.New("cuda.forward_compatible_major must be newer than driver_max")
	}
	return parsedCUDA{driverMax: v, forward: c.ForwardCompatibleMajor}, nil
}

// catalogPlatformProvider maps a catalog provider to the name revisions list in placement.
var catalogPlatformProvider = map[string]string{
	"ec2": "aws", "nebius": "nebius", "scaleway": "scaleway", "digitalocean": "digitalocean",
}

// placementCUDAFacts reads every profile of the provider catalog for the image CUDA preflight.
// A profile whose catalog entry does not name its provider and GPU (a host pool, a local
// placement) counts as able to run every GPU revision, so its unknown driver keeps the
// preflight from refusing anything it could run.
func placementCUDAFacts(path string) ([]appdir.PlacementCUDA, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("SEMA_ARTIFACT_PLACEMENT_CATALOG: %w", err)
	}
	var catalog struct {
		Profiles []catalogProfile `json:"profiles"`
	}
	if err := decodeProviderConfig(bytes.NewReader(raw), &catalog); err != nil {
		return nil, fmt.Errorf("invalid provider catalog: %w", err)
	}
	var out []appdir.PlacementCUDA
	for _, p := range catalog.Profiles {
		cuda, err := p.CUDA.parse()
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", p.Name, err)
		}
		fact := appdir.PlacementCUDA{Name: p.Name, Provider: p.Provider, DriverMax: cuda.driverMax, ForwardCompatibleMajor: cuda.forward}
		provider, known := catalogPlatformProvider[p.Provider]
		var config struct {
			GPU *appspec.GPU `json:"gpu"`
		}
		if known && json.Unmarshal(p.Config, &config) == nil {
			fact.Provider = provider
			if config.GPU != nil {
				fact.GPU = *config.GPU
			}
		} else {
			fact.AnyRevision = true
		}
		if fact.GPU.Count == 0 && !fact.AnyRevision {
			continue // a CPU placement never runs a GPU revision
		}
		out = append(out, fact)
	}
	return out, nil
}
