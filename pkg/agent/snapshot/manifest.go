// Package snapshot is the worker agent's GPU snapshot spike (ADR-127, ADR-153 track C1).
//
// It checkpoints a running container after it is ready and before any session (engine pause
// hook, then cuda-checkpoint, then CRIU through runc), keeps the image in a local store with a
// manifest that pins the GPU model, compute capability, SM count, driver, CUDA, image digest and
// revision, and restores into a fresh container. Any restore that cannot run falls back to a
// normal start and records a stable reason code.
//
// Nothing in the agent calls this package yet. Every entry point refuses unless the spike flag
// (SEMAFORE_SNAPSHOT_SPIKE=1, or Options.Enabled) is set. Snapshot encryption per org and
// revision (ADR-119) is a track C2 item: the spike store holds plaintext images on the host and
// must only be used with Semafore's own catalog images and no customer secrets.
package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// FlagEnv turns the spike on. Any value other than "1" or "true" leaves it off.
const FlagEnv = "SEMAFORE_SNAPSHOT_SPIKE"

// ManifestSchema is the manifest layout version. A store refuses manifests of another schema.
const ManifestSchema = 1

// ErrDisabled means the spike flag is off.
var ErrDisabled = errors.New("snapshot: spike flag " + FlagEnv + " is not set")

// EnabledFromEnv reports whether the spike flag is set in the process environment.
func EnabledFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(FlagEnv)))
	return v == "1" || v == "true"
}

// GPUFacts is one device as the snapshot key sees it. UUID identifies the device but is not
// part of the key: a restore may land on another device of the same model.
type GPUFacts struct {
	Name       string `json:"name"`
	ComputeCap string `json:"compute_cap"`
	SMCount    int    `json:"sm_count"`
	UUID       string `json:"uuid,omitempty"`
}

// HostFacts are the host properties a snapshot is pinned to (ADR-127 safety rules).
type HostFacts struct {
	GPUs   []GPUFacts `json:"gpus"`
	Driver string     `json:"driver"`
	CUDA   string     `json:"cuda"`
	// Tool versions are recorded for diagnosis; a mismatch is a reason, not silently ignored.
	CRIU           string `json:"criu,omitempty"`
	CudaCheckpoint string `json:"cuda_checkpoint,omitempty"`
	Kernel         string `json:"kernel,omitempty"`
	// Runtime is "runsc" for a gVisor snapshot; empty means runc with CRIU.
	Runtime string `json:"runtime,omitempty"`
	// Runsc is the gVisor release (runsc only).
	Runsc string `json:"runsc,omitempty"`
	// NvproxyABI is the driver ABI nvproxy ran with: the forced --nvproxy-driver-version, or
	// the host driver (runsc only). A restore reuses the ABI saved in the image.
	NvproxyABI string `json:"nvproxy_abi,omitempty"`
	// NvproxyForced records that --nvproxy-driver-version forced NvproxyABI on a host driver
	// nvproxy does not list (595.112.13 on the 595.112.07 ABI); NvproxyOverride that an
	// operator admitted a driver outside the policy (runsc only).
	NvproxyForced   bool `json:"nvproxy_forced,omitempty"`
	NvproxyOverride bool `json:"nvproxy_override,omitempty"`
}

// RuntimeRunsc names gVisor in HostFacts.Runtime.
const RuntimeRunsc = "runsc"

func (h HostFacts) runsc() bool { return h.Runtime == RuntimeRunsc }

// Identity is what the snapshot was taken of. Every field must match for a restore.
type Identity struct {
	Org                  string `json:"org"`
	App                  string `json:"app"`
	Revision             string `json:"revision"`
	ImageDigest          string `json:"image_digest"`
	RevisionConfigDigest string `json:"revision_config_digest"`
	// SecretVersion changes invalidate the snapshot (ADR-127): a snapshot holds secrets.
	SecretVersion string `json:"secret_version,omitempty"`
}

