package appapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type organizationStore interface {
	AuthorizeArtifactAccess(context.Context, string, string, string, bool) error
	IssueLocalIdentity(context.Context, string, string) (string, time.Time, error)
	CreateOrganization(context.Context, string, string) (appdir.Organization, error)
	Organizations(context.Context, string) ([]appdir.Organization, error)
	RenameOrganization(context.Context, string, string, string) (appdir.Organization, error)
	OrgMembers(context.Context, string, string) ([]appdir.OrgMember, error)
	SetOrgMemberRole(context.Context, string, string, string, string) error
	RemoveOrgMember(context.Context, string, string, string) error
	TransferOrgOwnership(context.Context, string, string, string) error
	ArchiveOrganization(context.Context, string, string) (appdir.OrgArchive, error)
	OrgArchiveStatus(context.Context, string, string) (appdir.OrgArchive, error)
	ReconcileOrgArchives(context.Context) error
	InviteOrgMember(context.Context, string, string, string, string) (appdir.OrgInvite, error)
	OrgInvitations(context.Context, string, string, string) (appdir.OrgInvitePage, error)
	CancelOrgInvite(context.Context, string, string, string) error
	ResendOrgInvite(context.Context, string, string, string) (appdir.OrgInvite, error)
	RedeemOrgInvite(context.Context, string, string, string) (appdir.OrgMember, error)
	IssueOrgServiceKey(context.Context, string, string, string, []string, int) (appdir.OrgServiceKey, error)
	IssueOrgAppReadKey(context.Context, string, string, string, string, []string, int) (appdir.OrgServiceKey, error)
	IssueOrgAppSessionKey(context.Context, string, string, string, string, int) (appdir.OrgServiceKey, error)
	IssueOrgAppSessionEndKey(context.Context, string, string, string, string, int) (appdir.OrgServiceKey, error)
	RotateOrgServiceKey(context.Context, string, string, string, int, int) (appdir.OrgServiceKey, error)
	IssueSessionGrant(context.Context, string, string, string, int) (appdir.SessionGrant, error)
	RequestOrgSessionEnd(context.Context, string, string, string, string) (appdir.OrgSessionEnd, error)
	UpdateOrgAdmissionLimits(context.Context, string, string, *int, *int, *int) error
	UpdateFleetLimits(context.Context, string, string, appdir.FleetLimitsUpdate) error
	Fleet(context.Context, string, string) (appdir.OrgFleet, error)
	OrgServiceKeys(context.Context, string, string) ([]appdir.OrgServiceKey, error)
	RevokeOrgServiceKey(context.Context, string, string, string) error
	CreateOrgSecretVersion(context.Context, string, string, string, string, func(appdir.OrgSecretVersion) ([]byte, error)) (appdir.OrgSecretVersion, error)
	DisableOrgSecretVersion(context.Context, string, string, string, string) error
	DeployOrgAppWithImageProof(context.Context, string, string, string, json.RawMessage, string, []string, *appspec.ImageProof) (appdir.OrgApp, error)
	OrgApp(context.Context, string, string, string) (appdir.OrgApp, error)
	OrgAppRuntimeStatus(context.Context, string, string, string) (appdir.OrgApp, error)
	OrgApps(context.Context, string, string, string) (appdir.OrgAppPage, error)
	OrgAppLogs(context.Context, string, string, string) ([]appdir.ReplicaLog, error)
	OrgAppDiagnostics(context.Context, string, string, string) (appdir.AppDiagnostics, error)
	OrgUsage(context.Context, string, string, string, string) (appdir.OrgUsagePage, error)
	OrgUsageWindow(context.Context, string, string, string, time.Time, time.Time) (appdir.OrgUsageReport, error)
	OrgUsageWindowPage(context.Context, string, string, string, time.Time, time.Time, string) (appdir.OrgUsageReport, error)
	SetOrgAppTraffic(context.Context, string, string, string, string) (appdir.OrgApp, error)
	StageOrgDeploymentWithImageProof(context.Context, string, string, string, string, json.RawMessage, string, []string, *appspec.ImageProof) (appdir.OrgDeployment, error)
	StageOrgRollback(context.Context, string, string, string, string, string) (appdir.OrgDeployment, error)
	OrgDeployments(context.Context, string, string, string) ([]appdir.OrgDeployment, error)
	OrgDeployment(context.Context, string, string, string, string) (appdir.OrgDeployment, error)
	OrgRevision(context.Context, string, string, string, string) (appdir.OrgRevision, error)
	OrgRevisionStartupLog(context.Context, string, string, string, string) (appdir.StartupFailureLog, error)
	CancelOrgDeployment(context.Context, string, string, string, string) (appdir.OrgDeployment, error)
	PromoteOrgDeployment(context.Context, string, string, string, string) (appdir.OrgDeployment, error)
	OrgAudit(context.Context, string, string) ([]appdir.OrgAuditEvent, error)
}

