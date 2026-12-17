package appapi

import (
	"context"
	"errors"
	"fmt"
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
		ManagedBuildPreparationActive(context.Context, string) (bool, error)
		ClaimManagedBuildPreparation(context.Context, appdir.ManagedBuildPreparation) (appdir.ManagedBuildPreparation, error)
		FinishManagedBuildPreparation(context.Context, appdir.ManagedBuildPreparation, string, bool) error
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
			// The pending query excludes leased work. Check active ownership separately so
			// cancelling an operation still interrupts its in-flight download promptly.
			for id, cancel := range active {
				live, err := store.ManagedBuildPreparationActive(ctx, id)
				if err == nil && !live {
					cancel()
				}
			}
			pending, err := store.PendingManagedBuildPreparations(ctx)
			if err != nil {
				continue
			}
			for _, w := range pending {
				if _, ok := active[w.OperationID]; ok || len(active) >= 2 {
					continue
				}
				w, err = store.ClaimManagedBuildPreparation(ctx, w)
				if err != nil {
					continue
				}
				work, cancel := context.WithDeadline(ctx, w.Deadline)
				active[w.OperationID] = cancel
				workers.Add(1)
				go func() {
					defer workers.Done()
					reason, retry := s.prepareManagedBuild(work, store, w)
					// Report even when the download context expired. Durable fencing rejects late owners.
					report, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					defer stop()
					if err := store.FinishManagedBuildPreparation(report, w, reason, retry); err != nil {
						s.log.Warn("managed weight outcome persistence failed", "operation", w.OperationID)
					}
					done <- w.OperationID
				}()
			}
		}
	}
}

func (s *Server) prepareManagedBuild(ctx context.Context, store artifactPreparationStore, w appdir.ManagedBuildPreparation) (reason string, retry bool) {
	reason, retry = s.prepareRevisionWeights(ctx, store, w.Organization, w.App, w.Revision, w.Attempt, w.OperationID)
	if reason == preparationBusy {
		return "preparation_authority", true
	}
	return reason, retry
}

// preparationBusy means another preparer holds the revision's live job. It is not a failure.
const preparationBusy = "preparation_busy"

// prepareRevisionWeights downloads one revision's weights from the hosted store into private
// scratch, checks every digest and records the prepared receipt. logKey names the work in logs.
func (s *Server) prepareRevisionWeights(ctx context.Context, store artifactPreparationStore, org, app, revision string, attempt int, logKey string) (reason string, retry bool) {
	w := struct{ Organization, App, Revision, OperationID string }{org, app, revision, logKey}
	job, err := store.EnsureArtifactPreparation(ctx, w.Organization, w.App, w.Revision)
	if errors.Is(err, appdir.ErrStateConflict) {
		return preparationBusy, true
	}
	if err != nil {
		return "preparation_authority", true
	}
	if job.PreparedAt != nil {
		return "", false
	}
	if job.Token == "" {
		return "preparation_authority", true
	}
	// On a normal failed attempt release only our own credential, so a retry can
	// enroll immediately. Interrupted owners retain the existing expiry fence.
	defer func() {
		if reason != "" {
			if releaser, ok := store.(interface {
				ReleaseArtifactPreparation(context.Context, string, string) error
			}); ok {
				report, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer stop()
				if err := releaser.ReleaseArtifactPreparation(report, job.ID, job.Token); err != nil {
					s.log.Warn("managed weight grant release pending", "operation", w.OperationID)
				}
			}
		}
	}()
	ctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
	defer cancel()
	input, raw, err := store.ArtifactPreparationInput(ctx, job.ID, job.Token)
	if err != nil {
		permanent := errors.Is(err, appdir.ErrArtifactUnprepared) || errors.Is(err, appdir.ErrUnauthorized) || errors.Is(err, appdir.ErrForbidden) || errors.Is(err, appdir.ErrNotFound) || errors.Is(err, appdir.ErrStateConflict) || errors.Is(err, appdir.ErrInvalid)
		return "preparation_input", !permanent
	}
	spec, err := appspec.Parse(raw)
	if err != nil || spec.Artifacts == nil || !s.managedWeightsFit(spec) {
		return "preparation_input", false
	}
	grants, err := s.objects.DownloadGrantsUntil(ctx, w.Organization, w.App, *spec.Artifacts, job.ExpiresAt)
	if err != nil {
		return "preparation_grants", true
	}
	if err := store.MarkArtifactPreparationGrantsIssued(ctx, job.ID, job.Token); err != nil {
		return "preparation_grants", true
	}
	scratch := filepath.Join(s.managedPreparationRoot, fmt.Sprintf("managed-weight-%s-%d", job.ID, attempt))
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return "preparation_scratch", false
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			s.log.Warn("managed weight scratch cleanup pending", "operation", w.OperationID)
		}
	}()
	local, err := appartifact.OpenLocal(scratch)
	if err != nil {
		return "preparation_scratch", false
	}
	if err := local.CheckPreparationSpace(*spec.Artifacts); err != nil {
		s.log.Warn("managed weight preparation has insufficient scratch capacity", "operation", w.OperationID)
		return "preparation_space", false
	}
	digest, err := local.PrepareFromObjects(ctx, w.Organization, spec, grants)
	if errors.Is(err, appartifact.ErrArtifactIntegrity) {
		return "preparation_digest", false
	}
	if err != nil {
		return "preparation_download", true
	}
	if digest != input.ArtifactSHA256 {
		return "preparation_digest", false
	}
	if err := store.CompleteArtifactPreparation(ctx, job.ID, job.Token, appdir.ArtifactPreparationResult{SpecSHA256: input.SpecSHA256, ArtifactSHA256: digest}); err != nil {
		return "preparation_completion", true
	}
	return "", false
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
		name := strings.TrimPrefix(entry.Name(), "managed-weight-")
		id := name
		if split := strings.LastIndex(name, "-"); split > 0 {
			id = name[:split]
		}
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
