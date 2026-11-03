// Command sema-agent is the per-GPU-host agent: runner supervision, local state tiering
// (VRAM→host→NVMe), snapshot manifest handling, health + gray-failure watchdog, cordon/drain
// hooks (plan 02 §11; F11/F12/F24 in plan 06).
package main

import (
	"log/slog"
)

func main() {
	slog.Info("sema-agent starting", "phase", "wave-0-scaffold", "watchdog", true)
}
