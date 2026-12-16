package appspec

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Placement lists the providers and GPU types a revision accepts (ADR-104). Empty lists mean
// any. GPU.Type stays the preferred type; when GPUTypes is set it must be one of them.
type Placement struct {
	// Providers are distinct lowercase provider names, at most 8; empty means any.
	Providers []string `json:"providers,omitempty"`
	// GPUTypes are distinct GPU type names, at most 8; gpu.type must be one of them.
	GPUTypes []string `json:"gpu_types,omitempty"`
}

var providerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

const maxPlacementChoices = 8

func (p Placement) validate(gpu GPU) error {
	if len(p.Providers) > maxPlacementChoices || len(p.GPUTypes) > maxPlacementChoices {
		return errors.New("app spec: placement allows at most 8 providers and 8 GPU types")
	}
	for i, name := range p.Providers {
		if !providerName.MatchString(name) || slices.Contains(p.Providers[:i], name) {
			return errors.New("app spec: placement providers must be distinct lowercase names")
		}
	}
	for i, t := range p.GPUTypes {
		if t == "" || len(t) > 64 || strings.TrimSpace(t) != t || strings.ContainsAny(t, "\x00\r\n") || slices.Contains(p.GPUTypes[:i], t) {
			return errors.New("app spec: placement gpu_types must be distinct, nonempty names")
		}
	}
	if len(p.GPUTypes) > 0 && gpu.Count == 0 {
		return errors.New("app spec: placement gpu_types needs a gpu count")
	}
	if len(p.GPUTypes) > 0 && !slices.Contains(p.GPUTypes, gpu.Type) {
		return errors.New("app spec: gpu.type must be one of placement gpu_types")
	}
	return nil
}

// AllowsProvider reports whether the revision may run on the named provider.
func (s Spec) AllowsProvider(name string) bool {
	return s.Placement == nil || len(s.Placement.Providers) == 0 || slices.Contains(s.Placement.Providers, name)
}

// AllowsGPU reports whether a profile's accelerator serves the revision: the same count, and
// the preferred type or one the revision lists.
func (s Spec) AllowsGPU(profile GPU) bool {
	if profile.Count != s.GPU.Count {
		return false
	}
	if profile.Type == s.GPU.Type {
		return true
	}
	return s.Placement != nil && slices.Contains(s.Placement.GPUTypes, profile.Type)
}