// EnableLocalOrganizations enables the local-only Gate A API. The caller must bind the
// server to loopback. Bootstrap trusts the operator to attest dummy identity details.
func (s *Server) EnableLocalOrganizations(key []byte) error {
	if s.orgs != nil {
		return errors.New("appapi: organization mode already configured")
	}
	return s.enableOrganizationStore(key)
}

func (s *Server) enableOrganizationStore(key []byte) error {
	store, ok := s.store.(organizationStore)
	if !ok || len(key) != 32 || bytes.Equal(key, s.secretKey) {
		return errors.New("appapi: organizations require an organization store and a separate 32-byte key")
	}
	s.orgs, s.orgKey = store, bytes.Clone(key)
	s.orgSealer = appsecret.StaticSealer{Key: s.orgKey}
	return nil
}

// UseOrgSecretSealer replaces the static organization key for sealing and opening secret
// versions, after organizations are enabled (CORE-02e: KMS envelope encryption). The sealer
// should still open versions sealed with the static key.
func (s *Server) UseOrgSecretSealer(sealer appsecret.VersionSealer) error {
	if s.orgs == nil || sealer == nil {
		return errors.New("appapi: enable organizations before setting the secret sealer")
	}
	s.orgSealer = sealer
	return nil
}

func (s *Server) organizationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/orgs/{org}/capabilities", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, err := s.orgs.OrgApps(r.Context(), bearer(r), r.PathValue("org"), "")
		reply := map[string]any{"model_apis": s.models != nil}
		// ADR-149: the GPU placements' driver facts, so the CLI warns before an upload the
		// deploy preflight would refuse. Absent when the store has none to report.
		if facts, ok := s.orgs.(interface {
			PlacementCUDAFacts() []appdir.PlacementCUDAView
		}); ok {
			reply["gpu_placements"] = facts.PlacementCUDAFacts()
		}
		s.orgReply(w, http.StatusOK, reply, err)
	})
	mux.HandleFunc("POST /v1/orgs", s.createOrganization)
	mux.HandleFunc("PATCH /v1/orgs/{org}", s.renameOrganization)
	mux.HandleFunc("GET /v1/orgs", func(w http.ResponseWriter, r *http.Request) {
		if p, ok := s.orgs.(interface {
			OrganizationsPage(context.Context, string, string) (appdir.OrganizationsPage, error)
		}); ok && r.URL.Query().Get("page") == "1" {
			data, err := p.OrganizationsPage(r.Context(), bearer(r), r.URL.Query().Get("cursor"))
			s.orgReply(w, http.StatusOK, data, err)
			return
		}
		data, err := s.orgs.Organizations(r.Context(), bearer(r))
		s.orgReply(w, http.StatusOK, data, err)
	})
	mux.HandleFunc("PUT /v1/orgs/{org}/members/{subject}/role", s.setOrgMemberRole)
	mux.HandleFunc("DELETE /v1/orgs/{org}/members/{subject}", func(w http.ResponseWriter, r *http.Request) {
		err := s.orgs.RemoveOrgMember(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("subject"))
		s.orgReply(w, http.StatusOK, nil, err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/ownership-transfer", s.transferOrgOwnership)
	mux.HandleFunc("POST /v1/orgs/{org}/archive", func(w http.ResponseWriter, r *http.Request) {
		org := r.PathValue("org")
		status, err := s.orgs.ArchiveOrganization(r.Context(), bearer(r), org)
		code := http.StatusOK
		if err == nil && status.Phase != "archived" {
			code = http.StatusAccepted
			w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/archive")
		}
		s.orgReply(w, code, status, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/archive", func(w http.ResponseWriter, r *http.Request) {
		status, err := s.orgs.OrgArchiveStatus(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, status, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/members", func(w http.ResponseWriter, r *http.Request) {
		if p, ok := s.orgs.(interface {
			OrgMembersPage(context.Context, string, string, string) (appdir.MembersPage, error)
		}); ok && r.URL.Query().Get("page") == "1" {
			data, err := p.OrgMembersPage(r.Context(), bearer(r), r.PathValue("org"), r.URL.Query().Get("cursor"))
			s.orgReply(w, http.StatusOK, data, err)
			return
		}
		data, err := s.orgs.OrgMembers(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, data, err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/invitations", s.inviteOrgMember)
	mux.HandleFunc("GET /v1/orgs/{org}/invitations", s.listOrgInvitations)
	mux.HandleFunc("DELETE /v1/orgs/{org}/invitations/{invite}", s.cancelOrgInvitation)
	mux.HandleFunc("POST /v1/orgs/{org}/invitations/{invite}/resend", s.resendOrgInvitation)
	mux.HandleFunc("POST /v1/orgs/{org}/invitations/redeem", s.redeemOrgInvite)
	mux.HandleFunc("POST /v1/orgs/{org}/keys", s.issueOrgKey)
	mux.HandleFunc("POST /v1/orgs/{org}/keys/{key}/rotate", s.rotateOrgKey)
	mux.HandleFunc("POST /v1/orgs/{org}/apps/{app}/session-grants", s.issueSessionGrant)
	mux.HandleFunc("POST /v1/orgs/{org}/apps/{app}/sessions/{session}/end", s.endOrgSession)
	mux.HandleFunc("GET /v1/orgs/{org}/keys", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.orgs.OrgServiceKeys(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, data, err)
	})
	mux.HandleFunc("DELETE /v1/orgs/{org}/keys/{key}", func(w http.ResponseWriter, r *http.Request) {
		err := s.orgs.RevokeOrgServiceKey(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("key"))
		s.orgReply(w, http.StatusOK, nil, err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/secrets/{secret}/versions", s.createOrgSecretVersion)
	mux.HandleFunc("POST /v1/orgs/{org}/apps/{app}/secret-versions/{version}/disable", s.disableOrgSecretVersion)
	mux.HandleFunc("PUT /v1/orgs/{org}/apps/{app}", s.deployOrgApp)
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}", func(w http.ResponseWriter, r *http.Request) {
		read := s.orgs.OrgApp
		if r.URL.Query().Get("view") == "runtime" {
			read = s.orgs.OrgAppRuntimeStatus
		}
		data, err := read(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		s.orgReply(w, http.StatusOK, data, err)
	})
	for _, action := range []string{"pause", "resume", "suspend"} {
		mux.HandleFunc("POST /v1/orgs/{org}/apps/{app}/"+action, func(w http.ResponseWriter, r *http.Request) {
			org, app := r.PathValue("org"), r.PathValue("app")
			data, err := s.orgs.SetOrgAppTraffic(r.Context(), bearer(r), org, app, action)
			code := http.StatusOK
			if err == nil && (data.TrafficPhase == "draining" || data.TrafficPhase == "cleanup_pending" || data.TrafficPhase == "warming") {
				code = http.StatusAccepted
				w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app))
			}
			s.orgReply(w, code, data, err)
		})
	}
	mux.HandleFunc("GET /v1/orgs/{org}/audit", func(w http.ResponseWriter, r *http.Request) {
		data, err := s.orgs.OrgAudit(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, data, err)
	})
	s.deploymentRoutes(mux)
	if store := s.managedDeployments; store != nil {
		s.managedDeploymentRoutes(mux, store)
	}
	if s.artifacts != nil || s.objects != nil {
		s.artifactRoutes(mux)
	}
	if s.registry != nil {
		mux.HandleFunc("POST /v1/orgs/{org}/apps/{app}/registry-credentials", s.issueRegistryCredential)
	}
	s.orgAppDeleteRoutes(mux)
	s.organizationOperationsRoutes(mux)
}

func (s *Server) orgReply(w http.ResponseWriter, code int, data any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case err == nil:
		reply(w, code, data, "")
	case errors.Is(err, appdir.ErrUnauthorized):
		reply(w, http.StatusUnauthorized, nil, "valid organization credential required")
	case errors.Is(err, appdir.ErrForbidden):
		reply(w, http.StatusForbidden, nil, "organization action not permitted")
	case errors.Is(err, appdir.ErrNotFound):
		reply(w, http.StatusNotFound, nil, "organization resource not found")
	case errors.Is(err, appdir.ErrOrgConflict):
		reply(w, http.StatusConflict, nil, "organization resource conflict")
	case errors.Is(err, appdir.ErrStateConflict):
		replyCode(w, codeResourceState, nil, "resource is no longer in a state that allows this action")
	case errors.Is(err, appdir.ErrStagedDeploymentQuota):
		replyCode(w, codeStagedLimit, nil, "organization staged deployment limit reached")
	case errors.Is(err, appdir.ErrRegistryPushRateLimited):
		replyCode(w, codePushRateLimited, nil, err.Error())
	case errors.Is(err, appdir.ErrListRequiresPaging):
		replyCode(w, codeListPaging, nil, "list requires page=1 and cursor pagination")
	case errors.Is(err, appdir.ErrImageCUDA):
		replyCode(w, codeImageCUDA, nil, err.Error())
	case errors.Is(err, appdir.ErrOrgImageProof), errors.Is(err, appdir.ErrInvalid):
		reply(w, http.StatusBadRequest, nil, err.Error())
	case errors.Is(err, appdir.ErrCostWindowInvalid), errors.Is(err, appdir.ErrCostBudgetInvalid), errors.Is(err, appdir.ErrWindowInvalid):
		reply(w, http.StatusBadRequest, nil, err.Error())
	case errors.Is(err, appdir.ErrInsufficientCredit):
		replyCode(w, codeInsufficientCredit, nil, "your credit does not cover this request; add credit")
	case errors.Is(err, appdir.ErrSpendLimitReached):
		replyCode(w, codeSpendLimit, nil, "this request would pass your monthly spending limit")
	case errors.Is(err, appdir.ErrCreditInvalid):
		reply(w, http.StatusBadRequest, nil, "invalid credit amount")
	case errors.Is(err, appdir.ErrOrgArchiving):
		replyCode(w, codeOrgArchiving, nil, "organization archive has started")
	case errors.Is(err, appdir.ErrOrgStageRequired):
		replyCode(w, codeStageRequired, nil, "stage replacements through the deployments endpoint")
	case errors.Is(err, appdir.ErrCandidateUnready):
		replyCode(w, codeCandidateUnready, nil, "candidate revision has no ready replica")
	case errors.Is(err, appdir.ErrRevisionSecretsUnavailable):
		replyCode(w, codeSecretsUnavailable, nil, "a required secret version is unavailable")
	case errors.Is(err, appdir.ErrSuspensionPending):
		replyCode(w, codeSuspensionPending, nil, "wait for suspension to drain sessions and confirm worker stops before resuming")
	default:
		s.fail(w, err)
	}
}

func decodeOrgBody(r *http.Request, body any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	return d.Decode(body) == nil && errors.Is(d.Decode(new(any)), io.EOF)
}

func validOrgLabel(s string) bool {
	return s != "" && len(s) <= 80 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func orgEmail(raw string) (string, bool) {
	if len(raw) > 254 || strings.ContainsAny(raw, "\r\n\x00") {
		return "", false
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Address != raw || addr.Name != "" {
		return "", false
	}
	return strings.ToLower(raw), true
}

func opaqueOrgID(id, prefix string) bool {
	suffix, ok := strings.CutPrefix(id, prefix)
	if !ok || len(suffix) != 64 {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

func (s *Server) issueLocalIdentity(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		reply(w, http.StatusUnauthorized, nil, "admin token required")
		return
	}
	var body struct {
		Subject string `json:"subject"`
		Email   string `json:"email"`
	}
	if !decodeOrgBody(r, &body) || !validName(body.Subject) {
		reply(w, http.StatusBadRequest, nil, "valid subject and email required")
		return
	}
	email, ok := orgEmail(body.Email)
	if !ok {
		reply(w, http.StatusBadRequest, nil, "valid subject and email required")
		return
	}
	token, expires, err := s.orgs.IssueLocalIdentity(r.Context(), body.Subject, email)
	s.orgReply(w, http.StatusCreated, map[string]any{"token": token, "expires_at": expires}, err)
}

func (s *Server) createOrganization(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeOrgBody(r, &body) || !validOrgLabel(body.Name) {
		reply(w, http.StatusBadRequest, nil, "valid organization name required")
		return
	}
	if s.hosted != nil {
		org, err := s.hosted.store.CreateHostedOrganization(r.Context(), bearer(r), body.Name, s.hosted.issuer, s.hosted.pilotSubjects, s.hosted.openSignup)
		s.orgReply(w, http.StatusCreated, org, err)
		return
	}
	org, err := s.orgs.CreateOrganization(r.Context(), bearer(r), body.Name)
	s.orgReply(w, http.StatusCreated, org, err)
}

func (s *Server) renameOrganization(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeOrgBody(r, &body) || !validOrgLabel(body.Name) {
		reply(w, http.StatusBadRequest, nil, "valid organization name required")
		return
	}
	org, err := s.orgs.RenameOrganization(r.Context(), bearer(r), r.PathValue("org"), body.Name)
	s.orgReply(w, http.StatusOK, org, err)
}

func (s *Server) setOrgMemberRole(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Role string `json:"role"`
	}
	if !decodeOrgBody(r, &body) || !slices.Contains([]string{"admin", "developer", "viewer"}, body.Role) {
		reply(w, http.StatusBadRequest, nil, "valid member role required")
		return
	}
	err := s.orgs.SetOrgMemberRole(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("subject"), body.Role)
	s.orgReply(w, http.StatusOK, nil, err)
}

func (s *Server) transferOrgOwnership(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subject string `json:"subject"`
	}
	if !decodeOrgBody(r, &body) || (!validName(body.Subject) && !opaqueOrgID(body.Subject, "oid_")) {
		reply(w, http.StatusBadRequest, nil, "valid member subject required")
		return
	}
	err := s.orgs.TransferOrgOwnership(r.Context(), bearer(r), r.PathValue("org"), body.Subject)
	s.orgReply(w, http.StatusOK, nil, err)
}

func (s *Server) inviteOrgMember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if !decodeOrgBody(r, &body) || !slices.Contains([]string{"admin", "developer", "viewer"}, body.Role) {
		reply(w, http.StatusBadRequest, nil, "valid invite email and role required")
		return
	}
	email, ok := orgEmail(body.Email)
	if !ok {
		reply(w, http.StatusBadRequest, nil, "valid invite email and role required")
		return
	}
	invite, err := s.orgs.InviteOrgMember(r.Context(), bearer(r), r.PathValue("org"), email, body.Role)
	s.orgReply(w, http.StatusCreated, invite, err)
}

func (s *Server) listOrgInvitations(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	after := query.Get("after")
	if err != nil || (len(query) != 0 && (len(query) != 1 || len(query["after"]) != 1 || !opaqueOrgID(after, "iv_"))) {
		reply(w, http.StatusBadRequest, nil, "use one valid invitation cursor")
		return
	}
	page, err := s.orgs.OrgInvitations(r.Context(), bearer(r), r.PathValue("org"), after)
	s.orgReply(w, http.StatusOK, page, err)
}

func (s *Server) cancelOrgInvitation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("invite")
	if !opaqueOrgID(id, "iv_") {
		reply(w, http.StatusBadRequest, nil, "valid invitation ID required")
		return
	}
	err := s.orgs.CancelOrgInvite(r.Context(), bearer(r), r.PathValue("org"), id)
	s.orgReply(w, http.StatusOK, nil, err)
}

func (s *Server) resendOrgInvitation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("invite")
	if !opaqueOrgID(id, "iv_") {
		reply(w, http.StatusBadRequest, nil, "valid invitation ID required")
		return
	}
	invite, err := s.orgs.ResendOrgInvite(r.Context(), bearer(r), r.PathValue("org"), id)
	s.orgReply(w, http.StatusCreated, invite, err)
}

func (s *Server) redeemOrgInvite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if !decodeOrgBody(r, &body) || !opaqueOrgID(body.Token, "inv_") {
		reply(w, http.StatusBadRequest, nil, "valid invite token required")
		return
	}
	member, err := s.orgs.RedeemOrgInvite(r.Context(), bearer(r), r.PathValue("org"), body.Token)
	s.orgReply(w, http.StatusOK, member, err)
}

func (s *Server) issueOrgKey(w http.ResponseWriter, r *http.Request) {
	allowed := []string{appdir.OrgReadApps, appdir.OrgWriteDeploy, appdir.OrgBindSecrets, appdir.OrgReadLogs, appdir.OrgReadUsage, appdir.OrgInvokeModels,
		appdir.OrgRealtimeMint, appdir.OrgRealtimeTest}
	var body struct {
		Name       string   `json:"name"`
		App        string   `json:"app"`
		Scopes     []string `json:"scopes"`
		TTLSeconds int      `json:"ttl_seconds"`
	}
	if !decodeOrgBody(r, &body) || !validOrgLabel(body.Name) || len(body.Scopes) == 0 || len(body.Scopes) > len(allowed) {
		reply(w, http.StatusBadRequest, nil, "valid key name and scopes required")
		return
	}
	if body.TTLSeconds == 0 {
		body.TTLSeconds = 24 * 60 * 60
	}
	if body.TTLSeconds < 1 || body.TTLSeconds > 30*24*60*60 {
		reply(w, http.StatusBadRequest, nil, "key lifetime must be between 1 second and 30 days")
		return
	}
	if slices.Contains(body.Scopes, appdir.OrgMintSessions) {
		if !validName(body.App) || len(body.Scopes) != 1 || body.Scopes[0] != appdir.OrgMintSessions {
			reply(w, http.StatusBadRequest, nil, "session minting keys require one app and only sessions:mint scope")
			return
		}
		key, err := s.orgs.IssueOrgAppSessionKey(r.Context(), bearer(r), r.PathValue("org"), body.App, body.Name, body.TTLSeconds)
		s.orgReply(w, http.StatusCreated, key, err)
		return
	}
	if slices.Contains(body.Scopes, appdir.OrgEndSessions) {
		if !validName(body.App) || len(body.Scopes) != 1 {
			reply(w, http.StatusBadRequest, nil, "session termination keys require one app and only sessions:end scope")
			return
		}
		key, err := s.orgs.IssueOrgAppSessionEndKey(r.Context(), bearer(r), r.PathValue("org"), body.App, body.Name, body.TTLSeconds)
		s.orgReply(w, http.StatusCreated, key, err)
		return
	}
	if (slices.Contains(body.Scopes, appdir.OrgRealtimeMint) || slices.Contains(body.Scopes, appdir.OrgRealtimeTest)) && (len(body.Scopes) != 1 || body.App != "") {
		reply(w, http.StatusBadRequest, nil, "realtime:mint and realtime:test keys take that one scope and no app")
		return
	}
	slices.Sort(body.Scopes)
	for i, scope := range body.Scopes {
		if !slices.Contains(allowed, scope) || (i > 0 && scope == body.Scopes[i-1]) {
			reply(w, http.StatusBadRequest, nil, "invalid or duplicate key scope")
			return
		}
	}
	if body.App != "" {
		if !validName(body.App) {
			reply(w, http.StatusBadRequest, nil, "valid app name required")
			return
		}
		for _, scope := range body.Scopes {
			if scope != appdir.OrgReadLogs && scope != appdir.OrgReadUsage {
				reply(w, http.StatusBadRequest, nil, "app-bound read keys require logs:read or usage:read scopes")
				return
			}
		}
		key, err := s.orgs.IssueOrgAppReadKey(r.Context(), bearer(r), r.PathValue("org"), body.App, body.Name, body.Scopes, body.TTLSeconds)
		s.orgReply(w, http.StatusCreated, key, err)
		return
	}
	key, err := s.orgs.IssueOrgServiceKey(r.Context(), bearer(r), r.PathValue("org"), body.Name, body.Scopes, body.TTLSeconds)
	s.orgReply(w, http.StatusCreated, key, err)
}

func (s *Server) issueSessionGrant(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		MaxDuration int `json:"max_duration_s"`
	}
	if !decodeOrgBody(r, &body) || body.MaxDuration < 0 || body.MaxDuration > 86400 {
		reply(w, http.StatusBadRequest, nil, "max_duration_s must be omitted or between 1 and 86400")
		return
	}
	grant, err := s.orgs.IssueSessionGrant(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), body.MaxDuration)
	s.orgReply(w, http.StatusCreated, grant, err)
}

