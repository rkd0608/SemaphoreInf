package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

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

// EnableHostedManagedBuilds opts a hosted API into disposable CPU image builds
// for existing hosted specs. Storage must be operator-owned persistent private storage
// shared by all API replicas; it must not be the serving artifact store.
func (s *Server) EnableHostedManagedBuilds(directory string) error {
	if s.hosted == nil {
		return errors.New("hosted build mode requires hosted organization authentication")
	}
	store, ok := s.orgs.(managedDeploymentStore)
	if !ok {
		return errors.New("managed deployment directory unavailable")
	}
	s.managedDeployments = store
	return s.enableBuildSourceUploads(directory)
}

func (s *Server) managedDeploymentRoutes(mux *http.ServeMux, store managedDeploymentStore) {
	const route = "/v1/orgs/{org}/apps/{app}/deploy-operations"
	if lookup, ok := store.(interface {
		ManagedDeploymentByKey(context.Context, string, string, string, string) (appdir.OrgManagedDeployment, error)
	}); ok {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			op, err := lookup.ManagedDeploymentByKey(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.URL.Query().Get("key"))
			s.managedDeploymentReply(w, http.StatusOK, op, err)
		})
	}
	if authority, ok := s.store.(interface {
		AuthorizeBuildService(context.Context, string, string) error
	}); ok {
		mux.HandleFunc("GET /v1/orgs/{org}/build-service", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if err := authority.AuthorizeBuildService(r.Context(), bearer(r), r.PathValue("org")); err != nil {
				s.orgReply(w, http.StatusOK, nil, err)
				return
			}
			if s.buildServiceInfo == nil {
				reply(w, http.StatusServiceUnavailable, nil, "automatic build service is not configured")
				return
			}
			reply(w, http.StatusOK, s.buildServiceInfo, "")
		})
	}
	if logs, ok := s.store.(interface {
		ManagedBuildLogs(context.Context, string, string, string, string, int64) ([]appdir.BuildLog, error)
	}); ok {
		mux.HandleFunc("GET "+route+"/{op}/logs", func(w http.ResponseWriter, r *http.Request) {
			after := int64(-1)
			var err error
			if v := r.URL.Query().Get("after"); v != "" {
				after, err = strconv.ParseInt(v, 10, 64)
			}
			if err != nil || after < -1 {
				s.orgReply(w, http.StatusOK, nil, appdir.ErrInvalid)
				return
			}
			result, err := logs.ManagedBuildLogs(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"), after)
			w.Header().Set("Cache-Control", "no-store")
			s.orgReply(w, http.StatusOK, result, err)
		})
	}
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
		if s.buildServiceInfo != nil && request.BuildConfigSHA256 != s.buildServiceInfo["config_sha256"] {
			reply(w, http.StatusConflict, nil, "build configuration changed; refresh the service identity before submitting")
			return
		}
		register := store.RegisterBuildSource
		if s.hosted != nil {
			authority, ok := store.(interface {
				RegisterHostedBuildSource(context.Context, string, string, string, string, appdir.BuildSourceRequest) (appdir.OrgManagedDeployment, error)
			})
			if !ok {
				reply(w, http.StatusServiceUnavailable, nil, "hosted build directory unavailable")
				return
			}
			register = authority.RegisterHostedBuildSource
		}
		var fields appspec.Spec
		if json.Unmarshal(request.Spec, &fields) != nil {
			reply(w, http.StatusBadRequest, nil, "invalid build deployment spec")
			return
		}
		if fields.Artifacts != nil {
			if s.objects == nil || s.managedPreparationRoot == "" {
				reply(w, http.StatusServiceUnavailable, nil, "managed weight preparation is not configured")
				return
			}
			if !s.authorizeArtifact(w, r, true) {
				return
			}
			if !s.managedWeightsFit(fields) {
				reply(w, http.StatusBadRequest, nil, "weights exceed the configured managed preparation byte limit")
				return
			}
			id, err := fields.Artifacts.Digest()
			if err != nil || id != request.ArtifactID {
				reply(w, http.StatusBadRequest, nil, "exact uploaded artifact ID required")
				return
			}
			if err := s.objects.VerifyCompleted(r.Context(), org, fields); err != nil {
				reply(w, http.StatusConflict, nil, "exact verified artifact bundle is unavailable")
				return
			}
		}
		op, err := register(r.Context(), bearer(r), org, app, key, request)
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
