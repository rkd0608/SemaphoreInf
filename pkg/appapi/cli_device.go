package appapi

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/oauth2"

	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// cliDeviceRoutes let the CLI sign in by a short code a person approves in the console
// (ADR-098). Starting and polling need no credential; seeing and deciding need a browser
// session on this origin.
func (s *Server) cliDeviceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+appauth.CLIDevicePath, s.startCLIDevice)
	mux.HandleFunc("POST "+appauth.CLIDeviceTokenPath, s.pollCLIDevice)
	mux.HandleFunc("GET "+appauth.CLIDevicePath, s.pendingCLIDevice)
	mux.HandleFunc("POST "+appauth.CLIDeviceDecidePath, s.decideCLIDevice)
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func (s *Server) startCLIDevice(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var data appauth.CLIDeviceStart
	if !decodeOrgBody(r, &data) || (data.Device != "" && !appdir.ValidSessionLabel(data.Device)) {
		reply(w, http.StatusBadRequest, nil, "invalid CLI sign-in request")
		return
	}
	h := s.hosted
	device := "dc_" + oauth2.GenerateVerifier()
	for range 5 {
		code, err := appdir.NewUserCode()
		if err != nil {
			s.fail(w, err)
			return
		}
		expires, err := h.store.StartDeviceLogin(r.Context(), h.scope, device, code, data.Device)
		if errors.Is(err, appdir.ErrDeviceCodeTaken) {
			continue
		}
		if errors.Is(err, appdir.ErrDeviceBusy) {
			w.Header().Set("Retry-After", "60")
			reply(w, http.StatusServiceUnavailable, nil, "too many sign-ins in progress; try again shortly")
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		shown := appdir.FormatUserCode(code)
		page := h.origin + appauth.ConsoleAuthorizePath
		reply(w, http.StatusOK, appauth.CLIDeviceGrant{
			DeviceCode: device, UserCode: shown, VerificationURI: page,
			VerificationURIComplete: page + "?code=" + url.QueryEscape(shown),
			ExpiresAt:               expires, IntervalSeconds: int(appdir.DevicePollInterval.Seconds()),
		}, "")
		return
	}
	s.fail(w, errors.New("could not draw a free sign-in code"))
}

func (s *Server) pollCLIDevice(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var data appauth.CLIDevicePoll
	if !decodeOrgBody(r, &data) || !appauth.ValidDeviceCode(data.DeviceCode) {
		reply(w, http.StatusBadRequest, nil, "invalid CLI sign-in poll")
		return
	}
	h := s.hosted
	token := appauth.CLITokenPrefix + oauth2.GenerateVerifier()
	poll, err := h.store.PollDeviceLogin(r.Context(), h.scope, data.DeviceCode, h.cliCredential(token))
	if err != nil {
		s.fail(w, err)
		return
	}
	switch poll.Status {
	case appdir.DevicePending:
		reply(w, http.StatusOK, map[string]string{"status": poll.Status}, "")
	case appdir.DeviceApproved:
		reply(w, http.StatusOK, map[string]any{"status": poll.Status, "token": token, "expires_at": poll.ExpiresAt}, "")
	case appdir.DeviceSlowDown:
		w.Header().Set("Retry-After", strconv.Itoa(int(appdir.DevicePollInterval.Seconds())))
		reply(w, http.StatusTooManyRequests, map[string]string{"status": poll.Status}, "polling too fast")
	case appdir.DeviceDenied:
		reply(w, http.StatusForbidden, map[string]string{"status": poll.Status}, "sign-in was denied in the console")
	default:
		reply(w, http.StatusGone, map[string]string{"status": appdir.DeviceExpired}, "sign-in code expired or already used")
	}
}

// browserSession is the caller's hosted browser session credential. Device approval is a
// browser action: a bearer credential is refused.
func (s *Server) browserSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	if len(r.Header.Values("Authorization")) != 0 {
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

func (s *Server) pendingCLIDevice(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	credential, ok := s.browserSession(w, r)
	if !ok {
		return
	}
	login, err := s.hosted.store.PendingDeviceLogin(r.Context(), s.hosted.scope, credential, r.URL.Query().Get("code"))
	s.orgReply(w, http.StatusOK, login, err)
}

func (s *Server) decideCLIDevice(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if !s.hosted.sameOrigin(r) {
		s.orgReply(w, 0, nil, appdir.ErrForbidden)
		return
	}
	credential, ok := s.browserSession(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var data appauth.CLIDeviceDecision
	if !decodeOrgBody(r, &data) {
		reply(w, http.StatusBadRequest, nil, "invalid decision")
		return
	}
	err := s.hosted.store.DecideDeviceLogin(r.Context(), s.hosted.scope, credential, data.UserCode, data.Approve)
	if err == nil {
		slog.Info("CLI sign-in decided in the console", "approved", data.Approve)
	}
	s.orgReply(w, http.StatusOK, map[string]bool{"approved": data.Approve}, err)
}

// consoleReturnPath keeps a sign-in's return target on this origin and inside the console: one
// leading slash, no backslash, no scheme, nothing under /v1/. Anything else returns to "/".
func consoleReturnPath(raw string) string {
	if raw == "" || len(raw) > 512 || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.HasPrefix(raw, "/v1/") || raw == "/v1" {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, "/v1/") {
		return "/"
	}
	return u.RequestURI()
}
