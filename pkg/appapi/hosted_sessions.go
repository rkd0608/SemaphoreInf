package appapi

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// operatorHostedSessionRevoke ends every hosted session of one identity (ADR-097).
const operatorHostedSessionRevoke = "/v1/operator/hosted-sessions/revoke"

// hostedSessionRoutes lets a signed-in person list and end their own hosted sessions, and an
// operator end every session of one identity (ADR-097).
func (s *Server) hostedSessionRoutes(mux *http.ServeMux) {
	// own resolves the caller's hosted session credential; a browser write must be same-origin.
	own := func(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
		w.Header().Set("Cache-Control", "no-store")
		if write && len(r.Header.Values("Authorization")) == 0 && !s.hosted.sameOrigin(r) {
			s.orgReply(w, 0, nil, appdir.ErrForbidden)
			return "", false
		}
		credential, err := s.hosted.sessionCredential(r)
		if err == nil && credential == "" {
			err = appdir.ErrUnauthorized
		}
		if err != nil {
			s.orgReply(w, 0, nil, err)
			return "", false
		}
		return credential, true
	}
	mux.HandleFunc("GET "+appauth.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
		credential, ok := own(w, r, false)
		if !ok {
			return
		}
		sessions, err := s.hosted.store.ListHostedSessions(r.Context(), credential)
		s.orgReply(w, http.StatusOK, sessions, err)
	})
	mux.HandleFunc("DELETE "+appauth.SessionsPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		credential, ok := own(w, r, true)
		if !ok {
			return
		}
		current, err := s.hosted.store.RevokeOwnHostedSession(r.Context(), credential, r.PathValue("id"))
		if err == nil && current && len(r.Header.Values("Authorization")) == 0 {
			authCookie(w, sessionCookie, "", time.Unix(0, 0), -1)
		}
		s.orgReply(w, http.StatusOK, map[string]bool{"current": current}, err)
	})
	mux.HandleFunc("POST "+appauth.SessionsPath+"/revoke-others", func(w http.ResponseWriter, r *http.Request) {
		credential, ok := own(w, r, true)
		if !ok {
			return
		}
		revoked, err := s.hosted.store.RevokeOtherHostedSessions(r.Context(), credential)
		s.orgReply(w, http.StatusOK, map[string]int{"revoked": revoked}, err)
	})
	mux.HandleFunc("POST "+operatorHostedSessionRevoke, func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "admin token required")
			return
		}
		var body struct {
			Subject string `json:"subject"`
			Email   string `json:"email"`
		}
		if !decodeOrgBody(r, &body) || (body.Subject == "") == (body.Email == "") || len(body.Subject) > 128 || len(body.Email) > 320 {
			reply(w, http.StatusBadRequest, nil, "name exactly one of subject or email")
			return
		}
		result, err := s.hosted.store.RevokeSubjectHostedSessions(r.Context(), body.Subject, body.Email)
		if err == nil {
			slog.Info("operator revoked hosted sessions", "subjects", len(result.Subjects), "revoked", result.Revoked)
		}
		s.orgReply(w, http.StatusOK, result, err)
	})
}
