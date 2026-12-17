package appspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// CUDAVersion is a CUDA major.minor version. The zero value means unknown.
type CUDAVersion struct {
	Major, Minor int
}

var cudaVersionText = regexp.MustCompile(`^([0-9]{1,3})(?:\.([0-9]{1,3}))?(?:\.[0-9]{1,6})?$`)

// ParseCUDAVersion reads "12", "12.9" or "13.2.1"; the patch level is dropped.
func ParseCUDAVersion(s string) (CUDAVersion, error) {
	m := cudaVersionText.FindStringSubmatch(s)
	if m == nil {
		return CUDAVersion{}, fmt.Errorf("invalid CUDA version %q", s)
	}
	major, _ := strconv.Atoi(m[1])
	minor := 0
	if m[2] != "" {
		minor, _ = strconv.Atoi(m[2])
	}
	if major < 1 {
		return CUDAVersion{}, fmt.Errorf("invalid CUDA version %q", s)
	}
	return CUDAVersion{Major: major, Minor: minor}, nil
}

func (v CUDAVersion) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// IsZero reports an unknown version.
func (v CUDAVersion) IsZero() bool { return v.Major == 0 }

// ImageCUDA is the CUDA toolkit an image is built for, as its verified config declares it.
type ImageCUDA struct {
	Version CUDAVersion `json:"version"`
	// Source is the config entry the version came from, such as CUDA_VERSION=13.2.1.
	Source string `json:"source"`
	// Tag is the image's own name for itself from its labels, when it gives one.
	Tag string `json:"tag,omitempty"`
	// ForwardCompatible is set when the image turns on CUDA forward-compatibility libraries it
	// ships itself, so it may run on an older driver.
	ForwardCompatible bool `json:"forward_compatible,omitempty"`
}

// ForwardCompatibilityEnv turns on the CUDA forward-compatibility libraries vLLM images ship
// (VLLM_CUDA_COMPATIBILITY_PATH); the image or the app's own env may set it.
const ForwardCompatibilityEnv = "VLLM_ENABLE_CUDA_COMPATIBILITY"

// EnvEnabled reads a boolean environment value the way vLLM does.
func EnvEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

var requireCUDA = regexp.MustCompile(`(?:^|\s)cuda>=([0-9]{1,3}(?:\.[0-9]{1,3})?)(?:\s|$)`)

// CUDA reads the CUDA version from the image config: the CUDA_VERSION variable NVIDIA's base
// images set, else the cuda>= term of NVIDIA_REQUIRE_CUDA. Nil means the image names no CUDA
// version (a CPU image, or one that installs CUDA some other way). Call it only on a proof
// that Resolve verified.
func (p ImageProof) CUDA() (*ImageCUDA, error) {
	var doc struct {
		Config struct {
			Env    []string          `json:"Env"`
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if err := json.Unmarshal(p.Config, &doc); err != nil {
		return nil, errors.New("image proof: unreadable image config")
	}
	env := map[string]string{}
	for _, e := range doc.Config.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			env[k] = v
		}
	}
	var out *ImageCUDA
	if raw := env["CUDA_VERSION"]; raw != "" {
		v, err := ParseCUDAVersion(raw)
		if err != nil {
			return nil, fmt.Errorf("image proof: %w in CUDA_VERSION", err)
		}
		out = &ImageCUDA{Version: v, Source: "CUDA_VERSION=" + raw}
	} else if m := requireCUDA.FindStringSubmatch(env["NVIDIA_REQUIRE_CUDA"]); m != nil {
		v, err := ParseCUDAVersion(m[1])
		if err != nil {
			return nil, fmt.Errorf("image proof: %w in NVIDIA_REQUIRE_CUDA", err)
		}
		out = &ImageCUDA{Version: v, Source: "NVIDIA_REQUIRE_CUDA=cuda>=" + m[1]}
	}
	if out == nil {
		return nil, nil
	}
	out.ForwardCompatible = EnvEnabled(env[ForwardCompatibilityEnv])
	for _, label := range []string{"ai.vllm.image.tag", "org.opencontainers.image.version"} {
		if tag := doc.Config.Labels[label]; imageTagLabel.MatchString(tag) {
			out.Tag = tag
			break
		}
	}
	return out, nil
}

// imageTagLabel accepts only a plain repository:tag, so a label never carries text into a message.
var imageTagLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,200}:[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
