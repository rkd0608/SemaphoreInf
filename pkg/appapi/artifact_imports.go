package appapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type artifactImportStore interface {
	CreateArtifactImport(context.Context, string, string, string, appdir.ArtifactImportRequest) (appdir.ArtifactImport, error)
	OrgArtifactImport(context.Context, string, string, string, string, bool) (appdir.ArtifactImport, error)
	ClaimArtifactImport(context.Context) (appdir.ArtifactImport, error)
	RenewArtifactImport(context.Context, string, string) error
	FinishArtifactImport(context.Context, string, string, appartifact.PrepareReport, string) error
}
type publicImportPublisher interface {
	ImportPublic(context.Context, string, string, appspec.ArtifactManifest, map[string]string, *appartifact.PublicImporter) (string, appartifact.PrepareReport, error)
}

func (s *Server) EnablePublicArtifactImports(p *appartifact.PublicImporter) error {
	if p == nil || s.orgs == nil || s.objects == nil {
		return errors.New("appapi: public imports require organization uploads and an operator source policy")
	}
	if _, ok := s.store.(artifactImportStore); !ok {
		return errors.New("appapi: durable artifact import store required")
	}
	s.artifactImporter = p
	s.importPublisher = s.objects
	return nil
}

const importRoot = "/v1/orgs/{org}/apps/{app}/artifact-imports"

func (s *Server) artifactImportRoutes(mux *http.ServeMux, store artifactImportStore) {
	mux.HandleFunc("POST "+importRoot, func(w http.ResponseWriter, r *http.Request) {
		if !s.authorizeArtifact(w, r, true) {
			return
		}
		var body appdir.ArtifactImportRequest
		if !decodeOrgBody(r, &body) || body.Validate() != nil || s.artifactImporter.Validate(body.Manifest, body.Sources) != nil {
			reply(w, http.StatusBadRequest, nil, "valid pinned public artifact import required")
			return
		}
		job, err := store.CreateArtifactImport(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), body)
		s.importReply(w, http.StatusAccepted, job, err)
	})
	for _, method := range []string{"GET", "DELETE"} {
		mux.HandleFunc(method+" "+importRoot+"/{job}", func(w http.ResponseWriter, r *http.Request) {
			cancel := r.Method == http.MethodDelete
			if !s.authorizeArtifact(w, r, cancel) {
				return
			}
			if !opaqueOrgID(r.PathValue("job"), "imp_") {
				reply(w, http.StatusNotFound, nil, "import not found")
				return
			}
			job, err := store.OrgArtifactImport(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("job"), cancel)
			s.importReply(w, http.StatusOK, job, err)
		})
	}
}
func (s *Server) importReply(w http.ResponseWriter, status int, job appdir.ArtifactImport, err error) {
	if errors.Is(err, appdir.ErrImportLimit) {
		reply(w, http.StatusTooManyRequests, nil, "outstanding artifact import limit reached")
		return
	}
	if err != nil {
		s.orgReply(w, 0, nil, err)
		return
	}
	reply(w, status, job, "")
}

