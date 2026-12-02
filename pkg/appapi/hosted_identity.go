package appapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const (
	oidcCallback      = "/v1/auth/callback"
	loginCookie       = "__Host-sema-login"
	sessionCookie     = "__Host-sema-session"
	hostedSessionPath = appauth.SessionPath
)

// OIDCConfig pins one managed provider and the public HTTPS origin of the API.
// Only the listed provider subjects may create organizations, unless OpenSignup lets every
// verified user create one. Other verified users may join by invitation.
type OIDCConfig struct {
	Issuer, ClientID, ClientSecret, Origin string
	PilotSubjects                          []string
	OpenSignup                             bool
	// Connections maps console sign-in choices (google, github, email, ...) to the provider's
	// connection names, sent as Auth0's connection parameter. Empty shows one generic sign-in.
	Connections map[string]string
}

type hostedIdentityStore interface {
	StartOIDCLogin(ctx context.Context, scope, state, browser, verifier, nonce string, cli appdir.CLILogin) error
	ConsumeOIDCLogin(ctx context.Context, scope, state, browser string) (verifier, nonce string, cli appdir.CLILogin, err error)
	IssueCLILoginCode(ctx context.Context, scope, code string, cli appdir.CLILogin, issuer, subject, email string) error
	ExchangeCLILoginCode(ctx context.Context, scope, code, redirect, challenge, credential, label string) (time.Time, error)
	IssueHostedIdentity(ctx context.Context, issuer, subject, email, credential string) (time.Time, error)
	HostedSession(context.Context, string) (appdir.HostedIdentity, error)
	RevokeHostedSession(context.Context, string) error
	ListHostedSessions(ctx context.Context, credential string) ([]appdir.HostedSessionInfo, error)
	RevokeOwnHostedSession(ctx context.Context, credential, id string) (bool, error)
	RevokeOtherHostedSessions(ctx context.Context, credential string) (int, error)
	RevokeSubjectHostedSessions(ctx context.Context, subject, email string) (appdir.RevokedHostedSessions, error)
	StartDeviceLogin(ctx context.Context, scope, deviceCode, userCode, label string) (time.Time, error)
	PendingDeviceLogin(ctx context.Context, scope, credential, userCode string) (appdir.DeviceLogin, error)
	DecideDeviceLogin(ctx context.Context, scope, credential, userCode string, approve bool) error
	PollDeviceLogin(ctx context.Context, scope, deviceCode, credential string) (appdir.DevicePoll, error)
	CreateHostedOrganization(ctx context.Context, token, name, issuer string, pilotSubjects []string, open bool) (appdir.Organization, error)
}

type hostedIdentity struct {
	store                 hostedIdentityStore
	issuer, origin, scope string
	pilotSubjects         []string
	openSignup            bool
	connections           map[string]string
	emailCodes            *emailCodes
	client                *http.Client
	oauth                 oauth2.Config
	verifier              *oidc.IDTokenVerifier
}

func (s *Server) EnableHostedOrganizations(ctx context.Context, cfg OIDCConfig, key []byte) error {
	return s.enableHostedOrganizations(ctx, cfg, key, http.Client{Timeout: 10 * time.Second})
}

func (s *Server) enableHostedOrganizations(ctx context.Context, cfg OIDCConfig, key []byte, client http.Client) error {
	if s.orgs != nil {
		return errors.New("appapi: organization mode already configured")
	}
	store, ok := s.store.(hostedIdentityStore)
	if !ok {
		return errors.New("appapi: hosted organizations require a hosted identity store")
	}
	if !appauth.HTTPSOrigin(cfg.Origin) || cfg.ClientID == "" || cfg.ClientSecret == "" {
		return errors.New("appapi: hosted identity requires an HTTPS origin, client ID and client secret")
	}
	if _, ok := httpsURL(cfg.Issuer); !ok {
		return errors.New("appapi: OIDC issuer must be an HTTPS URL")
	}
	if !validConnections(cfg.Connections) {
		return errors.New("appapi: invalid OIDC connections")
	}
	for _, subject := range cfg.PilotSubjects {
		if !validProviderSubject(subject) {
			return errors.New("appapi: invalid OIDC pilot subject")
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	providerCtx := oidc.ClientContext(ctx, &client)
	provider, err := oidc.NewProvider(providerCtx, cfg.Issuer)
	if err != nil {
		return errors.New("appapi: OIDC discovery failed for configured issuer")
	}
	var metadata struct {
		JWKSURL string   `json:"jwks_uri"`
		PKCE    []string `json:"code_challenge_methods_supported"`
	}
	if err := provider.Claims(&metadata); err != nil || !slices.Contains(metadata.PKCE, "S256") {
		return errors.New("appapi: OIDC provider must advertise PKCE S256")
	}
	endpoints := provider.Endpoint()
	for _, endpoint := range []string{endpoints.AuthURL, endpoints.TokenURL, metadata.JWKSURL} {
		if _, ok := httpsURL(endpoint); !ok {
			return errors.New("appapi: OIDC endpoints must use HTTPS")
		}
	}
	var codes *emailCodes
	if connection, ok := cfg.Connections[emailProvider]; ok {
		if codes, err = newEmailCodes(connection, endpoints.TokenURL); err != nil {
			return err
		}
	}
	if err := s.enableOrganizationStore(key); err != nil {
		return err
	}
	s.hosted = &hostedIdentity{
		store: store, issuer: cfg.Issuer, origin: cfg.Origin,
		scope:         fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Issuer+"\x00"+cfg.ClientID+"\x00"+cfg.Origin))),
		pilotSubjects: slices.Clone(cfg.PilotSubjects), openSignup: cfg.OpenSignup, connections: maps.Clone(cfg.Connections), emailCodes: codes, client: &client,
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			RedirectURL: cfg.Origin + oidcCallback, Endpoint: endpoints, Scopes: []string{oidc.ScopeOpenID, "email"},
		},
		verifier: provider.VerifierContext(providerCtx, &oidc.Config{ClientID: cfg.ClientID}),
	}
	return nil
}

func httpsURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	return u, err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func validProviderSubject(s string) bool {
	return len(s) > 0 && len(s) <= 255 && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) == -1
}

func (h *hostedIdentity) credential(cookieValue string) string {
	if cookieValue == "" {
		return ""
	}
	return fmt.Sprintf("hss_%x", sha256.Sum256([]byte(h.scope+"\x00"+cookieValue)))
}

func authCookie(w http.ResponseWriter, name, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Expires: expires,
		MaxAge: maxAge, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}

func cookieValue(r *http.Request, name string) string {
	cookie, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (h *hostedIdentity) sameOrigin(r *http.Request) bool {
	values := r.Header.Values("Origin")
	return len(values) == 1 && values[0] == h.origin
}

// organizationAuth translates hosted credentials and verifies the configured origin before
// accepting a cookie-authenticated write.
func (s *Server) organizationAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.hosted == nil {
			if strings.HasPrefix(bearer(r), "hss_") {
				s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
				return
			}
		} else if len(r.Header.Values("Authorization")) != 0 {
			token := bearer(r)
			if len(r.Header.Values("Authorization")) != 1 || (!strings.HasPrefix(token, "svc_") && !appauth.ValidCLIToken(token)) {
				s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
				return
			}
			if appauth.ValidCLIToken(token) {
				r = r.Clone(r.Context())
				r.Header.Set("Authorization", "Bearer "+s.hosted.cliCredential(token))
			}
		} else {
			credential := s.hosted.credential(cookieValue(r, sessionCookie))
			if credential != "" {
				if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.hosted.sameOrigin(r) {
					s.orgReply(w, 0, nil, appdir.ErrForbidden)
					return
				}
				r = r.Clone(r.Context())
				r.Header.Set("Authorization", "Bearer "+credential)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostedIdentityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		// The console's sign-in choice: a provider, a sign-up intent, an email address for a code.
		hints, err := s.hosted.loginHints(r.URL.Query())
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			reply(w, http.StatusBadRequest, nil, "unsupported sign-in option")
			return
		}
		// The console page that sent the person here, such as a CLI approval (ADR-098).
		s.startHostedLogin(w, r, appdir.CLILogin{ReturnPath: consoleReturnPath(r.URL.Query().Get("return"))}, hints...)
	})
	mux.HandleFunc("GET /v1/auth/providers", func(w http.ResponseWriter, r *http.Request) {
		s.orgReply(w, http.StatusOK, s.hosted.loginProviders(), nil)
	})
	s.emailCodeRoutes(mux)
	s.cliDeviceRoutes(mux)
	mux.HandleFunc("GET "+appauth.CLILoginPath, s.startCLILogin)
	mux.HandleFunc("POST "+appauth.CLIExchangePath, s.exchangeCLICode)
	mux.HandleFunc("GET "+oidcCallback, s.finishHostedLogin)
	mux.HandleFunc("GET "+hostedSessionPath, func(w http.ResponseWriter, r *http.Request) {
		credential, err := s.hosted.sessionCredential(r)
		if err != nil {
			s.orgReply(w, 0, nil, err)
			return
		}
		identity, err := s.hosted.store.HostedSession(r.Context(), credential)
		s.orgReply(w, http.StatusOK, identity, err)
	})
	s.hostedSessionRoutes(mux)
	mux.HandleFunc("POST "+appauth.LogoutPath, func(w http.ResponseWriter, r *http.Request) {
		browser := len(r.Header.Values("Authorization")) == 0
		if browser && !s.hosted.sameOrigin(r) {
			s.orgReply(w, 0, nil, appdir.ErrForbidden)
			return
		}
		credential, err := s.hosted.sessionCredential(r)
		if err != nil {
			s.orgReply(w, 0, nil, err)
			return
		}
		if credential != "" {
			if err := s.hosted.store.RevokeHostedSession(r.Context(), credential); err != nil {
				s.orgReply(w, 0, nil, err)
				return
			}
		}
		if browser {
			authCookie(w, sessionCookie, "", time.Unix(0, 0), -1)
		}
		s.orgReply(w, http.StatusOK, nil, nil)
	})
}

