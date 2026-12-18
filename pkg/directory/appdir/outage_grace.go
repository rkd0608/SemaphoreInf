package appdir

import (
	"fmt"
	"time"
)

// DefaultMemberOutageGrace covers an RDS Multi-AZ failover (60-120 s) with margin.
const DefaultMemberOutageGrace = 180 * time.Second

// MemberOutageGraceFromEnv reads SEMA_GATEWAY_DB_OUTAGE_GRACE: how long gateways and workers
// keep live sessions through an unreachable database, and how long sweeps wait before ending
// a lapsed member's sessions. Unset is the default (180 s); "0" turns the grace off. Every
// role must read the same value.
func MemberOutageGraceFromEnv(getenv func(string) string) (time.Duration, error) {
	raw := getenv("SEMA_GATEWAY_DB_OUTAGE_GRACE")
	if raw == "" {
		return DefaultMemberOutageGrace, nil
	}
	if raw == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 || d > 30*time.Minute {
		return 0, fmt.Errorf("SEMA_GATEWAY_DB_OUTAGE_GRACE: want 0 or a duration up to 30m, got %q", raw)
	}
	return d, nil
}
