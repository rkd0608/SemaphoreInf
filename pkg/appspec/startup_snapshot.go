package appspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// SnapshotSpecFlagEnv turns on the startup.snapshot block (ADR-153 and ADR-127 Amended,
// 2026-12-18): a customer opts a revision into GPU snapshot restore under gVisor. Off, a spec
// that carries the block is refused, so no app relies on a feature the platform will not run.
const SnapshotSpecFlagEnv = "SEMAFORE_SNAPSHOT_SPEC"

// SnapshotSpecEnabled reports whether the flag is set.
func SnapshotSpecEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(SnapshotSpecFlagEnv)))
	return v == "1" || v == "true"
}

// Snapshot points and the contract version a customer accepts.
const (
	SnapshotPointPhase = "phase"
	SnapshotPointHook  = "hook"
	SnapshotContractV1 = "v1"

	DefaultSnapshotPhase     = "snapshot_ready"
	MinSnapshotHookTimeoutS  = 1
	MaxSnapshotHookTimeoutS  = 600
	DefaultSnapshotMaxBytes  = int64(160) << 30
	MinSnapshotMaxBytes      = int64(1) << 30
	MaxSnapshotMaxBytes      = int64(1) << 40
	DefaultSnapshotHookTimeS = 120
)

var snapshotPhaseRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// StartupSnapshot is a revision's opt-in to snapshot restore. The platform takes one snapshot
// per revision, GPU type, driver and runtime after the first ready start and before any
// session, and restores it instead of starting the app.
//
// The snapshot point says when the app is quiescent:
//   - "phase": the app reaches the point by itself, prints `SEMAPHORE_PHASE <phase> end` on
//     stdout (startup.phases must be "stdout") and then waits, serving nothing, until the platform
//     POSTs resume_path;
//   - "hook": once health passes, the platform POSTs pause_path and the app answers 200 when it
//     is quiescent.
//
// Either way the platform POSTs resume_path after a restore (and after a checkpoint that was
// skipped or failed, so a first start never stays paused). Contract v1 obliges the app to
// release its KV cache or sleep before the point, to hold no client connection open at it
// (listening sockets are fine), and to reseed its random number generators on resume.
type StartupSnapshot struct {
	Contract   string `json:"contract"`
	Point      string `json:"point"`
	Phase      string `json:"phase,omitempty"`
	PausePath  string `json:"pause_path,omitempty"`
	ResumePath string `json:"resume_path"`
	// HookTimeoutS bounds each pause or resume call; default 120.
	HookTimeoutS int `json:"hook_timeout_s,omitempty"`
	// MaxBytes refuses a snapshot larger than this (host memory plus GPU memory); default 160 GiB.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// PhaseName is the phase line that marks the snapshot point (point "phase").
func (s *StartupSnapshot) PhaseName() string {
	if s.Phase == "" {
		return DefaultSnapshotPhase
	}
	return s.Phase
}

// HookTimeout is the pause or resume call limit in seconds.
func (s *StartupSnapshot) HookTimeout() int {
	if s.HookTimeoutS == 0 {
		return DefaultSnapshotHookTimeS
	}
	return s.HookTimeoutS
}

// Limit is the largest snapshot in bytes.
func (s *StartupSnapshot) Limit() int64 {
	if s.MaxBytes == 0 {
		return DefaultSnapshotMaxBytes
	}
	return s.MaxBytes
}

// Validate checks the block against the rest of the spec: its health check and whether
// startup phases are read from stdout.
func (s *StartupSnapshot) Validate(health Health, phases string) error {
	if !SnapshotSpecEnabled() {
		return fmt.Errorf("app spec: startup.snapshot is not available (%s is off)", SnapshotSpecFlagEnv)
	}
	if s.Contract != SnapshotContractV1 {
		return errors.New(`app spec: startup.snapshot.contract must be "v1" (release KV cache or sleep before the point, no open client connections at it, reseed random number generators on resume)`)
	}
	switch s.Point {
	case SnapshotPointPhase:
		if phases != PhasesStdout {
			return errors.New(`app spec: startup.snapshot point "phase" needs startup.phases "stdout"`)
		}
		if s.Phase != "" && !snapshotPhaseRE.MatchString(s.Phase) {
			return errors.New("app spec: startup.snapshot.phase must be a lower-case name")
		}
		if s.PausePath != "" {
			return errors.New(`app spec: startup.snapshot.pause_path is only for point "hook"`)
		}
	case SnapshotPointHook:
		if s.Phase != "" {
			return errors.New(`app spec: startup.snapshot.phase is only for point "phase"`)
		}
		if err := snapshotHookPath("pause_path", s.PausePath, health); err != nil {
			return err
		}
	default:
		return errors.New(`app spec: startup.snapshot.point must be "phase" or "hook"`)
	}
	if err := snapshotHookPath("resume_path", s.ResumePath, health); err != nil {
		return err
	}
	if s.PausePath != "" && s.PausePath == s.ResumePath {
		return errors.New("app spec: startup.snapshot pause_path and resume_path must differ")
	}
	if s.HookTimeoutS != 0 && (s.HookTimeoutS < MinSnapshotHookTimeoutS || s.HookTimeoutS > MaxSnapshotHookTimeoutS) {
		return fmt.Errorf("app spec: startup.snapshot.hook_timeout_s must be %d-%d", MinSnapshotHookTimeoutS, MaxSnapshotHookTimeoutS)
	}
	if s.MaxBytes != 0 && (s.MaxBytes < MinSnapshotMaxBytes || s.MaxBytes > MaxSnapshotMaxBytes) {
		return fmt.Errorf("app spec: startup.snapshot.max_bytes must be %d-%d", MinSnapshotMaxBytes, MaxSnapshotMaxBytes)
	}
	return nil
}

func snapshotHookPath(field, p string, health Health) error {
	if p == "" || !validPath(p) {
		return fmt.Errorf("app spec: startup.snapshot.%s must be an absolute URL path", field)
	}
	if p == health.Path {
		return fmt.Errorf("app spec: startup.snapshot.%s must not be the health path", field)
	}
	if p == ResidentControlPath || strings.HasPrefix(p, ResidentControlPath+"/") {
		return fmt.Errorf("app spec: startup.snapshot.%s must not be under %s", field, ResidentControlPath)
	}
	return nil
}

// ParseStartupSnapshot reads and validates the startup.snapshot block of a raw app spec, or
// returns nil when the spec has none. It exists until Startup carries the block itself: the
// integration adds `Snapshot *StartupSnapshot` to Startup and calls Validate from
// Startup.validate (see docs/verification/coldstart-c1-customer-snapshot-contract.md).
func ParseStartupSnapshot(data []byte) (*StartupSnapshot, error) {
	var raw struct {
		Health  Health `json:"health"`
		Startup *struct {
			Phases   string          `json:"phases"`
			Snapshot json.RawMessage `json:"snapshot"`
		} `json:"startup"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("app spec: %w", err)
	}
	if raw.Startup == nil || len(raw.Startup.Snapshot) == 0 || string(raw.Startup.Snapshot) == "null" {
		return nil, nil
	}
	var s StartupSnapshot
	dec := json.NewDecoder(bytes.NewReader(raw.Startup.Snapshot))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("app spec: startup.snapshot: %w", err)
	}
	if err := s.Validate(raw.Health, raw.Startup.Phases); err != nil {
		return nil, err
	}
	return &s, nil
}
