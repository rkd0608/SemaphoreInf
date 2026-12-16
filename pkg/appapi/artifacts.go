package appapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// EnableLocalArtifactUploads serves the same private store used by the local rollout worker.
func (s *Server) EnableLocalArtifactUploads(store *appartifact.LocalStore) error {
	if s.orgs == nil || s.hosted != nil || store == nil {
		return errors.New("appapi: artifact uploads require a local organization API and a private artifact store")
	}
	s.artifacts = store
	return nil
}

func (s *Server) EnableHostedArtifactUploads(store *appartifact.ObjectStore) error {
	if s.hosted == nil || store == nil {
		return errors.New("appapi: object artifact uploads require the hosted organization API and an object store")
	}
	if _, ok := s.store.(artifactPreparationStore); !ok {
		return errors.New("appapi: object artifact uploads require a preparation job store")
	}
	q, ok := s.store.(appartifact.ObjectQuota)
	if !ok {
		return errors.New("appapi: hosted artifacts require durable physical storage quotas")
	}
	if err := store.UseQuota(q); err != nil {
		return err
	}
	s.objects = store
	return nil
}

const artifactRoot = "/v1/orgs/{org}/apps/{app}/artifacts"

func (s *Server) artifactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+artifactRoot, s.startArtifactUpload)
	mux.HandleFunc("GET "+artifactRoot+"/{artifact}", s.artifactStatus)
	if s.objects == nil {
		mux.HandleFunc("PUT "+artifactRoot+"/{artifact}/files/{index}", s.writeArtifactChunk)
	} else {
		mux.HandleFunc("POST "+artifactRoot+"/{artifact}/files/{index}/grant", s.signArtifactChunk)
	}
	mux.HandleFunc("POST "+artifactRoot+"/{artifact}/complete", s.completeArtifactUpload)
}

func (s *Server) authorizeArtifact(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	org, app := r.PathValue("org"), r.PathValue("app")
	if !opaqueOrgID(org, "org_") || org != strings.ToLower(org) || !appspec.ValidName(app) {
		reply(w, http.StatusNotFound, nil, "artifact scope not found")
		return false
	}
	if err := s.orgs.AuthorizeArtifactAccess(r.Context(), bearer(r), org, app, write); err != nil {
		s.orgReply(w, 0, nil, err)
		return false
	}
	return true
}

func (s *Server) startArtifactUpload(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeArtifact(w, r, true) {
		return
	}
	var manifest appspec.ArtifactManifest
	if !decodeOrgBody(r, &manifest) || manifest.Validate() != nil {
		reply(w, http.StatusBadRequest, nil, "valid artifact manifest required")
		return
	}
	var status appartifact.UploadStatus
	var err error
	if s.objects != nil {
		status, err = s.objects.StartUpload(r.Context(), r.PathValue("org"), r.PathValue("app"), manifest)
	} else {
		status, err = s.artifacts.StartUpload(r.Context(), r.PathValue("org"), r.PathValue("app"), manifest)
	}
	s.artifactReply(w, status, err)
}

func (s *Server) artifactStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeArtifactID(w, r, false) {
		return
	}
	var status appartifact.UploadStatus
	var err error
	if s.objects != nil {
		status, err = s.objects.UploadStatus(r.Context(), r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"))
	} else {
		status, err = s.artifacts.UploadStatus(r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"))
	}
	s.artifactReply(w, status, err)
}

func (s *Server) signArtifactChunk(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeArtifactID(w, r, true) {
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	var body struct {
		Offset   int64  `json:"offset"`
		Checksum string `json:"checksum_sha256"`
	}
	if err != nil || index < 0 || !decodeOrgBody(r, &body) || body.Checksum == "" {
		reply(w, http.StatusBadRequest, nil, "valid file index, offset and checksum required")
		return
	}
	grant, err := s.objects.SignUploadChunk(r.Context(), r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"), index, body.Offset, body.Checksum)
	if err != nil {
		s.artifactReply(w, appartifact.UploadStatus{}, err)
		return
	}
	reply(w, http.StatusOK, grant, "")
}

func (s *Server) writeArtifactChunk(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeArtifactID(w, r, true) {
		return
	}
	index, indexErr := strconv.Atoi(r.PathValue("index"))
	offset, offsetErr := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if indexErr != nil || index < 0 || offsetErr != nil || offset < 0 {
		reply(w, http.StatusBadRequest, nil, "valid file index and Upload-Offset required")
		return
	}
	if r.ContentLength < 0 || r.ContentLength > appartifact.ChunkBytes {
		reply(w, http.StatusRequestEntityTooLarge, nil, "chunk requires a known length of at most 1 MiB")
		return
	}
	// Bound a stalled upload before accepting any bytes into the store.
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(time.Now().Add(time.Minute)) == nil {
		defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	}
	chunk, err := io.ReadAll(r.Body)
	if err != nil || int64(len(chunk)) != r.ContentLength {
		reply(w, http.StatusBadRequest, nil, "incomplete artifact chunk")
		return
	}
	if err := s.artifacts.WriteChunk(r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"), index, offset, chunk); err != nil {
		s.artifactReply(w, appartifact.UploadStatus{}, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) completeArtifactUpload(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeArtifactID(w, r, true) {
		return
	}
	var status appartifact.UploadStatus
	var err error
	if s.objects != nil {
		status, err = s.objects.CompleteUpload(r.Context(), r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"))
	} else {
		status, err = s.artifacts.CompleteUpload(r.Context(), r.PathValue("org"), r.PathValue("app"), r.PathValue("artifact"))
	}
	s.artifactReply(w, status, err)
}

func (s *Server) authorizeArtifactID(w http.ResponseWriter, r *http.Request, write bool) bool {
	if id := r.PathValue("artifact"); !opaqueOrgID(id, "") || id != strings.ToLower(id) {
		reply(w, http.StatusNotFound, nil, "artifact not found")
		return false
	}
	return s.authorizeArtifact(w, r, write)
}

func (s *Server) artifactReply(w http.ResponseWriter, status appartifact.UploadStatus, err error) {
	switch {
	case err == nil:
		reply(w, http.StatusOK, status, "")
	case errors.Is(err, appartifact.ErrUploadNotFound):
		reply(w, http.StatusNotFound, nil, err.Error())
	case errors.Is(err, appartifact.ErrStorageQuota):
		reply(w, http.StatusTooManyRequests, nil, appartifact.ErrStorageQuota.Error())
	case errors.Is(err, appartifact.ErrStorageInventory):
		reply(w, http.StatusServiceUnavailable, nil, appartifact.ErrStorageInventory.Error())
	case errors.Is(err, appartifact.ErrUploadConflict):
		reply(w, http.StatusConflict, nil, appartifact.ErrUploadConflict.Error())
	case errors.Is(err, appartifact.ErrUploadBusy):
		reply(w, http.StatusConflict, nil, appartifact.ErrUploadBusy.Error())
	case errors.Is(err, appartifact.ErrUploadIntegrity):
		reply(w, http.StatusConflict, nil, appartifact.ErrUploadIntegrity.Error())
	case errors.Is(err, appartifact.ErrObjectUploadIntegrity):
		reply(w, http.StatusConflict, nil, appartifact.ErrObjectUploadIntegrity.Error())
	default:
		s.fail(w, err)
	}
}
