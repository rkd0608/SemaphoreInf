package appapi

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func (h *hostedIdentity) cliCredential(token string) string {
	return fmt.Sprintf("hss_%x", sha256.Sum256([]byte(h.scope+"\x00cli\x00"+token)))
}

func (s *Server) startCLILogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q, err := url.ParseQuery(r.URL.RawQuery)
	cli := appdir.CLILogin{RedirectURI: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge")}
	if err != nil || len(q) != 4 || len(q["redirect_uri"]) != 1 || len(q["state"]) != 1 ||
		len(q["code_challenge"]) != 1 || len(q["code_challenge_method"]) != 1 || q.Get("code_challenge_method") != "S256" ||
		!appauth.LoopbackRedirect(cli.RedirectURI) || !appauth.ValidNonce(cli.State) || !appauth.ValidNonce(cli.Challenge) {
		reply(w, http.StatusBadRequest, nil, "invalid CLI authorization request")
		return
	}
	s.startHostedLogin(w, r, cli)
}

func (s *Server) finishCLILogin(w http.ResponseWriter, r *http.Request, cli appdir.CLILogin, issuer, subject, email string) {
	code := oauth2.GenerateVerifier()
	if err := s.hosted.store.IssueCLILoginCode(r.Context(), s.hosted.scope, code, cli, issuer, subject, email); err != nil {
		s.fail(w, err)
		return
	}
	redirectCLI(w, r, cli, "code", code)
}

func redirectCLI(w http.ResponseWriter, r *http.Request, cli appdir.CLILogin, key, value string) {
	q := url.Values{key: {value}, "state": {cli.State}}
	http.Redirect(w, r, cli.RedirectURI+"?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) exchangeCLICode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var data appauth.CLIExchange
	if !decodeOrgBody(r, &data) || !appauth.ValidNonce(data.Code) || !appauth.ValidNonce(data.Verifier) || !appauth.LoopbackRedirect(data.RedirectURI) ||
		(data.Device != "" && !appdir.ValidSessionLabel(data.Device)) {
		reply(w, http.StatusBadRequest, nil, "invalid CLI code exchange")
		return
	}
	h := s.hosted
	token := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	expires, err := h.store.ExchangeCLILoginCode(r.Context(), h.scope, data.Code, data.RedirectURI,
		oauth2.S256ChallengeFromVerifier(data.Verifier), h.cliCredential(token), data.Device)
	s.orgReply(w, http.StatusOK, appauth.CLISession{Token: token, ExpiresAt: expires}, err)
}
