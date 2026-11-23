package appdir

import "errors"

// ProviderCreateFailure is a fixed reason for a create that did not return a usable receipt.
// Definite rejection and unknown commitment have different quota and reconciliation semantics.
type ProviderCreateFailure string

const (
	ProviderCapacityUnavailable    ProviderCreateFailure = "capacity_unavailable"
	ProviderQuotaExceeded          ProviderCreateFailure = "quota_exceeded"
	ProviderInvalidProfile         ProviderCreateFailure = "invalid_profile"
	ProviderCreateAmbiguous        ProviderCreateFailure = "ambiguous"
	ProviderCreateRejected         ProviderCreateFailure = "rejected"
	ProviderCreatePermissionDenied ProviderCreateFailure = "permission_denied"
)

func (r ProviderCreateFailure) Error() string { return "provider create: " + string(r) }

func (r ProviderCreateFailure) Is(target error) bool {
	if target != ErrNotCreated {
		return false
	}
	switch r {
	case ProviderCapacityUnavailable, ProviderQuotaExceeded, ProviderInvalidProfile, ProviderCreateRejected, ProviderCreatePermissionDenied:
		return true
	default:
		return false
	}
}

// ClassifyProviderCreate returns only stable codes. An unrecognized error cannot free quota.
func ClassifyProviderCreate(err error) ProviderCreateFailure {
	if err == nil {
		return ""
	}
	if !errors.Is(err, ErrNotCreated) {
		return ProviderCreateAmbiguous
	}
	for _, reason := range []ProviderCreateFailure{ProviderCapacityUnavailable, ProviderQuotaExceeded, ProviderInvalidProfile, ProviderCreatePermissionDenied} {
		if errors.Is(err, reason) {
			return reason
		}
	}
	return ProviderCreateRejected
}
