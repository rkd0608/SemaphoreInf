package appapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func (s *Server) EnableManagedBuildPreparations(directory string, maxBytes int64) error {
	if s.objects == nil || s.managedDeployments == nil || maxBytes <= 0 || maxBytes > 1<<40 {
		return errors.New("managed weight preparation requires a hosted artifact store and explicit byte limit")
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("managed weight preparation requires an existing private scratch directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if root == s.sourceRoot {
		return errors.New("managed weights and build source require separate roots")
	}
	s.managedPreparationRoot, s.managedPreparationMaxBytes = root, maxBytes
	return nil
}

func (s *Server) RunManagedBuildPreparations(ctx context.Context) {
	store, ok := s.store.(interface {
		artifactPreparationStore
		PendingManagedBuildPreparations(context.Context) ([]appdir.ManagedBuildPreparation, error)
	})
	if !ok || s.managedPreparationRoot == "" {
		return
	}
	var workers sync.WaitGroup
	active := map[string]context.CancelFunc{}
	done := make(chan string, 2)
	defer workers.Wait()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastCleanup := time.Time{}
	for {
		select {
		case <-ctx.Done():
			for _, cancel := range active {
				cancel()
			}
			return
		case id := <-done:
			active[id]()
			delete(active, id)
		case <-ticker.C:
			if time.Since(lastCleanup) > time.Hour {
				s.cleanupManagedBuildPreparations(ctx)
				lastCleanup = time.Now()
			}
			pending, err := store.PendingManagedBuildPreparations(ctx)
			if err != nil {
				continue
			}
			eligible := map[string]bool{}
			for _, w := range pending {
				eligible[w.OperationID] = true
			}
			for id, cancel := range active {
				if !eligible[id] {
					cancel()
				}
			}
			for _, w := range pending {
				if _, ok := active[w.OperationID]; ok || len(active) >= 2 {
					continue
				}
				work, cancel := context.WithDeadline(ctx, w.Deadline)
				active[w.OperationID] = cancel
				workers.Add(1)
				go func() { defer workers.Done(); s.prepareManagedBuild(work, store, w); done <- w.OperationID }()
			}
		}
	}
}

func (s *Server) prepareManagedBuild(ctx context.Context, store artifactPreparationStore, w appdir.ManagedBuildPreparation) {
	job, err := store.EnsureArtifactPreparation(ctx, w.Organization, w.App, w.Revision)
	if err != nil || job.PreparedAt != nil || job.Token == "" {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
	defer cancel()
	input, raw, err := store.ArtifactPreparationInput(ctx, job.ID, job.Token)
	if err != nil {
		return
	}
	spec, err := appspec.Parse(raw)
	if err != nil || spec.Artifacts == nil || !s.managedWeightsFit(spec) {
		return
	}
	grants, err := s.objects.DownloadGrantsUntil(ctx, w.Organization, w.App, *spec.Artifacts, job.ExpiresAt)
	if err != nil {
		return
	}
	if err := store.MarkArtifactPreparationGrantsIssued(ctx, job.ID, job.Token); err != nil {
		return
	}
	scratch := filepath.Join(s.managedPreparationRoot, "managed-weight-"+job.ID)
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			s.log.Warn("managed weight scratch cleanup pending", "operation", w.OperationID)
		}
	}()
	local, err := appartifact.OpenLocal(scratch)
	if err != nil {
		return
	}
	if err := local.CheckPreparationSpace(*spec.Artifacts); err != nil {
		s.log.Warn("managed weight preparation has insufficient scratch capacity", "operation", w.OperationID, "error", err)
		return
	}
	digest, err := local.PrepareFromObjects(ctx, w.Organization, spec, grants)
	if err != nil || digest != input.ArtifactSHA256 {
		return
	}
	_ = store.CompleteArtifactPreparation(ctx, job.ID, job.Token, appdir.ArtifactPreparationResult{SpecSHA256: input.SpecSHA256, ArtifactSHA256: digest})
}

func (s *Server) cleanupManagedBuildPreparations(ctx context.Context) {
	store, ok := s.store.(interface {
		ManagedBuildPreparationLive(context.Context, string) (bool, error)
	})
	if !ok {
		return
	}
	entries, err := os.ReadDir(s.managedPreparationRoot)
	if err != nil {
		return
	}
	removed := 0
	for _, entry := range entries {
		if ctx.Err() != nil || removed >= 32 {
			return
		}
		id := strings.TrimPrefix(entry.Name(), "managed-weight-")
		if !opaqueOrgID(id, "prep_") || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < 2*time.Hour {
			continue
		}
		live, err := store.ManagedBuildPreparationLive(ctx, id)
		if err != nil || live {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.managedPreparationRoot, entry.Name())); err != nil {
			s.log.Warn("managed weight scratch cleanup pending")
			continue
		}
		removed++
	}
}

func (s *Server) managedWeightsFit(spec appspec.Spec) bool {
	if spec.Artifacts == nil {
		return true
	}
	var total int64
	for _, file := range spec.Artifacts.Files {
		if file.Size < 0 || file.Size > s.managedPreparationMaxBytes-total {
			return false
		}
		total += file.Size
	}
	return total > 0
}
