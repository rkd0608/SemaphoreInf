package modelapi

import (
	"errors"
	"fmt"
	"math/big"
)

// Serving tiers (ADR-152 §6.1): what kind of engine a catalog revision runs.
const (
	TierPreview = "preview"
	TierTuned   = "tuned"
)

// PerMinute is the realtime catalog's public price unit; billing is per second.
const PerMinute = "minute"

// Basis points (1/10000) keep the price rule in integers.
const (
	marginFloorBP   = 4000 // never below a 40% gross margin (B8 §9)
	marginCeilingBP = 9500
	minUtilisation  = 500
	maxMicrosPerMin = 1_000_000_000
	bpScale         = 10_000
)

// ErrPriceInputs is a price rule input out of range, or a result past the price ceiling.
var ErrPriceInputs = errors.New("modelapi: price inputs out of range")

// PriceInputs are the cost-plus rule's inputs (ADR-152 §6.2), frozen on every price record.
type PriceInputs struct {
	// GPUHourlyCostMicros is a reviewed provider price per GPU-hour, never a vendor figure.
	GPUHourlyCostMicros int64
	GPUsPerReplica      int
	// SessionsPerReplica is measured: the capacity-at-SLO benchmark of the revision.
	SessionsPerReplica int
	// UtilisationBP is the planned fraction of paid replica time carrying sessions.
	UtilisationBP int
	MarginBP      int
}

// DefaultMarginBP is the gross margin target for a tier: 50% for previews (40% floor), 70% tuned.
func DefaultMarginBP(tier string) int {
	if tier == TierTuned {
		return 7000
	}
	return 5000
}

// DefaultUtilisationBP is the planned utilisation: 50% for scale-to-zero, 40% for warm pilots.
func DefaultUtilisationBP(warmPilot bool) int {
	if warmPilot {
		return 4000
	}
	return 5000
}

// CostPlusPrice computes micro-USD per connected minute:
//
//	cost/min  = gpu_hourly_cost × gpus_per_replica ÷ (60 × sessions_per_replica × utilisation)
//	price/min = ceil(cost/min ÷ (1 − margin))
func CostPlusPrice(in PriceInputs) (int64, error) {
	switch {
	case in.GPUHourlyCostMicros <= 0 || in.GPUHourlyCostMicros > 1_000_000_000:
		return 0, fmt.Errorf("%w: gpu hourly cost %d", ErrPriceInputs, in.GPUHourlyCostMicros)
	case in.GPUsPerReplica < 1 || in.GPUsPerReplica > 8:
		return 0, fmt.Errorf("%w: %d GPUs per replica", ErrPriceInputs, in.GPUsPerReplica)
	case in.SessionsPerReplica < 1 || in.SessionsPerReplica > 10_000:
		return 0, fmt.Errorf("%w: %d sessions per replica", ErrPriceInputs, in.SessionsPerReplica)
	case in.UtilisationBP < minUtilisation || in.UtilisationBP > bpScale:
		return 0, fmt.Errorf("%w: utilisation %d bp", ErrPriceInputs, in.UtilisationBP)
	case in.MarginBP < marginFloorBP || in.MarginBP > marginCeilingBP:
		return 0, fmt.Errorf("%w: margin %d bp (floor %d)", ErrPriceInputs, in.MarginBP, marginFloorBP)
	}
	// price = cost × gpus × 10⁸ ÷ (60 × sessions × util_bp × (10⁴ − margin_bp)), rounded up.
	num := new(big.Int).Mul(big.NewInt(in.GPUHourlyCostMicros), big.NewInt(int64(in.GPUsPerReplica)*bpScale*bpScale))
	den := big.NewInt(60 * int64(in.SessionsPerReplica) * int64(in.UtilisationBP) * int64(bpScale-in.MarginBP))
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() || q.Int64() > maxMicrosPerMin {
		return 0, fmt.Errorf("%w: price %s micros per minute is past the ceiling", ErrPriceInputs, q)
	}
	return q.Int64(), nil
}

// ChargeMicros is what a session of whole seconds costs at a per-minute price, rounded down.
func ChargeMicros(seconds, microsPerMinute int64) int64 {
	if seconds <= 0 || microsPerMinute <= 0 {
		return 0
	}
	return seconds * microsPerMinute / 60
}
