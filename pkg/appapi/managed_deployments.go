package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type managedDeploymentStore interface {
	RegisterBuildSource(context.Context, string, string, string, string, appdir.BuildSourceRequest) (appdir.OrgManagedDeployment, error)
	SubmitManagedDeployment(context.Context, string, string, string, string, json.RawMessage, []string, *appspec.ImageProof) (appdir.OrgManagedDeployment, error)
	ManagedDeployment(context.Context, string, string, string, string) (appdir.OrgManagedDeployment, error)
	CancelManagedDeployment(context.Context, string, string, string, string) (appdir.OrgManagedDeployment, error)
	ReconcileManagedDeployments(context.Context) error
}

// EnableLocalManagedDeployments enables the supplied-image slice on the loopback API.
func (s *Server) EnableLocalManagedDeployments() error {
	store, ok := s.orgs.(managedDeploymentStore)
	if !ok || s.hosted != nil {
		return errors.New("appapi: managed deployment requires the local organization directory")
	}
	s.managedDeployments = store
	return nil
}

func (s *Server) managedDeploymentRoutes(mux *http.ServeMux, store managedDeploymentStore) {
	const route = "/v1/orgs/{org}/apps/{app}/deploy-operations"
	if s.sourceUploads != nil {
		mux.HandleFunc("POST "+route+"/{op}/source-upload", func(w http.ResponseWriter, r *http.Request) {
			var request appdir.BuildSourceUploadRequest
			if !decodeOrgBody(r, &request) {
				reply(w, http.StatusBadRequest, nil, "valid archive digest and byte count required")
				return
			}
			upload, err := s.sourceUploads.BeginBuildSourceUpload(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"), request)
			if err == nil {
				w.Header().Set("Location", "/v1/build-source-uploads/"+upload.ID)
			}
			s.orgReply(w, http.StatusOK, upload, err)
		})
	}
	mux.HandleFunc("POST "+route+"/source", func(w http.ResponseWriter, r *http.Request) {
		key := deploymentRequestKey(w, r)
		if key == "" {
			return
		}
		var request appdir.BuildSourceRequest
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		if !decodeOrgBody(r, &request) {
			reply(w, http.StatusBadRequest, nil, "valid bounded source registration required")
			return
		}
		org, app := r.PathValue("org"), r.PathValue("app")
		op, err := store.RegisterBuildSource(r.Context(), bearer(r), org, app, key, request)
		if err == nil {
			w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/deploy-operations/"+op.ID)
		}
		s.managedDeploymentReply(w, http.StatusAccepted, op, err)
	})
	mux.HandleFunc("POST "+route, func(w http.ResponseWriter, r *http.Request) {
		key := deploymentRequestKey(w, r)
		if key == "" {
			return
		}
		body, _, ok := s.parseOrgDeployment(w, r)
		if !ok {
			return
		}
		org, app := r.PathValue("org"), r.PathValue("app")
		op, err := store.SubmitManagedDeployment(r.Context(), bearer(r), org, app, key, body.Spec, body.Refs, body.ImageProof)
		if err == nil || errors.Is(err, appdir.ErrManagedDeployInProgress) {
			w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/deploy-operations/"+op.ID)
		}
		s.managedDeploymentReply(w, http.StatusAccepted, op, err)
	})
	mux.HandleFunc("GET "+route+"/{op}", func(w http.ResponseWriter, r *http.Request) {
		op, err := store.ManagedDeployment(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"))
		s.managedDeploymentReply(w, http.StatusOK, op, err)
	})
	mux.HandleFunc("POST "+route+"/{op}/cancel", func(w http.ResponseWriter, r *http.Request) {
		op, err := store.CancelManagedDeployment(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"))
		s.managedDeploymentReply(w, http.StatusOK, op, err)
	})
}

func (s *Server) managedDeploymentReply(w http.ResponseWriter, status int, op appdir.OrgManagedDeployment, err error) {
	switch {
	case errors.Is(err, appdir.ErrBuildSourceQuota):
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusTooManyRequests, nil, err.Error())
	case errors.Is(err, appdir.ErrManagedDeployInProgress), errors.Is(err, appdir.ErrManagedDeployCommitted):
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusConflict, op, err.Error())
	case errors.Is(err, appdir.ErrManagedDeployKeyConflict):
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusConflict, nil, err.Error())
	default:
		s.orgReply(w, status, op, err)
	}
}
