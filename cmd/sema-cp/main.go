// Command sema-cp is the SemaphoreInf control plane — a modular monolith (ADR-001).
//
// Packages living inside this binary (pkg/): directory, admission, placement, fleet, metering,
// billing, auth. Dependency law (CI-enforced): transport → service → domain; only pkg/directory
// touches session tables; pkg/placement is pure (no I/O).
//
// Wave 0: bootstrap placeholder. Wave 1 wires directory + epoch ledger behind the gRPC surface.
package main

import (
	"log/slog"
)

func main() {
	slog.Info("sema-cp starting", "phase", "wave-0-scaffold", "adr", "ADR-001")
}
