package appspec

import (
	"math"
	"slices"
	"strings"
	"testing"
)

func TestArtifactManifestByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sizes []int64
		valid bool
	}{
		{"former-limit-plus-one", []int64{(8 << 30) + 1}, true},
		{"reality-quest-total", []int64{17_545_914_364}, true},
		{"former-32-gib-limit-plus-one", []int64{(32 << 30) + 1}, true},
		{"qwen3-omni-bf16-total", []int64{70_500_000_000}, true},
		{"single-file-boundary", []int64{128 << 30}, true},
		{"aggregate-boundary", []int64{64 << 30, 64 << 30, 0}, true},
		{"single-file-over", []int64{(128 << 30) + 1}, false},
		{"aggregate-over", []int64{64 << 30, (64 << 30) + 1}, false},
		{"negative", []int64{-1}, false},
		{"overflow", []int64{1, math.MaxInt64}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ArtifactManifest{MountPath: ArtifactMountRoot}
			for i, size := range tc.sizes {
				m.Files = append(m.Files, ArtifactFile{Path: strings.Repeat("a", i+1), Size: size, SHA256: "sha256:" + strings.Repeat("0", 64)})
			}
			_, err := m.Digest()
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestArtifactManifestBindsCanonicalSpecAndRejectsUnsafePaths(t *testing.T) {
	spec, err := Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	file := ArtifactFile{Path: "weights/a", Size: 1, SHA256: "sha256:" + strings.Repeat("0", 64)}
	other := file
	other.Path = "weights/b"
	spec.Artifacts = &ArtifactManifest{MountPath: ArtifactMountRoot, Files: []ArtifactFile{file, other}}
	original, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(spec.Artifacts.Files)
	if digest, err := spec.Digest(); err != nil || digest != original {
		t.Fatalf("reordering identical manifest entries changed spec identity: %v", err)
	}
	spec.Artifacts.MountPath += "/changed"
	if digest, err := spec.Digest(); err != nil || digest == original {
		t.Fatalf("mount change did not change spec identity: %v", err)
	}
	for _, bad := range []string{"/absolute", "weights/../file", "weights//file", "weights/a/child", "Weights/B", "weights/a"} {
		other.Path = bad
		manifest := ArtifactManifest{MountPath: ArtifactMountRoot, Files: []ArtifactFile{file, other}}
		if err := manifest.Validate(); err == nil {
			t.Fatalf("accepted invalid artifact path %q", bad)
		}
	}
	spec.Artifacts.MountPath = "/proc"
	if _, err := spec.Digest(); err == nil {
		t.Fatal("accepted an artifact mount over /proc")
	}
}