func (s *Server) endOrgSession(w http.ResponseWriter, r *http.Request) {
	app, id := r.PathValue("app"), r.PathValue("session")
	if !validName(app) || !appcontrol.ValidSessionID(id) {
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusBadRequest, nil, "valid app name and session ID required")
		return
	}
	result, err := s.orgs.RequestOrgSessionEnd(r.Context(), bearer(r), r.PathValue("org"), app, id)
	code := http.StatusOK
	if err == nil && result.Phase == "ending" {
		code = http.StatusAccepted
		w.Header().Set("Retry-After", "1")
	}
	s.orgReply(w, code, result, err)
}

func (s *Server) rotateOrgKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("key")
	var body struct {
		TTLSeconds     int `json:"ttl_seconds"`
		OverlapSeconds int `json:"overlap_seconds"`
	}
	if !opaqueOrgID(id, "key_") || !decodeOrgBody(r, &body) {
		reply(w, http.StatusBadRequest, nil, "valid service key ID and rotation options required")
		return
	}
	if body.TTLSeconds == 0 {
		body.TTLSeconds = 24 * 60 * 60
	}
	if body.TTLSeconds < 1 || body.TTLSeconds > 30*24*60*60 || body.OverlapSeconds < 0 || body.OverlapSeconds >= body.TTLSeconds {
		reply(w, http.StatusBadRequest, nil, "key lifetime must be between 1 second and 30 days and overlap must be shorter than the lifetime")
		return
	}
	key, err := s.orgs.RotateOrgServiceKey(r.Context(), bearer(r), r.PathValue("org"), id, body.TTLSeconds, body.OverlapSeconds)
	s.orgReply(w, http.StatusCreated, key, err)
}

