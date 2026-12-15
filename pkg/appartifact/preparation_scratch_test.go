package appartifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPreparationScratchCleanupAndExclusiveOwnership(t *testing.T) {
	root := filepath.Join(t.TempDir(), "scratch")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, "verification-crashed")
	if err := os.Mkdir(stale, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "weights"), []byte("abandoned bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "retained-worker-store")
	if err := os.Mkdir(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		sentinel := errors.New("verification failed")
		err := WithPreparationScratch(t.Context(), root, func(s *LocalStore) error {
			if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("stale bytes retained", err)
			}
			if err := os.WriteFile(filepath.Join(s.root, "weights"), []byte("verified bytes"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
			defer cancel()
			if err := WithPreparationScratch(ctx, root, func(*LocalStore) error { t.Fatal("concurrent scratch entered"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("lock wait", err)
			}
			if fail {
				return sentinel
			}
			return nil
		})
		if (fail && !errors.Is(err, sentinel)) || (!fail && err != nil) {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "verification-") {
				t.Fatal("scratch leaked", e.Name())
			}
		}
		if _, err := os.Stat(foreign); err != nil {
			t.Fatal("unrelated store removed", err)
		}
	}
}

func TestPreparationSpaceRefusesBeforeMaterialization(t *testing.T) {
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	m := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 1, SHA256: "sha256:" + strings.Repeat("0", 64)}}}
	if err := s.CheckPreparationSpace(m); err != nil {
		t.Fatal(err)
	}
	m.Files[0].Size = appspec.MaxArtifactBytes
	needed := uint64(appspec.MaxArtifactBytes) + (256 << 20)
	if err := checkPreparationCapacity(m, needed); err != nil {
		t.Fatal(err)
	}
	if err := checkPreparationCapacity(m, needed-1); err == nil || !strings.Contains(err.Error(), "insufficient preparation disk space") {
		t.Fatal("capacity refusal", err)
	}
	m.Files[0].Size = -1
	if err := s.CheckPreparationSpace(m); err == nil {
		t.Fatal("invalid size accepted")
	}
}