// RunArtifactImports runs one bounded preparation slot in this process. It must
// have the same lifetime as the serving context; no work is started by Handler.
func (s *Server) RunArtifactImports(ctx context.Context) {
	if s.artifactImporter == nil {
		return
	}
	for ctx.Err() == nil {
		worked, err := s.runArtifactImport(ctx)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("artifact import iteration failed")
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
func (s *Server) runArtifactImport(ctx context.Context) (bool, error) {
	store := s.store.(artifactImportStore)
	job, err := store.ClaimArtifactImport(ctx)
	if errors.Is(err, appdir.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Reserve no more than one file's staging requirement in this process. Operators
	// must dedicate scratch per runner or account for other processes sharing it.
	var needed int64
	for _, f := range job.Request.Manifest.Files {
		needed = max(needed, f.Size)
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(os.TempDir(), &fs); err != nil || uint64(fs.Bavail)*uint64(fs.Bsize) < uint64(needed)+(256<<20) {
		s.log.Warn("public artifact import refused: not enough scratch space", "job_id", job.ID, "org", job.Organization, "app", job.App,
			"failure_code", appartifact.ImportScratchUnavailable, "needed_bytes", needed)
		return true, store.FinishArtifactImport(ctx, job.ID, job.Lease, appartifact.PrepareReport{}, appartifact.ImportScratchUnavailable)
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-ticker.C:
				renew, stop := context.WithTimeout(work, 5*time.Second)
				err := store.RenewArtifactImport(renew, job.ID, job.Lease)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	artifactID, report, importErr := s.importPublisher.ImportPublic(work, job.Organization, job.App, job.Request.Manifest, job.Request.Sources, s.artifactImporter)
	expectedID, digestErr := job.Request.Manifest.Digest()
	failure := importFailure(artifactID, expectedID, importErr, digestErr, work.Err())
	if failure != "" {
		// Operators find this line by the job ID the customer sees; the error stays server-side.
		s.log.Warn("public artifact import failed", "job_id", job.ID, "org", job.Organization, "app", job.App,
			"failure_code", failure, "attempt", job.Attempt,
			"error", errors.Join(importErr, digestErr, work.Err()), "id_matches", artifactID == expectedID,
			"downloaded_bytes", report.DownloadedBytes)
	}
	cancel()
	<-done
	if ctx.Err() != nil {
		return true, ctx.Err()
	} // leave the durable lease for restart recovery
	finish, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return true, store.FinishArtifactImport(finish, job.ID, job.Lease, report, failure)
}

// importFailure is the job's failure code; empty only when the expected bundle was published.
func importFailure(artifactID, expectedID string, errs ...error) string {
	if failure := appartifact.ClassifyImportFailure(errors.Join(errs...)); failure != "" {
		return failure
	}
	if artifactID != expectedID {
		return appartifact.ImportFailed
	}
	return ""
}

// Maintenance never deletes shared blobs or treats job expiry as a data-deletion grant.
func (s *Server) maintainArtifactImports(ctx context.Context, cursor string) (string, error) {
	store, ok := s.store.(interface {
		PruneArtifactImportHistory(context.Context, time.Duration, int) (int, error)
	})
	if s.objects == nil {
		return cursor, nil
	}
	if ok && s.artifactImporter != nil {
		pruned, err := store.PruneArtifactImportHistory(ctx, appdir.ArtifactImportHistoryRetention, 100)
		if err != nil {
			return cursor, err
		}
		if pruned > 0 {
			s.log.Info("artifact import metadata pruned", "jobs", pruned)
		}
		if pruned == 100 {
			s.log.Warn("artifact import retention batch limit reached")
		}
	}
	report, err := s.objects.CleanRedundantUploadChunks(ctx, 24*time.Hour, cursor, 64)
	if err != nil {
		return cursor, err
	}
	if report.DeletedChunkVersions > 0 {
		s.log.Info("redundant artifact chunks removed", "bundles", report.CleanedBundles, "versions", report.DeletedChunkVersions)
	}
	s.log.Info("artifact retention page", "scanned_keys", report.ScannedKeys, "cleaned_bundles", report.CleanedBundles, "deleted_versions", report.DeletedChunkVersions, "backlog_pending", report.NextCursor != "")
	if metrics, ok := s.store.(interface {
		ArtifactStorageRetainedBytes(context.Context) (string, error)
	}); ok {
		bytes, err := metrics.ArtifactStorageRetainedBytes(ctx)
		if err != nil {
			return cursor, err
		}
		s.log.Info("artifact storage retained accounting", "retained_accounted_bytes", bytes)
	}
	return report.NextCursor, nil
}

// RunArtifactRetention is separate from preparation so storage checks cannot occupy
// the import slot. It processes one bounded page per hour, not a full-store sweep.
func (s *Server) RunArtifactRetention(ctx context.Context) {
	if s.objects == nil {
		return
	}
	cursor := ""
	for ctx.Err() == nil {
		maintenance, stop := context.WithTimeout(ctx, 2*time.Minute)
		next, err := s.maintainArtifactImports(maintenance, cursor)
		stop()
		if err == nil {
			cursor = next
		} else if ctx.Err() == nil {
			s.log.Warn("artifact retention maintenance incomplete")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}
