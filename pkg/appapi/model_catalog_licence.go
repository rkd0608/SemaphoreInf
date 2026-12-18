package appapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The catalog's licence operator API (ADR-152 §5, amended 2026-12-17): licence records from the
// evidence checklist, licence families reviewed once and applied as templates, and agreements.

// licenceApprovalHeader carries the user's licence approval token. Approving a licence family,
// recording an agreement and any review that loosens a class need it besides the operator
// token; drafting, proposing, evidence-based records and applying approved families do not.
const licenceApprovalHeader = "X-Sema-Licence-Approval"

var errLicenceApprovalUnset = errors.New("licence approval is not configured")

// SetLicenceApprovalToken enables licence approvals. The token is the user's own: at least 32
// characters and never the operator token. It is kept in memory only.
func (s *Server) SetLicenceApprovalToken(token string) error {
	switch {
	case s.models == nil:
		return errors.New("appapi: licence approvals need the model catalog")
	case len(token) < 32:
		return errors.New("appapi: the licence approval token must be at least 32 characters")
	case subtle.ConstantTimeCompare([]byte(token), []byte(s.adminToken)) == 1:
		return errors.New("appapi: the licence approval token must differ from the operator token")
	}
	s.models.licenceApproval = token
	return nil
}

// licenceApproval checks the approval header: false with no header (the store refuses what
// needs it), an error for a wrong token or when approvals are not configured.
func (s *Server) licenceApproval(r *http.Request) (bool, error) {
	got := r.Header.Get(licenceApprovalHeader)
	switch {
	case got == "":
		return false, nil
	case s.models.licenceApproval == "":
		return false, errLicenceApprovalUnset
	case subtle.ConstantTimeCompare([]byte(got), []byte(s.models.licenceApproval)) != 1:
		return false, fmt.Errorf("%w: the licence approval token does not match", appdir.ErrLicenceApprovalRequired)
	}
	return true, nil
}

func (s *Server) catalogLicenceRoutes(mux *http.ServeMux) {
	op := s.catalogOperator
	mux.Handle("GET /v1/operator/catalog/releases/{id}/licence-records", op(s.listCatalogLicenceRecords))
	mux.Handle("POST /v1/operator/catalog/releases/{id}/licence-records", op(s.recordCatalogLicence))
	mux.Handle("POST /v1/operator/catalog/releases/{id}/licence-family", op(s.applyCatalogLicenceFamily))
	mux.Handle("POST /v1/operator/catalog/releases/{id}/agreements", op(s.recordCatalogAgreement))
	mux.Handle("POST /v1/operator/catalog/releases/{id}/licence-proposals", op(s.proposeLicenceRecord))
	mux.Handle("GET /v1/operator/catalog/licence-proposals", op(s.listLicenceProposals))
	mux.Handle("POST /v1/operator/catalog/licence-proposals/{record}/confirm", op(s.resolveLicenceProposal(true)))
	mux.Handle("POST /v1/operator/catalog/licence-proposals/{record}/reject", op(s.resolveLicenceProposal(false)))
	mux.Handle("GET /v1/operator/catalog/licence-families", op(s.listCatalogLicenceFamilies))
	mux.Handle("PUT /v1/operator/catalog/licence-families/{family}", op(s.putCatalogLicenceFamily))
	mux.Handle("POST /v1/operator/catalog/licence-families/{family}/approve", op(s.approveCatalogLicenceFamily))
}

func (s *Server) listCatalogLicenceRecords(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.CatalogLicenceRecords(r.Context(), r.PathValue("id"))
	s.catalogReply(w, http.StatusOK, map[string]any{"records": out}, err)
}