func (s *Server) setOrgSessionLimit(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		s.orgReply(w, http.StatusOK, nil, appdir.ErrUnauthorized)
		return
	}
	var body struct {
		App         string `json:"app"`
		MaxHeld     *int   `json:"max_held"`
		MaxDuration *int   `json:"max_duration_s"`
		MaxQueued   *int   `json:"max_queued"`
	}
	if !decodeOrgBody(r, &body) || (body.MaxHeld == nil && body.MaxDuration == nil && body.MaxQueued == nil) ||
		(body.MaxHeld != nil && (*body.MaxHeld < 0 || *body.MaxHeld > 2147483647)) ||
		(body.MaxQueued != nil && (*body.MaxQueued < 0 || *body.MaxQueued > 2147483647)) ||
		(body.MaxDuration != nil && (*body.MaxDuration < 0 || *body.MaxDuration > 86400)) ||
		(body.App != "" && !validName(body.App)) {
		reply(w, http.StatusBadRequest, nil, "provide max_held or max_queued from 0 to 2147483647, or max_duration_s from 0 to 86400, with an optional app name")
		return
	}
	err := s.orgs.UpdateOrgAdmissionLimits(r.Context(), r.PathValue("org"), body.App, body.MaxHeld, body.MaxDuration, body.MaxQueued)
	s.orgReply(w, http.StatusOK, nil, err)
}