var (
	digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	keyRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	nameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Validate refuses an identity that cannot key a snapshot safely.
func (id Identity) Validate() error {
	for field, v := range map[string]string{"org": id.Org, "app": id.App, "revision": id.Revision} {
		if !nameRE.MatchString(v) {
			return fmt.Errorf("snapshot: identity %s %q is not a plain name", field, v)
		}
	}
	if !digestRE.MatchString(id.ImageDigest) {
		return fmt.Errorf("snapshot: image digest %q is not sha256:<64 hex>", id.ImageDigest)
	}
	if !digestRE.MatchString(id.RevisionConfigDigest) {
		return fmt.Errorf("snapshot: revision config digest %q is not sha256:<64 hex>", id.RevisionConfigDigest)
	}
	return nil
}

// Key is the store key for an identity on a host: ADR-153's artifact key (image digest,
// revision configuration, GPU model with compute capability and SM count, GPU count, driver)
// plus CUDA, org, revision, secret version and the GPU mode that captured it. Device UUIDs are
// not part of it.
func Key(id Identity, host HostFacts, mode GPUMode) (string, error) {
	if err := id.Validate(); err != nil {
		return "", err
	}
	switch mode {
	case GPUModePlugin, GPUModeManual, GPUModeRunsc:
	default:
		return "", fmt.Errorf("snapshot: unknown GPU mode %q", mode)
	}
	if len(host.GPUs) == 0 {
		return "", errors.New("snapshot: host facts list no GPU")
	}
	if host.Driver == "" || host.CUDA == "" {
		return "", errors.New("snapshot: host facts lack the driver or CUDA version")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "schema=%d\norg=%s\napp=%s\nrevision=%s\nimage=%s\nconfig=%s\nsecret=%s\n",
		ManifestSchema, id.Org, id.App, id.Revision, id.ImageDigest, id.RevisionConfigDigest, id.SecretVersion)
	fmt.Fprintf(&b, "gpu_mode=%s\ndriver=%s\ncuda=%s\ngpus=%d\n", mode, host.Driver, host.CUDA, len(host.GPUs))
	for i, g := range host.GPUs {
		fmt.Fprintf(&b, "gpu%d=%s|%s|%d\n", i, g.Name, g.ComputeCap, g.SMCount)
	}
	if host.runsc() {
		// runc keys are unchanged; a gVisor snapshot never shares a key with a CRIU one.
		if host.Runsc == "" || host.NvproxyABI == "" {
			return "", errors.New("snapshot: runsc host facts lack the gVisor release or nvproxy ABI")
		}
		fmt.Fprintf(&b, "runtime=%s\nnvproxy_abi=%s\n", host.Runtime, host.NvproxyABI)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:]), nil
}

// GPUMode says who drives cuda-checkpoint.
type GPUMode string

const (
	// GPUModePlugin lets CRIU's CUDA plugin (CRIU 4.0+, driver 570+) lock and checkpoint every
	// CUDA task of the tree. NVIDIA recommends it on 580+; toggling by hand first can break it.
	GPUModePlugin GPUMode = "plugin"
	// GPUModeManual has the agent lock and checkpoint each CUDA process before CRIU runs, and
	// restore and unlock each after; CRIU then runs with the CUDA plugin disabled.
	GPUModeManual GPUMode = "manual"
	// GPUModeRunsc lets gVisor run cuda-checkpoint on every CUDA process inside the sandbox
	// before `runsc checkpoint` saves it, and toggle them back on `runsc restore`.
	GPUModeRunsc GPUMode = "runsc"
)

