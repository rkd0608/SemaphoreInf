package appapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type buildSourceUploadStore interface {
	BeginBuildSourceUpload(context.Context, string, string, string, string, appdir.BuildSourceUploadRequest) (appdir.BuildSourceUpload, error)
	ClaimBuildSourceUpload(context.Context, string, string) (appdir.BuildSourceUpload, error)
	CompleteBuildSourceUpload(context.Context, string, string, bool) error
	CleanupBuildSourceUploads(context.Context, func(string) error) error
}

// EnableLocalBuildSourceUploads requires private persistent scratch separate from weights.
func (s *Server) EnableLocalBuildSourceUploads(directory string) error {
	if s.hosted != nil {
		return errors.New("use the explicit hosted build configuration")
	}
	return s.enableBuildSourceUploads(directory)
}

func (s *Server) enableBuildSourceUploads(directory string) error {
	store, ok := s.orgs.(buildSourceUploadStore)
	if !ok || s.managedDeployments == nil {
		return errors.New("source uploads require the local managed deployment API")
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("source uploads require an existing private directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	s.sourceUploads, s.sourceRoot = store, root
	return nil
}

func (s *Server) sourceUploadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/build-source-uploads/{upload}", s.uploadBuildSource)
}

type sourceByteCounter struct {
	io.Reader
	count int64
}

func (c *sourceByteCounter) Read(data []byte) (int, error) {
	n, err := c.Reader.Read(data)
	c.count += int64(n)
	return n, err
}

func (s *Server) uploadBuildSource(w http.ResponseWriter, r *http.Request) {
	id, token := r.PathValue("upload"), bearer(r)
	upload, err := s.sourceUploads.ClaimBuildSourceUpload(r.Context(), id, token)
	if err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), upload.ExpiresAt)
	defer cancel()
	// The bound covers blocked socket reads as well as extraction work.
	_ = http.NewResponseController(w).SetReadDeadline(upload.ExpiresAt)
	stage := filepath.Join(s.sourceRoot, upload.ID+".work")
	if err := os.Mkdir(stage, 0o700); err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if r.ContentLength >= 0 && r.ContentLength != upload.ArchiveBytes {
		s.failSourceUpload(w, r, upload.ID, token)
		return
	}
	counter := &sourceByteCounter{Reader: http.MaxBytesReader(w, r.Body, upload.ArchiveBytes+1)}
	extracted, err := buildsource.Extract(ctx, stage, upload.Manifest, counter, upload.ArchiveSHA256)
	if err != nil || counter.count != upload.ArchiveBytes {
		s.failSourceUpload(w, r, upload.ID, token)
		return
	}
	final := filepath.Join(s.sourceRoot, upload.ID)
	if err := os.Rename(extracted, final); err != nil {
		s.fail(w, err)
		return
	}
	err = s.sourceUploads.CompleteBuildSourceUpload(ctx, upload.ID, token, true)
	if err != nil {
		if errors.Is(err, appdir.ErrOrgConflict) || errors.Is(err, appdir.ErrUnauthorized) {
			_ = os.RemoveAll(final)
		}
		// On an ambiguous DB error retain the verified directory for readback/cleanup.
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	upload.State, upload.Token = "verified", ""
	s.orgReply(w, http.StatusOK, upload, nil)
}

func (s *Server) failSourceUpload(w http.ResponseWriter, r *http.Request, id, token string) {
	// Best effort after transport cancellation. Expiry cleanup owns an abandoned attempt.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	if err := s.sourceUploads.CompleteBuildSourceUpload(ctx, id, token, false); err != nil {
		s.log.Warn("source upload rejection settlement pending", "upload", id)
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusBadRequest, nil, "source archive failed size, manifest or digest verification")
}

func (s *Server) cleanupBuildSourceUploads(ctx context.Context) {
	if s.sourceUploads == nil {
		return
	}
	err := s.sourceUploads.CleanupBuildSourceUploads(ctx, func(id string) error {
		if !opaqueOrgID(id, "bsu_") {
			return errors.New("invalid source cleanup identity")
		}
		return errors.Join(os.RemoveAll(filepath.Join(s.sourceRoot, id)), os.RemoveAll(filepath.Join(s.sourceRoot, id+".work")))
	})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("source upload cleanup pending", "error", err)
	}
}