func (h *hostedIdentity) sessionCredential(r *http.Request) (string, error) {
	switch len(r.Header.Values("Authorization")) {
	case 0:
		return h.credential(cookieValue(r, sessionCookie)), nil
	case 1:
		if token := bearer(r); appauth.ValidCLIToken(token) {
			return h.cliCredential(token), nil
		}
	}
	return "", appdir.ErrUnauthorized
}

func (s *Server) startHostedLogin(w http.ResponseWriter, r *http.Request, cli appdir.CLILogin, hints ...oauth2.AuthCodeOption) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	state, browser, nonce := rand.Text(), rand.Text(), rand.Text()
	verifier := oauth2.GenerateVerifier()
	h := s.hosted
	if err := h.store.StartOIDCLogin(r.Context(), h.scope, state, browser, verifier, nonce, cli); err != nil {
		s.fail(w, err)
		return
	}
	authCookie(w, loginCookie, browser, time.Now().Add(5*time.Minute), 5*60)
	opts := append([]oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)}, hints...)
	http.Redirect(w, r, h.oauth.AuthCodeURL(state, opts...), http.StatusFound)
}

func (s *Server) finishHostedLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	h := s.hosted
	query := r.URL.Query()
	browser := cookieValue(r, loginCookie)
	states, codes := query["state"], query["code"]
	denied := len(query["error"]) == 1 && query.Get("error") != "" && len(codes) == 0
	authorized := !query.Has("error") && len(codes) == 1 && codes[0] != ""
	if browser == "" || len(states) != 1 || states[0] == "" || (!authorized && !denied) ||
		(query.Has("iss") && (len(query["iss"]) != 1 || query.Get("iss") != h.issuer)) {
		s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
		return
	}
	verifier, nonce, cli, err := h.store.ConsumeOIDCLogin(r.Context(), h.scope, states[0], browser)
	if err != nil {
		s.orgReply(w, 0, nil, err)
		return
	}
	authCookie(w, loginCookie, "", time.Unix(0, 0), -1)
	if denied {
		if cli.RedirectURI != "" {
			redirectCLI(w, r, cli, "error", appauth.CLISignInDenied)
			return
		}
		s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
		return
	}
	ctx := oidc.ClientContext(r.Context(), h.client)
	issuer, subject, email, ok := h.exchangeIdentity(ctx, codes[0], verifier, nonce)
	if !ok {
		s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
		return
	}
	if cli.RedirectURI != "" {
		s.finishCLILogin(w, r, cli, issuer, subject, email)
		return
	}
	value := rand.Text()
	expires, err := h.store.IssueHostedIdentity(ctx, issuer, subject, email, h.credential(value))
	if err != nil {
		s.fail(w, err)
		return
	}
	authCookie(w, sessionCookie, value, expires, 30*60)
	// Return to the console page that asked, or its root (Plan 19); it reads the session itself.
	http.Redirect(w, r, consoleReturnPath(cli.ReturnPath), http.StatusSeeOther)
}

func (h *hostedIdentity) exchangeIdentity(ctx context.Context, code, verifier, nonce string) (issuer, subject, email string, ok bool) {
	tokens, err := h.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", "", "", false
	}
	raw, ok := tokens.Extra("id_token").(string)
	if !ok {
		return "", "", "", false
	}
	return h.verifyIdentity(ctx, raw, tokens.AccessToken, &nonce)
}

// verifyIdentity checks an ID token from the provider: signature, issuer, single audience,
// issue time, the sign-in's nonce when there is one, and a verified email address.
func (h *hostedIdentity) verifyIdentity(ctx context.Context, raw, accessToken string, nonce *string) (issuer, subject, email string, ok bool) {
	id, err := h.verifier.Verify(ctx, raw)
	if err != nil || id.Issuer != h.issuer || !validProviderSubject(id.Subject) ||
		len(id.Audience) != 1 || id.Audience[0] != h.oauth.ClientID ||
		id.IssuedAt.IsZero() || id.IssuedAt.After(time.Now().Add(time.Minute)) ||
		(nonce != nil && subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(*nonce)) != 1) ||
		(id.AccessTokenHash != "" && id.VerifyAccessToken(accessToken) != nil) {
		return "", "", "", false
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Authorized    string `json:"azp"`
	}
	if err := id.Claims(&claims); err != nil || !claims.EmailVerified ||
		(claims.Authorized != "" && claims.Authorized != h.oauth.ClientID) {
		return "", "", "", false
	}
	email, ok = orgEmail(claims.Email)
	return id.Issuer, id.Subject, email, ok
}