func (s *Server) recordCatalogLicence(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.CatalogLicenceRecordInput
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be a licence record: {declared_tag, text_source: {kind, url, pinned_ref, sha256, "+
			"licence}, base_model, base_licence, narrowing: [], class, family, decided_by, note}")
		return
	}
	var err error
	if body.ApprovedWithToken, err = s.licenceApproval(r); err != nil {
		s.catalogReply(w, 0, nil, err)
		return
	}
	out, err := c.RecordCatalogLicence(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) applyCatalogLicenceFamily(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body struct {
		Family    string `json:"family"`
		DecidedBy string `json:"decided_by"`
		Note      string `json:"note"`
	}
	if !decodeOrgBody(r, &body) || body.Family == "" {
		s.catalogBadRequest(w, "body must be {family, decided_by, note}")
		return
	}
	out, err := c.ApplyCatalogLicenceFamily(r.Context(), catalogActor, r.PathValue("id"), body.Family, body.DecidedBy, body.Note)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) recordCatalogAgreement(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.CatalogAgreementInput
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be {kind, counterparty, signed_on, scope, document_ref, recorded_by}")
		return
	}
	var err error
	if body.ApprovedWithToken, err = s.licenceApproval(r); err != nil {
		s.catalogReply(w, 0, nil, err)
		return
	}
	out, err := c.RecordCatalogAgreement(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) listCatalogLicenceFamilies(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.ListLicenceFamilies(r.Context())
	s.catalogReply(w, http.StatusOK, map[string]any{"families": out}, err)
}

func (s *Server) putCatalogLicenceFamily(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.CatalogLicenceFamily
	if !decodeOrgBody(r, &body) || body.ID != "" || body.ApprovedBy != "" || body.ApprovedAt != nil || body.CreatedBy != "" {
		s.catalogBadRequest(w, "body must be {display_name, licence_ids, attribution_text, restrictions, caps}; approval is its own route")
		return
	}
	out, err := c.PutCatalogLicenceFamily(r.Context(), catalogActor, r.PathValue("family"), body)
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) approveCatalogLicenceFamily(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body struct {
		ApprovedBy string `json:"approved_by"`
		Note       string `json:"note"`
	}
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be {approved_by, note}")
		return
	}
	token, err := s.licenceApproval(r)
	if err != nil {
		s.catalogReply(w, 0, nil, err)
		return
	}
	out, err := c.ApproveCatalogLicenceFamily(r.Context(), catalogActor, r.PathValue("family"),
		appdir.LicenceApproval{By: body.ApprovedBy, Token: token}, body.Note)
	s.catalogReply(w, http.StatusOK, out, err)
}

func (s *Server) proposeLicenceRecord(w http.ResponseWriter, r *http.Request, c catalogStore) {
	var body appdir.LicenceProposal
	if !decodeOrgBody(r, &body) {
		s.catalogBadRequest(w, "body must be a licence proposal: {declared_tag, text_source: {kind, url, pinned_ref, sha256, "+
			"licence}, base_model, base_licence, narrowing: [], proposed_class, family, proposed_by, note}")
		return
	}
	out, err := c.ProposeLicenceRecord(r.Context(), catalogActor, r.PathValue("id"), body)
	s.catalogReply(w, http.StatusCreated, out, err)
}

func (s *Server) listLicenceProposals(w http.ResponseWriter, r *http.Request, c catalogStore) {
	out, err := c.ListLicenceProposals(r.Context())
	s.catalogReply(w, http.StatusOK, map[string]any{"proposals": out}, err)
}

// resolveLicenceProposal confirms or rejects a proposal.
func (s *Server) resolveLicenceProposal(confirm bool) func(http.ResponseWriter, *http.Request, catalogStore) {
	return func(w http.ResponseWriter, r *http.Request, c catalogStore) {
		id, err := strconv.ParseInt(r.PathValue("record"), 10, 64)
		var body struct {
			DecidedBy string `json:"decided_by"`
			Note      string `json:"note"`
		}
		if err != nil || id <= 0 || !decodeOrgBody(r, &body) {
			s.catalogBadRequest(w, "the path names a proposal's record id; body must be {decided_by, note}")
			return
		}
		token, err := s.licenceApproval(r)
		if err != nil {
			s.catalogReply(w, 0, nil, err)
			return
		}
		var out appdir.CatalogLicenceRecord
		if confirm {
			out, err = c.ConfirmLicenceProposal(r.Context(), catalogActor, id, appdir.LicenceApproval{By: body.DecidedBy, Token: token}, body.Note)
		} else {
			out, err = c.RejectLicenceProposal(r.Context(), catalogActor, id, body.DecidedBy, body.Note)
		}
		s.catalogReply(w, http.StatusCreated, out, err)
	}
}
