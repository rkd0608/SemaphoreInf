package appapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/buildexport"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type buildPublicationStore interface {
	CheckBuildPublication(context.Context, appdir.BuildPublicationRequest) (appdir.BuildPublication, error)
	BeginBuildPublication(context.Context, appdir.BuildPublicationRequest, *buildexport.Verified, appregistry.Layout) (appdir.BuildPublication, appdir.RegistryAccess, error)
	RecordBuildPublication(context.Context, appdir.BuildPublicationRequest) (appdir.BuildPublication, error)
	FailConflictingBuildPublication(context.Context, appdir.BuildPublicationRequest) error
	HandoffBuildPublication(context.Context, appdir.BuildPublicationRequest) (appdir.BuildPublication, error)
	RecordRegistryPushExpiry(context.Context, string, string, string, time.Time) error
}

func (s *Server) publishBuildExport(w http.ResponseWriter, r *http.Request, store buildPublicationStore) {
	fence, err := strconv.ParseInt(r.Header.Get("X-Build-Fence"), 10, 64)
	if err != nil || fence <= 0 || r.ContentLength <= 0 || r.ContentLength > buildexport.MaxArchiveBytes {
		reply(w, http.StatusBadRequest, nil, "build fence and bounded Content-Length required")
		return
	}
	request := appdir.BuildPublicationRequest{
		JobID: r.PathValue("job"), AttemptID: r.Header.Get("X-Build-Attempt"), Lease: r.Header.Get("X-Build-Lease"),
		Fence: fence, ArchiveBytes: r.ContentLength, ArchiveSHA256: r.Header.Get("X-Archive-SHA256"),
	}
	deadline := time.Now().Add(30 * time.Minute)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	s.publishBuildArchive(ctx, w, store, request, func() (io.ReadCloser, error) {
		return http.MaxBytesReader(w, r.Body, request.ArchiveBytes), nil
	})
}

func (s *Server) publishBuildArchive(ctx context.Context, w http.ResponseWriter, store buildPublicationStore,
	request appdir.BuildPublicationRequest, open func() (io.ReadCloser, error)) {
	pub, err := store.CheckBuildPublication(ctx, request)
	if err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	if pub.PublishedAt == nil {
		// The registry and scratch roots are trusted configuration. The VM
		// never receives this route's operator or registry credential.
		if status, message := s.checkRegistryStorage(ctx, pub.Org); status != 0 {
			reply(w, status, nil, message)
			return
		}
		input, err := open()
		if err != nil {
			s.fail(w, err)
			return
		}
		defer func() { _ = input.Close() }()
		verified, err := buildexport.Verify(ctx, input, s.sourceRoot, request.ArchiveSHA256)
		if err != nil || verified.Receipt().ArchiveBytes != request.ArchiveBytes {
			if verified != nil {
				_ = verified.Close()
			}
			reply(w, http.StatusUnprocessableEntity, nil, "OCI export failed verification")
			return
		}
		defer func() {
			if err := verified.Close(); err != nil {
				s.log.Warn("removing verified build export failed", "job", request.JobID)
			}
		}()
		pub, err = s.publishVerifiedBuild(ctx, store, request, verified)
		if err != nil {
			switch {
			case errors.Is(err, buildexport.ErrTagConflict):
				if err := store.FailConflictingBuildPublication(ctx, request); err != nil {
					s.orgReply(w, http.StatusOK, nil, err)
					return
				}
				reply(w, http.StatusConflict, nil, "registry publication tag differs from verified export")
			case errors.Is(err, errBuildPublicationUnknown):
				reply(w, http.StatusAccepted, pub, "registry publication requires exact-tag reconciliation")
			default:
				s.orgReply(w, http.StatusOK, nil, err)
			}
			return
		}
	}
	pub, err = store.HandoffBuildPublication(ctx, request)
	s.orgReply(w, http.StatusOK, pub, err)
}

var errBuildPublicationUnknown = errors.New("registry publication outcome unknown")

func (s *Server) publishVerifiedBuild(ctx context.Context, store buildPublicationStore, request appdir.BuildPublicationRequest, verified *buildexport.Verified) (appdir.BuildPublication, error) {
	pub, access, err := store.BeginBuildPublication(ctx, request, verified, *s.registryLayout)
	if err != nil || pub.PublishedAt != nil {
		return pub, err
	}
	credential, err := s.registry.Issue(ctx, pub.Org, pub.App)
	if err != nil || !credential.ExpiresAt.After(time.Now()) {
		return pub, errBuildPublicationUnknown
	}
	if err := store.RecordRegistryPushExpiry(ctx, pub.Org, pub.App, access.ID, credential.ExpiresAt); err != nil {
		return pub, err
	}
	if credential.ExpiresAt.After(access.ExpiresAt) {
		return pub, errBuildPublicationUnknown
	}
	registry, err := buildexport.OpenRegistry(pub.Tag, credential)
	if err != nil {
		return pub, errBuildPublicationUnknown
	}
	found, err := registry.Inspect(ctx, pub.Receipt)
	if err == nil && !found {
		// Revalidate the lease, reservation and actor after issuance and readback.
		current, err := store.CheckBuildPublication(ctx, request)
		if err != nil || current.PublishedAt != nil {
			return current, err
		}
		// Even a failed response can mean the registry committed. Read back the
		// exact tag before deciding whether this attempt can proceed.
		_ = registry.Write(ctx, verified)
		found, err = registry.Inspect(ctx, pub.Receipt)
	}
	if errors.Is(err, buildexport.ErrTagConflict) {
		return pub, err
	}
	if err != nil || !found {
		return pub, errBuildPublicationUnknown
	}
	return store.RecordBuildPublication(ctx, request)
}
