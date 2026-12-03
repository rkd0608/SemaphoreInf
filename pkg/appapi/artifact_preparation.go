package appapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type artifactPreparationStore interface {
	EnrollArtifactPreparation(context.Context, string, string, string) (appdir.ArtifactPreparationJob, error)
	EnsureArtifactPreparation(context.Context, string, string, string) (appdir.ArtifactPreparationJob, error)
	ArtifactPreparationInput(context.Context, string, string) (appdir.ArtifactPreparationJob, json.RawMessage, error)
	MarkArtifactPreparationGrantsIssued(context.Context, string, string) error
	CompleteArtifactPreparation(context.Context, string, string, appdir.ArtifactPreparationResult) error
}

type ArtifactPreparationInput struct {
	Job    appdir.ArtifactPreparationJob `json:"job"`
	Spec   json.RawMessage               `json:"spec"`
	Grants []appartifact.ObjectGrant     `json:"grants"`
}

func (s *Server) artifactPreparationRoutes(mux *http.ServeMux, store artifactPreparationStore) {
	const route = "/v1/artifact-preparation/jobs"
	mux.HandleFunc("POST "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		var body struct {
			Organization string `json:"organization"`
			App          string `json:"app"`
			Revision     string `json:"revision"`
			Reuse        bool   `json:"reuse_prepared,omitempty"`
		}
		if !decodeOrgBody(r, &body) || !opaqueOrgID(body.Organization, "org_") ||
			!appspec.ValidName(body.App) || !opaqueOrgID(body.Revision, "rev_") {
			reply(w, http.StatusBadRequest, nil, "valid organization, app and revision required")
			return
		}
		enroll := store.EnrollArtifactPreparation
		if body.Reuse {
			enroll = store.EnsureArtifactPreparation
		}
		job, err := enroll(r.Context(), body.Organization, body.App, body.Revision)
		status := http.StatusCreated
		if job.PreparedAt != nil {
			status = http.StatusOK
		}
		s.preparationReply(w, status, job, err)
	})
	mux.HandleFunc("POST "+route+"/{job}/input", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, id, token := r.Context(), r.PathValue("job"), bearer(r)
		job, raw, err := store.ArtifactPreparationInput(ctx, id, token)
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		spec, err := appspec.Parse(raw)
		if err != nil || spec.Artifacts == nil {
			s.preparationReply(w, 0, nil, appdir.ErrArtifactUnprepared)
			return
		}
		grants, err := s.objects.DownloadGrantsUntil(ctx, job.Organization, job.App, *spec.Artifacts, job.ExpiresAt)
		if err == nil {
			err = store.MarkArtifactPreparationGrantsIssued(ctx, id, token)
		}
		s.preparationReply(w, http.StatusOK, ArtifactPreparationInput{Job: job, Spec: raw, Grants: grants}, err)
	})
	mux.HandleFunc("POST "+route+"/{job}/complete", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var result appdir.ArtifactPreparationResult
		if !decodeOrgBody(r, &result) {
			reply(w, http.StatusBadRequest, nil, "valid preparation result required")
			return
		}
		err := store.CompleteArtifactPreparation(r.Context(), r.PathValue("job"), bearer(r), result)
		s.preparationReply(w, http.StatusOK, nil, err)
	})
}

func (s *Server) preparationReply(w http.ResponseWriter, status int, data any, err error) {
	switch {
	case err == nil:
		reply(w, status, data, "")
	case errors.Is(err, appdir.ErrUnauthorized):
		reply(w, http.StatusUnauthorized, nil, "valid preparation job credential required")
	case errors.Is(err, appdir.ErrNotFound), errors.Is(err, appartifact.ErrUploadNotFound):
		reply(w, http.StatusNotFound, nil, "revision or artifact unavailable")
	case errors.Is(err, appdir.ErrStateConflict), errors.Is(err, appdir.ErrArtifactUnprepared),
		errors.Is(err, appdir.ErrRevisionSecretsUnavailable):
		reply(w, http.StatusConflict, nil, "artifact preparation state conflict")
	default:
		s.fail(w, err)
	}
}
