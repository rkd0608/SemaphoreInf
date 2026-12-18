package appapi

import (
	"context"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Operator routes of the open-model intake (Plan 39 R6, migrations 0116-0117): the Hugging
// Face watcher reads and records release observations, keeps its cursors, and proposes
// licence classes; an operator confirms or rejects proposals. Same admin token and audit as
// the rest of /v1/operator/catalog.

// catalogIntakeStore is the directory's intake side of the catalog.
type catalogIntakeStore interface {
	FindCatalogRelease(ctx context.Context, q appdir.CatalogReleaseLookup) (appdir.CatalogReleaseMatch, error)
	RecordCatalogIntake(ctx context.Context, actor, releaseID string, o appdir.CatalogIntakeObservation) (appdir.CatalogReleaseIntake, error)
	CatalogIntakeCursor(ctx context.Context, watcher, filter string) (time.Time, bool, error)
	SetCatalogIntakeCursor(ctx context.Context, actor, watcher, filter string, at time.Time) error
	ProposeCatalogLicence(ctx context.Context, actor, releaseID string, in appdir.CatalogLicenceProposalInput) (appdir.CatalogLicenceProposal, bool, error)
	CatalogLicenceProposals(ctx context.Context, releaseID string) ([]appdir.CatalogLicenceProposal, error)
	DecideCatalogLicenceProposal(ctx context.Context, actor, id string, d appdir.CatalogLicenceDecision) (appdir.CatalogLicenceProposal, error)
}

// maxIntakeBody bounds intake request bodies (evidence is at most 64 KiB in the schema).
const maxIntakeBody = 256 << 10

func (s *Server) catalogIntakeRoutes(mux *http.ServeMux, op func(func(http.ResponseWriter, *http.Request, catalogStore)) http.Handler) {
	in := func(h func(http.ResponseWriter, *http.Request, catalogIntakeStore)) http.Handler {
		return op(func(w http.ResponseWriter, r *http.Request, c catalogStore) {
			store, ok := c.(catalogIntakeStore)
			if !ok {
				w.Header().Set("Cache-Control", "no-store")
				reply(w, http.StatusServiceUnavailable, nil, "the catalog intake needs migrations 0116-0117")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxIntakeBody)
			h(w, r, store)
		})
	}
	mux.Handle("GET /v1/operator/catalog/releases", in(s.findCatalogRelease))
	mux.Handle("PUT /v1/operator/catalog/releases/{id}/intake", in(s.recordCatalogIntake))
	mux.Handle("GET /v1/operator/catalog/intake/cursors/{watcher}/{filter}", in(s.getCatalogIntakeCursor))
	mux.Handle("PUT /v1/operator/catalog/intake/cursors/{watcher}/{filter}", in(s.putCatalogIntakeCursor))
	mux.Handle("POST /v1/operator/catalog/releases/{id}/licence-proposals", in(s.proposeCatalogLicence))
	mux.Handle("GET /v1/operator/catalog/releases/{id}/licence-proposals", in(s.listCatalogLicenceProposals))
	mux.Handle("POST /v1/operator/catalog/licence-proposals/{id}/decision", in(s.decideCatalogLicenceProposal))
}

func (s *Server) findCatalogRelease(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	q := r.URL.Query()
	out, err := c.FindCatalogRelease(r.Context(), appdir.CatalogReleaseLookup{
		Source: q.Get("source"), Repo: q.Get("repo"), Revision: q.Get("revision"), WeightsDigest: q.Get("weights_digest")})
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) recordCatalogIntake(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	var body appdir.CatalogIntakeObservation
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be an intake observation")
		return
	}
	out, err := c.RecordCatalogIntake(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) getCatalogIntakeCursor(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	at, ok, err := c.CatalogIntakeCursor(r.Context(), r.PathValue("watcher"), r.PathValue("filter"))
	if err == nil && !ok {
		err = appdir.ErrNotFound
	}
	s.catalogReply(w, http.StatusOK, map[string]any{"high_water": at}, err)
}

func (s *Server) putCatalogIntakeCursor(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	var body struct {
		HighWater time.Time `json:"high_water"`
	}
	if !decodeOrgBody(r, &body) || body.HighWater.IsZero() {
		s.catalogBadRequest(w, `body must be {"high_water": RFC 3339}`)
		return
	}
	err := c.SetCatalogIntakeCursor(r.Context(), catalogActor, r.PathValue("watcher"), r.PathValue("filter"), body.HighWater)
	s.catalogReply(w, http.StatusOK, map[string]any{"high_water": body.HighWater}, err)
}

func (s *Server) proposeCatalogLicence(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	var body appdir.CatalogLicenceProposalInput
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be a licence proposal {proposed_class, family, families, reasons, conflicts, evidence, evidence_sha256, collected_at, proposed_by}")
		return
	}
	out, created, err := c.ProposeCatalogLicence(r.Context(), catalogActor, r.PathValue("id"), body)
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	s.catalogReply(w, code, out, err)
}

func (s *Server) listCatalogLicenceProposals(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	out, err := c.CatalogLicenceProposals(r.Context(), r.PathValue("id"))
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) decideCatalogLicenceProposal(w http.ResponseWriter, r *http.Request, c catalogIntakeStore) {
	var body appdir.CatalogLicenceDecision
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, `body must be {"confirm": bool, "class": optional override, "reviewer": name, "reason": text}`)
		return
	}
	out, err := c.DecideCatalogLicenceProposal(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusOK, out, err)
}
