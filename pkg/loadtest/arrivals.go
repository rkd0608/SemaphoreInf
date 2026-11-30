package loadtest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// Arrival is a frozen arrival offset and offered session length, both in milliseconds.
type Arrival struct {
	OffsetMS   int64 `json:"offset_ms"`
	DurationMS int64 `json:"duration_ms"`
}

func (w Workload) validateArrivals() error {
	if w.Profile != nil || w.ArrivalIntervalMS != 0 || w.SessionSeconds != 0 || len(w.Arrivals) != w.Sessions {
		return errors.New("workload: arrivals needs one entry per session and omits profile, arrival_interval_ms and session_seconds")
	}
	var previous int64
	const day = int64(24 * 3600 * 1000)
	for _, a := range w.Arrivals {
		if a.OffsetMS < previous || a.OffsetMS > day || a.DurationMS < 1 || a.DurationMS > day || a.OffsetMS > day-a.DurationMS {
			return errors.New("workload: arrivals must be ordered, nonnegative and end within 24 hours with positive duration_ms")
		}
		previous = a.OffsetMS
	}
	return nil
}

// ArrivalSHA256 binds explicit offered work across capacity arms. Empty means legacy/profile.
// The canonical bytes are the compact JSON array, with offset_ms before duration_ms.
func (w Workload) ArrivalSHA256() string {
	if w.Arrivals == nil {
		return ""
	}
	data, _ := json.Marshal(w.Arrivals) // Integer-only structs cannot fail to marshal.
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
