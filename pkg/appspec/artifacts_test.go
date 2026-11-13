package appspec

import (
	"slices"
	"strings"
	"testing"
)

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