// FileEntry is one file of a stored snapshot, relative to the snapshot directory.
type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest describes one stored snapshot.
type Manifest struct {
	Schema    int       `json:"schema"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
	Identity  Identity  `json:"identity"`
	Host      HostFacts `json:"host"`
	GPUMode   GPUMode   `json:"gpu_mode"`
	Engine    string    `json:"engine"` // the pause hook used, e.g. "vllm-sleep-1"
	// Processes is how many processes the checkpointed tree had (vLLM V1 has an engine core).
	Processes int `json:"processes"`
	// CUDANsPids are the CUDA processes' PIDs inside the container (manual GPU mode).
	CUDANsPids []int `json:"cuda_ns_pids,omitempty"`
	// ControlAuth records that the snapshotted engine holds a control token (kept beside the
	// snapshot, never here): a restore must rotate it.
	ControlAuth bool               `json:"control_auth,omitempty"`
	Files       []FileEntry        `json:"files"`
	TotalBytes  int64              `json:"total_bytes"`
	Phases      map[string]float64 `json:"phases_s"`
}

// Reason codes recorded when a restore falls back to a normal start.
const (
	ReasonDisabled         = "disabled"
	ReasonNoSnapshot       = "no_snapshot"
	ReasonSchema           = "schema_mismatch"
	ReasonIdentity         = "identity_mismatch"
	ReasonGPUCount         = "gpu_count_mismatch"
	ReasonGPUModel         = "gpu_model_mismatch"
	ReasonComputeCap       = "compute_cap_mismatch"
	ReasonSMCount          = "sm_count_mismatch"
	ReasonDriver           = "driver_mismatch"
	ReasonCUDA             = "cuda_mismatch"
	ReasonTool             = "tool_version_mismatch"
	ReasonCorrupt          = "snapshot_corrupt"
	ReasonPrepare          = "bundle_prepare_failed"
	ReasonRestore          = "restore_failed"
	ReasonGPURestore       = "gpu_restore_failed"
	ReasonResume           = "engine_resume_failed"
	ReasonHostFacts        = "host_facts_unavailable"
	ReasonUnknownGPUFields = "gpu_facts_incomplete"
	ReasonRuntime          = "runtime_mismatch"
	ReasonNvproxyABI       = "nvproxy_abi_mismatch"
	ReasonGPUMode          = "gpu_mode_mismatch"
)

// Compatible returns "" when the snapshot may be restored for this identity on this host, or
// the first reason code it may not. Unknown facts (empty compute capability, zero SM count) on
// either side never count as a match.
func (m Manifest) Compatible(id Identity, host HostFacts, mode GPUMode) string {
	if m.Schema != ManifestSchema {
		return ReasonSchema
	}
	if m.Identity != id {
		return ReasonIdentity
	}
	if m.GPUMode != mode {
		return ReasonGPUMode
	}
	if len(m.Host.GPUs) != len(host.GPUs) {
		return ReasonGPUCount
	}
	for i, want := range m.Host.GPUs {
		got := host.GPUs[i]
		switch {
		case want.ComputeCap == "" || got.ComputeCap == "" || want.SMCount <= 0 || got.SMCount <= 0:
			return ReasonUnknownGPUFields
		case want.Name != got.Name:
			return ReasonGPUModel
		case want.ComputeCap != got.ComputeCap:
			return ReasonComputeCap
		case want.SMCount != got.SMCount:
			return ReasonSMCount
		}
	}
	if m.Host.Driver != host.Driver {
		return ReasonDriver
	}
	if m.Host.CUDA != host.CUDA {
		return ReasonCUDA
	}
	if m.Host.Runtime != host.Runtime {
		return ReasonRuntime
	}
	if host.runsc() {
		if m.Host.NvproxyABI != host.NvproxyABI {
			return ReasonNvproxyABI
		}
		if m.Host.Runsc != host.Runsc {
			return ReasonTool
		}
		return ""
	}
	if m.Host.CRIU != host.CRIU || m.Host.CudaCheckpoint != host.CudaCheckpoint {
		return ReasonTool
	}
	return ""
}

// sortedFiles returns the entries sorted by path, so manifests are byte-stable.
func sortedFiles(files []FileEntry) []FileEntry {
	out := slices.Clone(files)
	slices.SortFunc(out, func(a, b FileEntry) int { return strings.Compare(a.Path, b.Path) })
	return out
}
