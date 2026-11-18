package appartifact

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestLocalStorePublishesAndRechecksOnlyTheDeclaredBundle(t *testing.T) {
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("local-weights")
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{
		Path: "data/weights", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data)),
	}}}
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	org := "org_" + strings.Repeat("1", 64)
	source := t.TempDir()
	if err := os.Mkdir(filepath.Join(source, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(source, "data", "weights")
	if err := os.Symlink("outside", filename); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Prepare(t.Context(), org, spec, source); err == nil {
		t.Fatal("symlink input was accepted")
	}
	if _, err := store.Verify(t.Context(), org, spec); err == nil {
		t.Fatal("failed preparation left a usable bundle")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var publishers sync.WaitGroup
	for range 2 {
		publishers.Go(func() {
			if _, err := store.Prepare(t.Context(), org, spec, source); err != nil {
				t.Error(err)
			}
		})
	}
	publishers.Wait()
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	files, err := store.Verify(t.Context(), org, spec)
	if err != nil {
		t.Fatal(err)
	}
	foreign := "org_" + strings.Repeat("2", 64)
	if _, err := store.Verify(t.Context(), foreign, spec); err == nil {
		t.Fatal("same manifest resolved in a different organization")
	}
	if err := os.Symlink(org, filepath.Join(root, foreign)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(t.Context(), foreign, spec); err == nil {
		t.Fatal("organization alias resolved to a foreign bundle")
	}
	unexpected := filepath.Join(files, "unlisted")
	if err := os.WriteFile(unexpected, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(t.Context(), org, spec); err == nil {
		t.Fatal("unlisted file was accepted")
	}
	if err := os.Remove(unexpected); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(files), "complete")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(t.Context(), org, spec); err == nil {
		t.Fatal("incomplete bundle was accepted")
	}
}