// setOrgFleetLimits sets operator-owned fleet limits for the route's scope.
func (s *Server) setOrgFleetLimits(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		s.orgReply(w, http.StatusOK, nil, appdir.ErrUnauthorized)
		return
	}
	var body appdir.FleetLimitsUpdate
	if !decodeOrgBody(r, &body) {
		reply(w, http.StatusBadRequest, nil, "invalid fleet limit update")
		return
	}
	org, app := r.PathValue("org"), r.PathValue("app")
	if app != "" && body.MaxStagedDeployments != nil {
		reply(w, http.StatusBadRequest, nil, "max_staged_deployments applies only to the organization")
		return
	}
	if err := s.orgs.UpdateFleetLimits(r.Context(), org, app, body); err != nil {
		if errors.Is(err, appdir.ErrOrgConflict) {
			reply(w, http.StatusBadRequest, nil, "provide valid non-negative fleet limits")
			return
		}
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	fleet, err := s.orgs.Fleet(r.Context(), org, app)
	s.orgReply(w, http.StatusOK, fleet, err)
}

// orgFleet reports fleet limits and usage for the route's scope.
func (s *Server) orgFleet(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		s.orgReply(w, http.StatusOK, nil, appdir.ErrUnauthorized)
		return
	}
	fleet, err := s.orgs.Fleet(r.Context(), r.PathValue("org"), r.PathValue("app"))
	s.orgReply(w, http.StatusOK, fleet, err)
}

