package appapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type buildTransferStore interface {
	CreateBuildTransfer(context.Context, appdir.BuildPublicationRequest) (appdir.BuildTransfer, error)
	ReadBuildTransferSource(context.Context, string, string) (appdir.BuildTransfer, appdir.BuildJob, error)
	ClaimBuildTransferOutput(context.Context, string, string, string, int64) (appdir.BuildTransfer, error)
	CompleteBuildTransferOutput(context.Context, string, string, bool) error
	BuildTransferOutput(context.Context, string, string) (appdir.BuildTransfer, error)
	CleanupBuildTransfers(context.Context, func(string) error) error
}

func (s *Server) EnableLocalBuildTransfers() error {
	store, ok := s.store.(buildTransferStore)
	if !ok || s.buildExecutor == nil {
		return errors.New("build transfers require the local executor and directory")
	}
	if _, ok := s.store.(buildPublicationStore); !ok || s.registry == nil {
		return errors.New("build transfers require the trusted registry publisher")
	}
	s.buildTransfers = store
	return nil
}

// BuildTransferHandler is the attempt data plane. A caller must bind it to the
// build network separately from the main API. It has no operator or org routes.
func (s *Server) BuildTransferHandler() http.Handler {
	mux := http.NewServeMux()
	if s.buildTransfers == nil {
		return mux
	}
	const route = "/v1/build-transfers/{transfer}/"
	mux.HandleFunc("GET "+route+"manifest", func(w http.ResponseWriter, r *http.Request) {
		s.serveBuildTransferSource(w, r, true)
	})
	mux.HandleFunc("GET "+route+"source", func(w http.ResponseWriter, r *http.Request) {
		s.serveBuildTransferSource(w, r, false)
	})
	mux.HandleFunc("PUT "+route+"output", s.receiveBuildTransferOutput)
	return mux
}

func (s *Server) buildTransferOperatorRoutes(mux *http.ServeMux, route string, authorize func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("POST "+route+"transfers", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		var body struct {
			Attempt string `json:"attempt_id"`
			Fence   int64  `json:"fence"`
			Lease   string `json:"lease"`
		}
		if !decodeOrgBody(r, &body) {
			reply(w, http.StatusBadRequest, nil, "build attempt and lease required")
			return
		}
		transfer, err := s.buildTransfers.CreateBuildTransfer(r.Context(), appdir.BuildPublicationRequest{
			JobID: r.PathValue("job"), AttemptID: body.Attempt, Fence: body.Fence, Lease: body.Lease,
		})
		status := http.StatusOK
		if transfer.SourceToken != "" {
			status = http.StatusCreated
		}
		s.orgReply(w, status, transfer, err)
	})
	mux.HandleFunc("POST "+route+"transfers/{transfer}/publish", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		var body struct {
			Lease string `json:"lease"`
		}
		if !decodeOrgBody(r, &body) || len(body.Lease) != 68 || !opaqueOrgID(r.PathValue("transfer"), "btx_") {
			reply(w, http.StatusBadRequest, nil, "build transfer and lease required")
			return
		}
		transfer, err := s.buildTransfers.BuildTransferOutput(r.Context(), r.PathValue("job"), r.PathValue("transfer"))
		if err != nil {
			s.orgReply(w, http.StatusOK, nil, err)
			return
		}
		request := appdir.BuildPublicationRequest{JobID: transfer.JobID, AttemptID: transfer.AttemptID, Lease: body.Lease,
			Fence: transfer.Fence, ArchiveSHA256: transfer.ArchiveSHA256, ArchiveBytes: transfer.ArchiveBytes}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		s.publishBuildArchive(ctx, w, s.store.(buildPublicationStore), request, func() (io.ReadCloser, error) {
			return os.Open(s.buildTransferPath(transfer.ID))
		})
	})
}

func (s *Server) serveBuildTransferSource(w http.ResponseWriter, r *http.Request, manifest bool) {
	w.Header().Set("Cache-Control", "no-store")
	transfer, job, err := s.buildTransfers.ReadBuildTransferSource(r.Context(), r.PathValue("transfer"), bearer(r))
	if err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	w.Header().Set("X-Source-SHA256", job.SourceSHA256)
	if manifest {
		reply(w, http.StatusOK, job.Manifest, "")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), transfer.ExpiresAt)
	defer cancel()
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(transfer.ExpiresAt); err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	w.Header().Set("Content-Type", "application/x-tar")
	// Publish the archive digest only after the full exact tree streamed.
	w.Header().Set("Trailer", "X-Archive-SHA256")
	hash, err := buildsource.PackRetained(ctx, w, filepath.Join(s.sourceRoot, job.UploadID), job.Manifest)
	if err != nil {
		s.log.Warn("build source transfer interrupted", "id", transfer.ID)
		return
	}
	w.Header().Set("X-Archive-SHA256", hash)
}

func (s *Server) receiveBuildTransferOutput(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := bearer(r)
	transfer, err := s.buildTransfers.ClaimBuildTransferOutput(r.Context(), r.PathValue("transfer"), token,
		r.Header.Get("X-Archive-SHA256"), r.ContentLength)
	if err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(transfer.ExpiresAt); err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	path := s.buildTransferPath(transfer.ID)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		s.fail(w, err)
		return
	}
	hash := sha256.New()
	length, copyErr := io.Copy(io.MultiWriter(file, hash), http.MaxBytesReader(w, r.Body, transfer.ArchiveBytes))
	closeErr := file.Close()
	stored := copyErr == nil && closeErr == nil && length == transfer.ArchiveBytes &&
		fmt.Sprintf("sha256:%x", hash.Sum(nil)) == transfer.ArchiveSHA256
	if !stored {
		_ = os.Remove(path)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	err = s.buildTransfers.CompleteBuildTransferOutput(ctx, transfer.ID, token, stored)
	if err != nil {
		if errors.Is(err, appdir.ErrStateConflict) || errors.Is(err, appdir.ErrUnauthorized) ||
			errors.Is(err, appdir.ErrNotFound) || errors.Is(err, appdir.ErrForbidden) {
			_ = os.Remove(path)
		}
		// A storage error during commit can be ambiguous. The sweeper owns
		// eventual deletion, and only committed receipts reach the publisher.
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	if !stored {
		reply(w, http.StatusUnprocessableEntity, nil, "build export failed length or digest verification")
		return
	}
	transfer.State = "stored"
	s.orgReply(w, http.StatusCreated, transfer, nil)
}

func (s *Server) buildTransferPath(id string) string {
	return filepath.Join(s.sourceRoot, id+".output")
}

func (s *Server) cleanupBuildTransfers(ctx context.Context) {
	if s.buildTransfers == nil {
		return
	}
	err := s.buildTransfers.CleanupBuildTransfers(ctx, func(id string) error {
		if !opaqueOrgID(id, "btx_") {
			return errors.New("invalid build transfer cleanup identity")
		}
		err := os.Remove(s.buildTransferPath(id))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("build transfer cleanup pending", "error", err)
	}
}
