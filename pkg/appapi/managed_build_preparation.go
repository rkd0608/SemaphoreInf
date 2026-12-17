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
	root, err := privateScratchRoot(directory)
	if err != nil {
		return errors.New("managed weight preparation requires an existing private scratch directory")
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
				// The claim is renewed while the download progresses; the liveness check above
				// and the job lease end the work when it lapses (ADR-141 amendment 2). A store
				// that cannot renew claims keeps the claim's own deadline.
				work, cancel := context.WithCancel(ctx)
				if _, renews := any(store).(interface {
					RenewManagedBuildPreparation(context.Context, appdir.ManagedBuildPreparation) (time.Time, error)
				}); !renews {
					cancel()
					work, cancel = context.WithDeadline(ctx, w.Deadline)
				}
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
	var renew func(context.Context) error
	if renewer, ok := store.(interface {
		RenewManagedBuildPreparation(context.Context, appdir.ManagedBuildPreparation) (time.Time, error)
	}); ok {
		renew = func(ctx context.Context) error {
			_, err := renewer.RenewManagedBuildPreparation(ctx, w)
			return err
		}
	}
	reason, retry = s.prepareRevisionWeights(ctx, store, w.Organization, w.App, w.Revision, w.Attempt, w.OperationID, renew)
	if reason == preparationBusy {
		return "preparation_authority", true
	}
	return reason, retry
}

// preparationBusy means another preparer holds the revision's live job. It is not a failure.
const preparationBusy = "preparation_busy"

// prepareRevisionWeights streams one revision's weights from the hosted store, checks every
// digest without keeping a copy and records the prepared receipt. logKey names the work in logs.
// renewOperation, when not nil, extends the claim of the operation this preparation runs for.
func (s *Server) prepareRevisionWeights(ctx context.Context, store artifactPreparationStore, org, app, revision string, attempt int, logKey string, renewOperation func(context.Context) error) (reason string, retry bool) {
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
	lease := s.holdPreparationLease(ctx, store, job, renewOperation)
	defer lease.stop()
	ctx = lease.ctx
	input, raw, err := store.ArtifactPreparationInput(ctx, job.ID, job.Token)
	if err != nil {
		permanent := errors.Is(err, appdir.ErrArtifactUnprepared) || errors.Is(err, appdir.ErrUnauthorized) || errors.Is(err, appdir.ErrForbidden) || errors.Is(err, appdir.ErrNotFound) || errors.Is(err, appdir.ErrStateConflict) || errors.Is(err, appdir.ErrInvalid)
		return "preparation_input", !permanent
	}
	spec, err := appspec.Parse(raw)
	if err != nil || spec.Artifacts == nil || !s.managedWeightsFit(spec) {
		return "preparation_input", false
	}
	if err := store.MarkArtifactPreparationGrantsIssued(ctx, job.ID, job.Token); err != nil {
		return "preparation_grants", true
	}
	// Grants are signed no further than the live lease and re-signed before they expire, so a
	// revision may stream for longer than one grant or one lease (ADR-141 amendment 2).
	source := func(ctx context.Context) ([]appartifact.ObjectGrant, error) {
		return s.objects.DownloadGrantsUntil(ctx, w.Organization, w.App, *spec.Artifacts, lease.Expires())
	}
	refresh := s.preparationGrantRefresh
	if refresh <= 0 {
		refresh = preparationGrantRefresh
	}
	// Hash the weights as they stream; nothing lands on this host's disk, so its root volume
	// does not bound a model's size (ADR-141, amended 2026-12-17). Workers still materialize.
	digest, err := appartifact.VerifyObjectsRenewing(ctx, spec, source, refresh)
	if errors.Is(err, appartifact.ErrArtifactGrants) {
		return "preparation_grants", true
	}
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
