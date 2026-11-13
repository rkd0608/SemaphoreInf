package appapi

import (
	"net/http"
	"net/url"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func (s *Server) deploymentRoutes(mux *http.ServeMux) {
	const app = "/v1/orgs/{org}/apps/{app}"
	mux.HandleFunc("POST "+app+"/deployments", s.stageOrgDeployment)
	mux.HandleFunc("POST "+app+"/revisions/{revision}/rollback", s.stageOrgRollback)
	mux.HandleFunc("GET "+app+"/deployments", func(w http.ResponseWriter, r *http.Request) {
		ops, err := s.orgs.OrgDeployments(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		s.orgReply(w, http.StatusOK, ops, err)
	})
	mux.HandleFunc("GET "+app+"/deployments/{op}", func(w http.ResponseWriter, r *http.Request) {
		op, err := s.orgs.OrgDeployment(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"))
		s.orgReply(w, http.StatusOK, op, err)
	})
	mux.HandleFunc("POST "+app+"/deployments/{op}/cancel", func(w http.ResponseWriter, r *http.Request) {
		op, err := s.orgs.CancelOrgDeployment(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"))
		s.orgReply(w, http.StatusOK, op, err)
	})
	mux.HandleFunc("POST "+app+"/deployments/{op}/promote", func(w http.ResponseWriter, r *http.Request) {
		op, err := s.orgs.PromoteOrgDeployment(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("op"))
		s.orgReply(w, http.StatusOK, op, err)
	})
	mux.HandleFunc("GET "+app+"/revisions/{revision}", func(w http.ResponseWriter, r *http.Request) {
		revision, err := s.orgs.OrgRevision(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("revision"))
		s.orgReply(w, http.StatusOK, revision, err)
	})
	mux.HandleFunc("GET "+app+"/revisions/{revision}/startup-log", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		log, err := s.orgs.OrgRevisionStartupLog(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), r.PathValue("revision"))
		s.orgReply(w, http.StatusOK, log, err)
	})
}

func deploymentRequestKey(w http.ResponseWriter, r *http.Request) string {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !validOrgLabel(keys[0]) {
		reply(w, http.StatusBadRequest, nil, "one Idempotency-Key header of up to 80 bytes is required")
		return ""
	}
	return keys[0]
}

func (s *Server) stageOrgDeployment(w http.ResponseWriter, r *http.Request) {
	key := deploymentRequestKey(w, r)
	if key == "" {
		return
	}
	body, digest, ok := s.parseOrgDeployment(w, r)
	if !ok {
		return
	}
	org, app := r.PathValue("org"), r.PathValue("app")
	op, err := s.orgs.StageOrgDeploymentWithImageProof(r.Context(), bearer(r), org, app, key, body.Spec, digest, body.Refs, body.ImageProof)
	s.stagedDeploymentReply(w, org, app, op, err)
}

func (s *Server) stageOrgRollback(w http.ResponseWriter, r *http.Request) {
	key := deploymentRequestKey(w, r)
	if key == "" {
		return
	}
	org, app, source := r.PathValue("org"), r.PathValue("app"), r.PathValue("revision")
	if !opaqueOrgID(source, "rev_") {
		s.orgReply(w, http.StatusNotFound, nil, appdir.ErrNotFound)
		return
	}
	op, err := s.orgs.StageOrgRollback(r.Context(), bearer(r), org, app, key, source)
	s.stagedDeploymentReply(w, org, app, op, err)
}

func (s *Server) stagedDeploymentReply(w http.ResponseWriter, org, app string, op appdir.OrgDeployment, err error) {
	if err == nil {
		w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/deployments/"+op.ID)
	}
	s.orgReply(w, http.StatusAccepted, op, err)
}
