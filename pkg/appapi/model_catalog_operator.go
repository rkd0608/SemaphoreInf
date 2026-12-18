package appapi

import (
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Operator handlers of the model catalog (ADR-152 §8). Each runs behind the admin token and
// is audited in catalog_audit by the store.

const catalogActor = appdir.CatalogOperator

// catalogModelID is the {owner}/{name} of an operator route, or "" when invalid.
func catalogModelID(r *http.Request) string {
	id := r.PathValue("owner") + "/" + r.PathValue("name")
	if !modelapi.ValidModelID(id) {
		return ""
	}
	return id
}

func (s *Server) catalogBadRequest(w http.ResponseWriter, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusBadRequest, nil, msg)
}

func (s *Server) putCatalogOrg(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body struct {
		Org string `json:"org"`
	}
	if !decodeOrgBody(r, &body) || body.Org == "" {
		s.catalogBadRequest(w, `body must be {"org": the Semafore org id}`)
		return
	}
	err := c.SetCatalogOwnerOrg(r.Context(), catalogActor, body.Org)
	s.catalogReply(w, http.StatusOK, map[string]string{"org": body.Org}, err)
}

func (s *Server) createCatalogRelease(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.CatalogRelease
	if !decodeOrgBody(r, &body) || body.ID != "" || body.LicenceClass != "" || body.State != "" || body.LicenceReviewedBy != "" ||
		body.LicenceFamily != "" {
		s.catalogBadRequest(w, "body must be a release record without id, licence_class, licence_family, state or review fields")
		return
	}
	out, err := c.CreateCatalogRelease(r.Context(), catalogActor, body)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) getCatalogRelease(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.CatalogRelease(r.Context(), r.PathValue("id"))
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) patchCatalogRelease(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.CatalogReleasePatch
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be {state, notes, licence_class, reviewer, reason}")
		return
	}
	var err error
	if body.ApprovedWithToken, err = s.licenceApproval(r); err != nil {
		s.catalogReply(w, 0, nil, err)
		return
	}
	out, err := c.UpdateCatalogRelease(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) putCatalogModel(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body appdir.CatalogModelInput
	if model == "" || !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "model must be owner/name; body {display_name, tagline, provider, category, status, playground_allowed, playground_reason, warm_pilot}")
		return
	}
	err := c.PutCatalogModel(r.Context(), catalogActor, model, body)
	s.catalogReply(w, http.StatusOK, map[string]string{"model": model}, err)
}

func (s *Server) addCatalogRevision(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body appdir.CatalogRevisionInput
	if model == "" || !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "model must be owner/name; body is a revision record")
		return
	}
	out, err := c.AddCatalogRevision(r.Context(), catalogActor, model, body)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) publishCatalogRevision(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	if model == "" {
		s.catalogBadRequest(w, "model must be owner/name")
		return
	}
	out, err := c.PublishCatalogRevision(r.Context(), catalogActor, model, r.PathValue("date"))
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) deprecateCatalogRevision(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body struct {
		RetiresAt   time.Time `json:"retires_at"`
		Replacement string    `json:"replacement"`
	}
	if model == "" || !decodeOrgBody(r, &body) || body.RetiresAt.IsZero() {
		s.catalogBadRequest(w, `body must be {"retires_at": RFC 3339, at least 90 days ahead, "replacement": "YYYY-MM-DD"}`)
		return
	}
	err := c.DeprecateCatalogRevision(r.Context(), catalogActor, model, r.PathValue("date"), body.RetiresAt, body.Replacement)
	s.catalogReply(w, http.StatusOK, map[string]any{"model": model, "revision": r.PathValue("date"), "retires_at": body.RetiresAt}, err)
}

func (s *Server) moveCatalogAlias(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body struct {
		Revision string `json:"revision"`
		Reason   string `json:"reason"`
	}
	if model == "" || !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, `body must be {"revision": "YYYY-MM-DD", "reason": text}`)
		return
	}
	err := c.MoveCatalogAlias(r.Context(), catalogActor, model, body.Revision, body.Reason)
	s.catalogReply(w, http.StatusOK, map[string]string{"model": model, "revision": body.Revision}, err)
}

func (s *Server) withdrawCatalogModel(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body struct {
		WithdrawsAt time.Time `json:"withdraws_at"`
		Reason      string    `json:"reason"`
	}
	if model == "" || !decodeOrgBody(r, &body) || body.WithdrawsAt.IsZero() {
		s.catalogBadRequest(w, `body must be {"withdraws_at": RFC 3339, at least 30 days ahead, "reason": text}`)
		return
	}
	err := c.WithdrawCatalogModel(r.Context(), catalogActor, model, body.WithdrawsAt, body.Reason)
	s.catalogReply(w, http.StatusOK, map[string]any{"model": model, "withdraws_at": body.WithdrawsAt}, err)
}

func (s *Server) addCatalogPrice(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body struct {
		Model    string `json:"model"`
		Revision string `json:"revision"`
		appdir.CatalogPriceInput
	}
	if !decodeOrgBody(r, &body) || !modelapi.ValidModelID(body.Model) {
		s.catalogBadRequest(w, "body must be {model, revision, margin_bp, utilisation_bp, effective_from}")
		return
	}
	out, err := c.AddCatalogPrice(r.Context(), catalogActor, body.Model, body.Revision, body.CatalogPriceInput)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) sweepCatalogLossCap(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.SweepCatalogLossCap(r.Context(), s.models.revenue)
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) putCatalogSamples(w http.ResponseWriter, r *http.Request, c catalogStore) {
	model := catalogModelID(r)
	var body struct {
		Samples []modelapi.Sample `json:"samples"`
	}
	if model == "" || !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, `body must be {"samples": [{"url": https URL, "label": text, "duration_s": seconds}]}`)
		return
	}
	err := c.SetCatalogRevisionSamples(r.Context(), catalogActor, model, r.PathValue("date"), body.Samples)
	s.catalogReply(w, http.StatusOK, map[string]any{"model": model, "revision": r.PathValue("date"), "samples": len(body.Samples)}, err)
}

func (s *Server) seedCatalogTestModels(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.SeedCatalogTestModels(r.Context(), catalogActor)
	s.catalogReply(w, http.StatusOK, map[string]any{"test_models": out}, err)
}
