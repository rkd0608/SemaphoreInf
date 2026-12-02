package appapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Email sign-in codes on the console's own pages. The identity provider (Auth0) stays underneath:
// the API asks it to email a one-time code and then trades the code for an ID token, which is
// checked exactly like a redirect sign-in. The browser never leaves the console.
const (
	emailCodeStartPath  = "/v1/auth/email/start"
	emailCodeVerifyPath = "/v1/auth/email/verify"
	passwordlessGrant   = "http://auth0.com/oauth/grant-type/passwordless/otp"
	emailCodeWindow     = 10 * time.Minute
	emailCodeSends      = 3  // codes per address per window
	emailCodeTries      = 6  // guesses per address per window
	emailCodeAddrBudget = 30 // start or verify calls per client address per window
	emailCodeBodyLimit  = 4 << 10
	maxOTPLength        = 12
)

var (
	errEmailCodeWrong = errors.New("that code is wrong or has expired")
	errEmailCodeLimit = errors.New("too many attempts; wait a few minutes and try again")
	errEmailCodeSend  = errors.New("the sign-in code could not be sent; try again shortly")
)

// windowLimiter allows at most limit events per key in a sliding window. It is per process,
// which is enough for one API task; the identity provider enforces its own limits as well.
type windowLimiter struct {
	mu     sync.Mutex
	window time.Duration
	events map[string][]time.Time
}

func newWindowLimiter(window time.Duration) *windowLimiter {
	return &windowLimiter{window: window, events: map[string][]time.Time{}}
}

func (l *windowLimiter) allow(key string, limit int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) > 50_000 {
		l.events = map[string][]time.Time{}
	}
	cutoff := now.Add(-l.window)
	kept := make([]time.Time, 0, limit)
	for _, at := range l.events[key] {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		l.events[key] = kept
		return false
	}
	l.events[key] = append(kept, now)
	return true
}

// emailCodes is set when the provider offers an email connection.
type emailCodes struct {
	connection, startURL, tokenURL string
	limits                         *windowLimiter
}

func newEmailCodes(connection, tokenURL string) (*emailCodes, error) {
	token, ok := httpsURL(tokenURL)
	if !ok {
		return nil, errors.New("appapi: token endpoint must use HTTPS")
	}
	start := url.URL{Scheme: token.Scheme, Host: token.Host, Path: "/passwordless/start"}
	return &emailCodes{connection: connection, startURL: start.String(), tokenURL: token.String(), limits: newWindowLimiter(emailCodeWindow)}, nil
}

// clientAddress is the caller as the load balancer saw it: the last X-Forwarded-For hop, which
// the balancer appends, or the socket peer when there is no balancer.
func clientAddress(r *http.Request) string {
	if hops := r.Header.Values("X-Forwarded-For"); len(hops) > 0 {
		parts := strings.Split(hops[len(hops)-1], ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) emailCodeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+emailCodeStartPath, s.startEmailCode)
	mux.HandleFunc("POST "+emailCodeVerifyPath, s.verifyEmailCode)
}

// emailCodeRequest reads a same-origin JSON body and applies the per-address budget.
func (s *Server) emailCodeRequest(w http.ResponseWriter, r *http.Request, body any) bool {
	w.Header().Set("Cache-Control", "no-store")
	h := s.hosted
	if h.emailCodes == nil {
		reply(w, http.StatusNotFound, nil, "email sign-in is not enabled")
		return false
	}
	if !h.sameOrigin(r) {
		s.orgReply(w, 0, nil, appdir.ErrForbidden)
		return false
	}
	if !h.emailCodes.limits.allow("addr\x00"+clientAddress(r), emailCodeAddrBudget, time.Now()) {
		reply(w, http.StatusTooManyRequests, nil, errEmailCodeLimit.Error())
		return false
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, emailCodeBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		reply(w, http.StatusBadRequest, nil, "invalid request body")
		return false
	}
	return true
}

func (s *Server) startEmailCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if !s.emailCodeRequest(w, r, &body) {
		return
	}
	email, ok := orgEmail(body.Email)
	if !ok {
		reply(w, http.StatusBadRequest, nil, "enter a valid email address")
		return
	}
	codes := s.hosted.emailCodes
	if !codes.limits.allow("send\x00"+email, emailCodeSends, time.Now()) {
		reply(w, http.StatusTooManyRequests, nil, errEmailCodeLimit.Error())
		return
	}
	if err := s.hosted.sendEmailCode(r.Context(), email); err != nil {
		s.log.WarnContext(r.Context(), "email sign-in code was not sent", "error", err)
		reply(w, http.StatusBadGateway, nil, errEmailCodeSend.Error())
		return
	}
	// The same answer whether or not an account exists: a new address is a sign-up.
	s.orgReply(w, http.StatusAccepted, map[string]string{"email": email}, nil)
}

