package appdir

import (
	"errors"
	"fmt"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// PreparedWorkerCapabilities describes the selected worker path. CacheVolumes
// refers to detachable organization cache volumes, not the worker's root disk.
type PreparedWorkerCapabilities struct {
	VMIsolation    bool `json:"vm_isolation"`
	PrivateNetwork bool `json:"private_network"`
	// GatewayOnlyIngress is a public worker address whose ingress admits only the gateways,
	// under allocation-bound mutual TLS (ADR-104); it stands in for a private network.
	GatewayOnlyIngress bool            `json:"gateway_only_ingress,omitempty"`
	InstanceIdentity   bool            `json:"instance_identity"`
	CustomImages       bool            `json:"custom_images"`
	UDPIngress         bool            `json:"udp_ingress"`
	CacheVolumes       bool            `json:"cache_volumes"`
	Billing            ProviderBilling `json:"billing,omitzero"`
}

// ProviderBilling is the declared provider billing policy for a launch profile.
// A missing policy means the provider's granularity is unknown to the controller.
type ProviderBilling struct {
	IncrementSeconds int `json:"increment_seconds"`
	MinimumSeconds   int `json:"minimum_seconds"`
}

func (b ProviderBilling) Validate() error {
	if b.IncrementSeconds <= 0 || b.MinimumSeconds < 0 {
		return errors.New("provider billing requires a positive increment and a nonnegative minimum")
	}
	return nil
}

// PreparedPlacementChecker can further restrict the workloads of a profile, for
// example by its configured accelerator shape and worker bootstrap support.
type PreparedPlacementChecker interface {
	CheckPreparedPlacement(appspec.Spec) error
}

type ResourceAwareProvider interface{ CheckResourceRequest(appspec.Resources) error }

var ErrPlacementUnavailable = errors.New("provider profile cannot serve this revision")

// NamedProvider declares the platform's name for an adapter's provider ("aws", "nebius",
// "local"), the name a revision's placement lists (ADR-104).
type NamedProvider interface {
	ProviderName() string
}

// GPUProfiled declares the accelerator every create of the profile provides.
type GPUProfiled interface {
	ProfileGPU() appspec.GPU
}

// checkRevisionAllows refuses a profile whose provider or GPU the revision does not allow.
func checkRevisionAllows(provider PreparedRevisionProvider, spec appspec.Spec) error {
	if spec.Placement != nil && len(spec.Placement.Providers) > 0 {
		named, ok := provider.(NamedProvider)
		if !ok || !spec.AllowsProvider(named.ProviderName()) {
			return fmt.Errorf("%w: the revision does not allow this provider", ErrPlacementUnavailable)
		}
	}
	if profiled, ok := provider.(GPUProfiled); ok && !spec.AllowsGPU(profiled.ProfileGPU()) {
		return fmt.Errorf("%w: the revision does not allow this profile's GPU", ErrPlacementUnavailable)
	}
	return nil
}

// CheckPreparedPlacement checks the exact revision before recording a reservation.
// An adapter can narrow the shared safety and transport requirements.
func CheckPreparedPlacement(provider PreparedRevisionProvider, spec appspec.Spec) error {
	if spec.Resources != nil {
		p, ok := provider.(ResourceAwareProvider)
		if !ok {
			return fmt.Errorf("%w: provider does not support explicit replica resources", ErrPlacementUnavailable)
		}
		if err := p.CheckResourceRequest(*spec.Resources); err != nil {
			return err
		}
	}
	caps := provider.PreparedWorkerCapabilities()
	switch {
	case !caps.VMIsolation:
		return fmt.Errorf("%w: prepared revisions require VM isolation", ErrPlacementUnavailable)
	case !caps.PrivateNetwork && !caps.GatewayOnlyIngress:
		return fmt.Errorf("%w: prepared revisions require private networking or gateway-only ingress", ErrPlacementUnavailable)
	case !caps.InstanceIdentity:
		return fmt.Errorf("%w: prepared revisions require verified worker identity", ErrPlacementUnavailable)
	case !caps.CustomImages:
		return fmt.Errorf("%w: prepared revisions require a pinned worker image", ErrPlacementUnavailable)
	case spec.Protocol == "webrtc" && !caps.UDPIngress:
		return fmt.Errorf("%w: WebRTC requires UDP ingress", ErrPlacementUnavailable)
	case spec.Protocol == "webrtc" && spec.WebRTC == nil:
		return fmt.Errorf("%w: WebRTC requires an app ICE port", ErrPlacementUnavailable)
	case spec.Protocol != "websocket" && spec.Protocol != "webrtc" && spec.Protocol != "http_stream":
		return fmt.Errorf("%w: unsupported prepared worker transport", ErrPlacementUnavailable)
	}
	if err := checkRevisionAllows(provider, spec); err != nil {
		return err
	}
	if checker, ok := provider.(PreparedPlacementChecker); ok {
		return checker.CheckPreparedPlacement(spec)
	}
	return nil
}
