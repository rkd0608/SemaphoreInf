// Package admission defines conservative, measured-capacity admission (ADR-004).
// It contains no engine-specific policy or learned frontier trained on synthetic data.
package admission

import "math"

// Reason is a stable rejection code suitable for a retryable admission response.
type Reason string

const (
	Allowed          Reason = ""
	InvalidProfile   Reason = "invalid_profile"
	Unmeasured       Reason = "unmeasured_capacity"
	Capacity         Reason = "insufficient_capacity"
	InvalidRequest   Reason = "invalid_request"
	DuplicateSession Reason = "duplicate_session"
	NoEligibleHost   Reason = "no_eligible_host"
)

// Profile identifies one measured (model revision, GPU, transport) tuple. Key is an
// opaque immutable profile revision; decision code never branches on model names.
// NativeBudgetBytes and NativeSessionCap describe a measured whole-engine container,
// not a guessed per-session allocation inside an engine (Shape A).
type Profile struct {
	Key, GPUClass, Transport    string
	Measured                    bool
	FixedBytes, SessionP95Bytes uint64
	MultiSession, PauseCapable  bool
	NativeBudgetBytes           uint64
	NativeSessionCap            uint32
}

// Validate fails closed before reservations can consume a profile.
func (p Profile) Validate() Reason {
	if p.Key == "" || p.GPUClass == "" || p.Transport == "" {
		return InvalidProfile
	}
	if !p.Measured {
		return Unmeasured
	}
	if p.SessionP95Bytes == 0 || p.FixedBytes > math.MaxUint64-p.SessionP95Bytes {
		return InvalidProfile
	}
	if p.MultiSession && p.PauseCapable && (p.NativeSessionCap == 0 || p.NativeBudgetBytes < p.FixedBytes+p.SessionP95Bytes) {
		return InvalidProfile
	}
	return Allowed
}

// Limit is floor(0.80 * GPU bytes), computed without floating point or overflow.
func Limit(gpuBytes uint64) uint64 {
	return gpuBytes/5*4 + gpuBytes%5*4/5
}

// Fits enforces the strict D7 inequality, including all existing reservations.
// Subtraction avoids wrapping a full-width unsigned sum into a false acceptance.
func Fits(gpuBytes, reservedBytes, additionalBytes uint64) bool {
	limit := Limit(gpuBytes)
	return additionalBytes > 0 && reservedBytes < limit && additionalBytes < limit-reservedBytes
}
