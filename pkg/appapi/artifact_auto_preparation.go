package appapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// EnableArtifactPreparations lets this API prepare the weights of every active or desired
// revision itself, whichever way it was deployed. Before this, only hosted builds were prepared
// automatically and an imported or uploaded revision waited for an operator.
func (s *Server) EnableArtifactPreparations(directory string, maxBytes int64) error {
	if s.objects == nil || maxBytes <= 0 || maxBytes > 1<<40 {
		return errors.New("weight preparation requires a hosted artifact store and a byte limit")
	}
	root, err := privateScratchRoot(directory)
	if err != nil {
		return errors.New("weight preparation requires an existing private scratch directory")
	}
	if s.sourceRoot != "" && root == s.sourceRoot {
		return errors.New("weights and build source require separate roots")
	}
	s.managedPreparationRoot, s.managedPreparationMaxBytes = root, maxBytes
	s.autoPreparation = true
	return nil
}

type autoPreparationStore interface {
	artifactPreparationStore
	PendingArtifactPreparations(context.Context) ([]appdir.PendingArtifactPreparation, error)
	RecordArtifactPreparationFailure(context.Context, string, string, string, string, bool) error
}

// autoPreparationTick is how often the API looks for revisions to prepare.
var autoPreparationTick = 2 * time.Second

// RunArtifactPreparations prepares one revision at a time: the API host's scratch disk is
// shared with the API itself, and weights are tens of gigabytes.
func (s *Server) RunArtifactPreparations(ctx context.Context) {
	store, ok := s.store.(autoPreparationStore)
	if !ok || !s.autoPreparation {
		return
	}
	// A failure with no job row to record it on (the enrollment itself failed) waits here.
	skipUntil := map[string]time.Time{}
	ticker := time.NewTicker(autoPreparationTick)
	defer ticker.Stop()
	lastCleanup := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Since(lastCleanup) > time.Hour {
			s.cleanupManagedBuildPreparations(ctx)
			lastCleanup = time.Now()
		}
		pending, err := store.PendingArtifactPreparations(ctx)
		if err != nil {
			s.log.Warn("weight preparation scan failed", "error", err.Error())
			continue
		}
		for _, p := range pending {
			key := p.Organization + "/" + p.App + "/" + p.Revision
			if time.Now().Before(skipUntil[key]) {
				continue
			}
			s.prepareOneRevision(ctx, store, p, key, skipUntil)
			break // one at a time; the next tick takes the next revision
		}
	}
}

func (s *Server) prepareOneRevision(ctx context.Context, store autoPreparationStore, p appdir.PendingArtifactPreparation, key string, skipUntil map[string]time.Time) {
	started := time.Now()
	s.log.Info("weight preparation started", "org", p.Organization, "app", p.App, "revision", p.Revision, "attempt", p.Attempts+1)
	reason, retry := s.prepareRevisionWeights(ctx, store, p.Organization, p.App, p.Revision, p.Attempts+1, key, nil)
	switch reason {
	case "":
		delete(skipUntil, key)
		s.log.Info("weight preparation finished", "org", p.Organization, "app", p.App, "revision", p.Revision, "seconds", int(time.Since(started).Seconds()))
		return
	case preparationBusy:
		skipUntil[key] = time.Now().Add(autoPreparationTick * 5)
		return
	}
	if ctx.Err() != nil {
		return // shutting down: the expired job lets the next API host retry
	}
	skipUntil[key] = time.Now().Add(appdir.ArtifactPreparationRetryWait(p.Attempts))
	report, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err := store.RecordArtifactPreparationFailure(report, p.Organization, p.App, p.Revision, reason, retry); err != nil {
		s.log.Warn("weight preparation outcome not recorded", "org", p.Organization, "app", p.App, "revision", p.Revision)
	}
	level := s.log.Warn
	if !retry || p.Attempts+1 >= appdir.MaxArtifactPreparationAttempts {
		level = s.log.Error
	}
	level("weight preparation failed", "org", p.Organization, "app", p.App, "revision", p.Revision, "reason", reason, "retry", retry, "attempt", p.Attempts+1)
}

// privateScratchRoot resolves symlinks first, then requires the real directory to be private.
// systemd's StateDirectory under DynamicUser is a symlink into /var/lib/private.
func privateScratchRoot(directory string) (string, error) {
	root, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("scratch is not a private directory")
	}
	return root, nil
}