func (s *Server) createOrgSecretVersion(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App   string `json:"app"`
		Value string `json:"value"`
	}
	name, org := r.PathValue("secret"), r.PathValue("org")
	if !decodeOrgBody(r, &body) || !validName(body.App) || !validName(name) || len(body.Value) == 0 || len(body.Value) > 16<<10 {
		reply(w, http.StatusBadRequest, nil, "app, secret name and value up to 16 KiB required")
		return
	}
	version, err := s.orgs.CreateOrgSecretVersion(r.Context(), bearer(r), org, body.App, name, func(version appdir.OrgSecretVersion) ([]byte, error) {
		return s.orgSealer.Seal(r.Context(), appsecret.VersionID{Organization: org, App: version.App, Name: version.Name, Version: version.ID}, []byte(body.Value))
	})
	s.orgReply(w, http.StatusCreated, version, err)
}

func (s *Server) disableOrgSecretVersion(w http.ResponseWriter, r *http.Request) {
	app, version := r.PathValue("app"), r.PathValue("version")
	if !validName(app) || !opaqueOrgID(version, "sv_") {
		s.orgReply(w, http.StatusNotFound, nil, appdir.ErrNotFound)
		return
	}
	err := s.orgs.DisableOrgSecretVersion(r.Context(), bearer(r), r.PathValue("org"), app, version)
	s.orgReply(w, http.StatusOK, nil, err)
}