func (s *Server) verifyEmailCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email  string `json:"email"`
		Code   string `json:"code"`
		Return string `json:"return"`
	}
	if !s.emailCodeRequest(w, r, &body) {
		return
	}
	email, ok := orgEmail(body.Email)
	code := strings.TrimSpace(body.Code)
	if !ok || code == "" || len(code) > maxOTPLength || strings.IndexFunc(code, func(c rune) bool { return c < '0' || c > '9' }) != -1 {
		reply(w, http.StatusBadRequest, nil, "enter the code from the email")
		return
	}
	h := s.hosted
	if !h.emailCodes.limits.allow("try\x00"+email, emailCodeTries, time.Now()) {
		reply(w, http.StatusTooManyRequests, nil, errEmailCodeLimit.Error())
		return
	}
	issuer, subject, verified, err := h.exchangeEmailCode(r.Context(), email, code)
	if err != nil {
		switch {
		case errors.Is(err, errEmailCodeWrong):
			reply(w, http.StatusUnauthorized, nil, errEmailCodeWrong.Error())
			return
		case errors.Is(err, errEmailCodeLimit):
			reply(w, http.StatusTooManyRequests, nil, errEmailCodeLimit.Error())
			return
		}
		s.log.WarnContext(r.Context(), "email sign-in code exchange failed", "error", err)
		reply(w, http.StatusBadGateway, nil, "sign-in could not be completed; try again shortly")
		return
	}
	value := rand.Text()
	expires, err := h.store.IssueHostedIdentity(r.Context(), issuer, subject, verified, h.credential(value))
	if err != nil {
		s.fail(w, err)
		return
	}
	authCookie(w, sessionCookie, value, expires, 30*60)
	s.orgReply(w, http.StatusOK, map[string]string{"return": consoleReturnPath(body.Return)}, nil)
}

func (h *hostedIdentity) postProvider(ctx context.Context, endpoint, contentType string, body io.Reader) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	res, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, data, err
}

func (h *hostedIdentity) sendEmailCode(ctx context.Context, email string) error {
	payload, err := json.Marshal(map[string]any{
		"client_id": h.oauth.ClientID, "client_secret": h.oauth.ClientSecret,
		"connection": h.emailCodes.connection, "email": email, "send": "code",
		"authParams": map[string]string{"scope": "openid email"},
	})
	if err != nil {
		return err
	}
	status, _, err := h.postProvider(ctx, h.emailCodes.startURL, "application/json", strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("identity provider answered %d to passwordless start", status)
	}
	return nil
}

// exchangeEmailCode trades a code for an ID token with the provider's one-time-password grant.
func (h *hostedIdentity) exchangeEmailCode(ctx context.Context, email, code string) (issuer, subject, verified string, err error) {
	form := url.Values{
		"grant_type": {passwordlessGrant}, "client_id": {h.oauth.ClientID}, "client_secret": {h.oauth.ClientSecret},
		"username": {email}, "otp": {code}, "realm": {h.emailCodes.connection}, "scope": {"openid email"},
	}
	status, data, err := h.postProvider(ctx, h.emailCodes.tokenURL, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", "", err
	}
	var tokens struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(data, &tokens)
	switch {
	case status == http.StatusOK && tokens.IDToken != "":
	case tokens.Error == "invalid_grant" || tokens.Error == "access_denied" || status == http.StatusForbidden:
		return "", "", "", errEmailCodeWrong
	case status == http.StatusTooManyRequests || tokens.Error == "too_many_attempts":
		return "", "", "", errEmailCodeLimit
	default:
		return "", "", "", fmt.Errorf("identity provider answered %d (%s) to the code exchange", status, tokens.Error)
	}
	issuer, subject, verified, ok := h.verifyIdentity(oidc.ClientContext(ctx, h.client), tokens.IDToken, tokens.AccessToken, nil)
	if !ok {
		return "", "", "", errors.New("identity provider returned an ID token that failed verification")
	}
	if verified != email {
		return "", "", "", errors.New("identity provider returned an ID token for another address")
	}
	return issuer, subject, verified, nil
}
