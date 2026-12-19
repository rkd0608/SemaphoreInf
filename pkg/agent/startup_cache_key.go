package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// StartupCacheFormat versions the key and the archive layout. Raising it invalidates every
// cache: an old cache then misses, it is never read in a new layout.
const StartupCacheFormat = 1

// StartupCacheKeyInput is everything a startup cache depends on (report §6.2): the image,
// the revision configuration, the weights, the GPU SKU (name, compute capability and SM
// count), the GPU count and the driver, which the CUDA PTX cache is keyed on.
type StartupCacheKeyInput struct {
	ImageDigest        string `json:"image_digest"`
	RevisionConfigHash string `json:"revision_config_hash"`
	WeightsArtifactID  string `json:"weights_artifact_id"`
	GPUName            string `json:"gpu_name"`
	ComputeCap         string `json:"compute_cap"`
	SMCount            int    `json:"sm_count"`
	GPUsPerReplica     int    `json:"gpus_per_replica"`
	DriverVersion      string `json:"driver_version"`
}

var (
	hex64      = regexp.MustCompile(`^[a-f0-9]{64}$`)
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