type orgDeployBody struct {
	Spec       json.RawMessage     `json:"spec"`
	Refs       []string            `json:"secret_versions"`
	ImageProof *appspec.ImageProof `json:"image_proof"`
	ArtifactID string              `json:"artifact_id,omitempty"`
}

func (s *Server) parseOrgDeployment(w http.ResponseWriter, r *http.Request) (orgDeployBody, string, bool) {
	var body orgDeployBody
	if !decodeOrgBody(r, &body) || len(body.Refs) > 16 {
		reply(w, http.StatusBadRequest, nil, "valid spec and at most 16 secret versions required")
		return body, "", false
	}
	slices.Sort(body.Refs)
	for i, id := range body.Refs {
		if !opaqueOrgID(id, "sv_") || (i > 0 && id == body.Refs[i-1]) {
			reply(w, http.StatusBadRequest, nil, "invalid or duplicate secret version")
			return body, "", false
		}
	}
	app := r.PathValue("app")
	// Hosted organizations run on dedicated workers: GPUs and warm floors are allowed. A local
	// organization API's only executor is the two-slot CPU rollout agent.
	parse, refusal := orgSpecParser(s.hosted != nil)
	spec, err := parse(app, body.Spec)
	if err != nil {
		reply(w, http.StatusBadRequest, nil, refusal)
		return body, "", false
	}
	if s.registryLayout != nil {
		// Workers can pull every platform repository, so this check is what stops one
		// organization deploying another's image by digest (ADR-118).
		if err := s.registryLayout.CheckOwner(spec.Image, r.PathValue("org")); err != nil {
			reply(w, http.StatusForbidden, nil, err.Error())
			return body, "", false
		}
	}
	if body.ArtifactID != "" || (s.objects != nil && spec.Artifacts != nil) {
		if (s.artifacts == nil && s.objects == nil) || spec.Artifacts == nil {
			reply(w, http.StatusBadRequest, nil, "artifact reuse requires a configured store and a spec manifest")
			return body, "", false
		}
		org := r.PathValue("org")
		if !s.authorizeArtifact(w, r, true) {
			return body, "", false
		}
		id, err := spec.Artifacts.Digest()
		if err == nil && body.ArtifactID == "" {
			// The manifest names its bundle: a request without an artifact ID means that one,
			// verified below like a named one. Older clients staging an imported or uploaded
			// spec without --artifact were refused here.
			body.ArtifactID = id
		}
		if err != nil || id != body.ArtifactID {
			reply(w, http.StatusBadRequest, nil, "artifact ID does not match the spec manifest")
			return body, "", false
		}
		if s.objects != nil {
			err = s.objects.VerifyCompleted(r.Context(), org, spec)
		} else {
			_, err = s.artifacts.Verify(r.Context(), org, spec)
		}
		if err != nil {
			reply(w, http.StatusConflict, nil, "exact artifact bundle is unavailable or failed verification")
			return body, "", false
		}
	}
	digest, err := spec.Digest()
	if err != nil {
		s.fail(w, err)
		return body, "", false
	}
	return body, digest, true
}

func (s *Server) deployOrgApp(w http.ResponseWriter, r *http.Request) {
	body, digest, ok := s.parseOrgDeployment(w, r)
	if !ok {
		return
	}
	deployed, err := s.orgs.DeployOrgAppWithImageProof(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"), body.Spec, digest, body.Refs, body.ImageProof)
	s.orgReply(w, http.StatusOK, deployed, err)
}

// orgSpecParser selects the deploy-time spec check and its refusal message.
func orgSpecParser(hosted bool) (func(string, []byte) (appspec.Spec, error), string) {
	if hosted {
		return appdir.ParseOrgSpec, "valid WebSocket or WebRTC app spec with matching name required"
	}
	return appdir.ParseLocalOrgSpec, "valid CPU WebSocket app with matching name and min_warm at most one required"
}
