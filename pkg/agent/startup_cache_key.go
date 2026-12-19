package agent

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unicode"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// StartupCacheFormat versions the key and the archive layout. Raising it invalidates every
// cache: an old cache then misses, it is never read in a new layout.
const StartupCacheFormat = 1

// StartupCacheKeyInput is everything a startup cache depends on (report §6.2): the image,
// the revision configuration, the weights, the GPU SKU (name, compute capability and SM
// count), the GPU count and the driver, which the CUDA PTX cache is keyed on, and the host CPU
// (architecture and model), which CPU-side compiled code (torch inductor's C++ kernels, numba)
// is built for.
type StartupCacheKeyInput struct {
	ImageDigest        string `json:"image_digest"`
	RevisionConfigHash string `json:"revision_config_hash"`
	WeightsArtifactID  string `json:"weights_artifact_id"`
	GPUName            string `json:"gpu_name"`
	ComputeCap         string `json:"compute_cap"`
	SMCount            int    `json:"sm_count"`
	GPUsPerReplica     int    `json:"gpus_per_replica"`
	DriverVersion      string `json:"driver_version"`
	CPUArch            string `json:"cpu_arch"`
	CPUModel           string `json:"cpu_model,omitempty"`
}

// hostCPUModel is the worker's CPU model name, read once ("" where the OS does not say).
var hostCPUModel = sync.OnceValue(func() string { return cpuModelFrom("/proc/cpuinfo") })

// cpuModelFrom reads the first "model name" of a /proc/cpuinfo file.
func cpuModelFrom(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		name, value, ok := strings.Cut(scan.Text(), ":")
		if ok && strings.TrimSpace(name) == "model name" {
			return cleanCPUModel(value)
		}
	}
	return ""
}

// cleanCPUModel keeps a CPU model printable, single-spaced and bounded.
func cleanCPUModel(v string) string {
	v = strings.Join(strings.FieldsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if len(v) > 128 {
		v = v[:128]
	}
	return v
}

var (
	hex64      = regexp.MustCompile(`^[a-f0-9]{64}$`)
	cpuArch    = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)
	cacheImage = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	// ErrStartupCacheUnkeyed means the worker could not read enough GPU facts to key a cache.
	// The start then runs without one; it never guesses a key.
	ErrStartupCacheUnkeyed = errors.New("startup cache: GPU facts incomplete, no cache key")
)

// Key is sha256 over the canonical JSON of the format and the inputs, as 64 hex digits.
func (in StartupCacheKeyInput) Key() (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		Format int `json:"format_version"`
		StartupCacheKeyInput
	}{StartupCacheFormat, in})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (in StartupCacheKeyInput) validate() error {
	if !cacheImage.MatchString(in.ImageDigest) || !hex64.MatchString(in.RevisionConfigHash) ||
		(in.WeightsArtifactID != "" && !hex64.MatchString(in.WeightsArtifactID)) {
		return errors.New("startup cache: image digest, config hash and weights id must be sha256 values")
	}
	if in.GPUsPerReplica < 0 || in.GPUsPerReplica > appspec.MaxGPUsPerReplica {
		return errors.New("startup cache: gpus per replica out of range")
	}
	if !cpuArch.MatchString(in.CPUArch) || cleanCPUModel(in.CPUModel) != in.CPUModel {
		return errors.New("startup cache: host CPU architecture or model invalid")
	}
	cpu := in.GPUsPerReplica == 0
	empty := in.GPUName == "" && in.ComputeCap == "" && in.SMCount == 0 && in.DriverVersion == ""
	if cpu != empty {
		return ErrStartupCacheUnkeyed
	}
	if !cpu && (strings.TrimSpace(in.GPUName) != in.GPUName || !computeCapValue.MatchString(in.ComputeCap) ||
		in.SMCount <= 0 || !driverField.MatchString("Driver Version : "+in.DriverVersion)) {
		return ErrStartupCacheUnkeyed
	}
	return nil
}

// ImageDigestOf returns the manifest digest a spec's image is pinned to.
func ImageDigestOf(image string) string {
	_, digest, ok := strings.Cut(image, "@")
	if !ok {
		return ""
	}
	return digest
}

// StartupCacheKeyFor builds the key input for a replica from its spec and the readings of
// exactly its own GPU set. Every GPU of the set must be the same SKU with known facts.
func StartupCacheKeyFor(spec appspec.Spec, set []GPUReading) (StartupCacheKeyInput, error) {
	in := StartupCacheKeyInput{
		ImageDigest:        ImageDigestOf(spec.Image),
		RevisionConfigHash: spec.StartupConfigHash(),
		GPUsPerReplica:     spec.GPU.Count,
		CPUArch:            runtime.GOARCH,
		CPUModel:           hostCPUModel(),
	}
	if spec.Artifacts != nil {
		id, err := spec.Artifacts.Digest()
		if err != nil {
			return StartupCacheKeyInput{}, err
		}
		in.WeightsArtifactID = id
	}
	if spec.GPU.Count == 0 {
		return in, in.validate()
	}
	if len(set) != spec.GPU.Count {
		return StartupCacheKeyInput{}, ErrStartupCacheUnkeyed
	}
	first := set[0]
	for _, r := range set {
		if r.Name != first.Name || r.ComputeCap != first.ComputeCap || r.SMCount != first.SMCount ||
			r.DriverVersion != first.DriverVersion {
			return StartupCacheKeyInput{}, ErrStartupCacheUnkeyed
		}
	}
	in.GPUName, in.ComputeCap, in.SMCount, in.DriverVersion = first.Name, first.ComputeCap, first.SMCount, first.DriverVersion
	return in, in.validate()
}
