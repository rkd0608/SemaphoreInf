package appdir

import (
	"errors"
	"fmt"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// PreparedWorkerCapabilities describes the selected worker path. CacheVolumes
// refers to detachable organization cache volumes, not the worker's root disk.
type PreparedWorkerCapabilities struct {
	VMIsolation      bool            `json:"vm_isolation"`
	PrivateNetwork   bool            `json:"private_network"`
	InstanceIdentity bool            `json:"instance_identity"`
	CustomImages     bool            `json:"custom_images"`
	UDPIngress       bool            `json:"udp_ingress"`
	CacheVolumes     bool            `json:"cache_volumes"`
	Billing          ProviderBilling `json:"billing,omitzero"`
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

var ErrPlacementUnavailable = errors.New("provider profile cannot serve this revision")

// CheckPreparedPlacement checks the exact revision before recording a reservation.
// An adapter can narrow the shared safety and transport requirements.
func CheckPreparedPlacement(provider PreparedRevisionProvider, spec appspec.Spec) error {
	caps := provider.PreparedWorkerCapabilities()
	switch {
	case !caps.VMIsolation:
		return fmt.Errorf("%w: prepared revisions require VM isolation", ErrPlacementUnavailable)
	case !caps.PrivateNetwork:
		return fmt.Errorf("%w: prepared revisions require private networking", ErrPlacementUnavailable)
	case !caps.InstanceIdentity:
		return fmt.Errorf("%w: prepared revisions require verified worker identity", ErrPlacementUnavailable)
	case !caps.CustomImages:
		return fmt.Errorf("%w: prepared revisions require a pinned worker image", ErrPlacementUnavailable)
	case spec.Protocol == "webrtc" && !caps.UDPIngress:
		return fmt.Errorf("%w: WebRTC requires private UDP ingress", ErrPlacementUnavailable)
	case spec.Protocol == "webrtc" && spec.WebRTC == nil:
		return fmt.Errorf("%w: WebRTC requires an app ICE port", ErrPlacementUnavailable)
	case spec.Protocol != "websocket" && spec.Protocol != "webrtc":
		return fmt.Errorf("%w: unsupported prepared worker transport", ErrPlacementUnavailable)
	}
	if checker, ok := provider.(PreparedPlacementChecker); ok {
		return checker.CheckPreparedPlacement(spec)
	}
	return nil
}
