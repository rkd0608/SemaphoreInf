package appspec

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

const ArtifactMountRoot = "/semaphore/artifacts"

const (
	maxArtifactFiles = 256
	// MaxArtifactBytes bounds the total declared bytes in one verified bundle: 128 GiB since
	// 2026-12-17 (was 32 GiB), so Qwen3-Omni's 70.5 GB BF16 weights fit (Plan 39 B4, ADR-141
	// amendment). A worker's own disk is the per-model bound below this ceiling.
	MaxArtifactBytes int64 = 128 << 30
)

var artifactPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ArtifactManifest declares the exact files mounted from a prepared local bundle.
type ArtifactManifest struct {
	// MountPath is where the files appear in the container: /semaphore/artifacts or a
	// directory under it.
	MountPath string `json:"mount_path"`
	// Files lists 1-256 files, 128 GiB in total at most.
	Files []ArtifactFile `json:"files"`
}

// ArtifactFile is one declared file; the platform mounts it only if size and digest match.
type ArtifactFile struct {
	// Path is relative to mount_path: letters, digits, '.', '_', '-' and '/', at most 240
	// characters.
	Path string `json:"path"`
	// Size is the file's size in bytes.
	Size int64 `json:"size"`
	// SHA256 is the file's digest as 64 lowercase hex digits.
	SHA256 string `json:"sha256"`
}

func validArtifactPath(name string) bool {
	return name != "." && len(name) <= 240 && fs.ValidPath(name) && artifactPath.MatchString(name)
}

func (m ArtifactManifest) Validate() error {
	if m.MountPath != ArtifactMountRoot {
		suffix, ok := strings.CutPrefix(m.MountPath, ArtifactMountRoot+"/")
		if !ok || !validArtifactPath(suffix) {
			return errors.New("artifacts: mount_path must be within /semaphore/artifacts")
		}
	}
	if len(m.Files) == 0 || len(m.Files) > maxArtifactFiles {
		return errors.New("artifacts: manifest requires 1–256 files")
	}
	paths := make(map[string]bool, len(m.Files))
	spellings := make(map[string]string, len(m.Files))
	var size int64
	for _, file := range m.Files {
		if !validArtifactPath(file.Path) || paths[file.Path] || !imageDigest.MatchString(file.SHA256) {
			return errors.New("artifacts: invalid or duplicate file path or SHA-256")
		}
		if file.Size < 0 || file.Size > MaxArtifactBytes-size {
			return errors.New("artifacts: total size must be at most 128 GiB")
		}
		size += file.Size
		paths[file.Path] = true
		for name := file.Path; name != "."; name = path.Dir(name) {
			folded := strings.ToLower(name)
			if previous, ok := spellings[folded]; ok && previous != name {
				return errors.New("artifacts: paths must be distinct on case-insensitive filesystems")
			}
			spellings[folded] = name
		}
	}
	for name := range paths {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if paths[parent] {
				return errors.New("artifacts: file path also names a directory")
			}
		}
	}
	return nil
}

// Canonical returns a copy with files in path order.
func (m ArtifactManifest) Canonical() ArtifactManifest {
	m.Files = slices.Clone(m.Files)
	slices.SortFunc(m.Files, func(a, b ArtifactFile) int { return strings.Compare(a.Path, b.Path) })
	return m
}

// Digest identifies a bundle in the operator's artifact store.
func (m ArtifactManifest) Digest() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(m.Canonical())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}
