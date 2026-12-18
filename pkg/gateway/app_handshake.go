package gateway

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// The session endpoints accept exactly one platform credential, carried either as an
// Authorization bearer header (server clients) or as one reserved Sec-WebSocket-Protocol
// element (browsers, which cannot set headers on a WebSocket): "sema-grant.<grant>" for a
// session grant, "sema-attach.<ticket>" for a WebRTC attach ticket (CORE-03c). The whole
// "sema-" subprotocol namespace is reserved, case-insensitively, so no spelling of a platform
// credential is ever offered to the app. Everything here runs before admission.

const (
	grantSubprotocolPrefix  = "sema-grant."
	attachSubprotocolPrefix = "sema-attach."
	reservedSubprotocolNS   = "sema-"
	maxOfferedSubprotocols  = 16
	maxSubprotocolBytes     = 128
	webSocketKeyDecodedSize = 16
)

// reservedQueryNames would carry a credential to the app if accepted, so they are refused.
var reservedQueryNames = map[string]bool{"session_grant": true, "sema_grant": true, "access_token": true, "resume_grant": true}

// appHandshake is a validated upgrade request: exactly one credential and the app's own
// subprotocol offer with every platform element removed.
type appHandshake struct {
	grant    string // session grant from either carrier
	ticket   string // WebRTC attach ticket from either carrier
	key      string // API key or resident resume grant, bearer header only
	browser  bool   // the credential came in the reserved subprotocol element
	reserved string // that element as offered, answered when the app selects none
	offered  []string
	// maxWait is the client's admission deadline (ADR-090), from the Sema-Max-Wait-Ms header
	// or the sema_max_wait_ms query parameter, which is not forwarded to the app.
	maxWait time.Duration
	// upstreamHeaders are platform headers set on the upstream dial (ADR-151 §9.1 claims).
	// Client headers are never copied upstream, so a client cannot supply these.
	upstreamHeaders http.Header
	// keepRefusal keeps the app's own pre-upgrade 402/429 for the client (/v1/realtime test
	// sessions only); every other dial reads no refusal body.
	keepRefusal bool
}

const (
	maxWaitHeader = "Sema-Max-Wait-Ms"
	maxWaitQuery  = "sema_max_wait_ms"
)

// clientMaxWait reads the client's admission deadline. Absent means none; a malformed value
// is refused.
func clientMaxWait(r *http.Request) (time.Duration, *handshakeError) {
	values := r.Header.Values(maxWaitHeader)
	if q, ok := r.URL.Query()[maxWaitQuery]; ok {
		values = append(values, q...)
	}
	if len(values) == 0 {
		return 0, nil
	}
	if len(values) != 1 {
		return 0, refuse(http.StatusBadRequest, "one admission wait allowed")
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(values[0]), 10, 64)
	if err != nil || ms < 1 || ms > int64(appcontrol.MaxClientWait/time.Millisecond) {
		return 0, refuse(http.StatusBadRequest, "admission wait must be 1 ms to 24 h")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// withoutPlatformQuery removes the platform's own parameters before the query reaches the app.
func withoutPlatformQuery(raw string) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	kept := parts[:0]
	for _, part := range parts {
		name, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(name); err == nil && decoded == maxWaitQuery {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

type handshakeError struct {
	status int
	reason string
}

func (e *handshakeError) Error() string { return e.reason }

func refuse(status int, format string, args ...any) *handshakeError {
	return &handshakeError{status: status, reason: fmt.Sprintf(format, args...)}
}

// ValidateAllowedOrigins reports whether origins are acceptable AllowedOrigins, so a caller
// can refuse bad configuration before it registers anything.
func ValidateAllowedOrigins(origins []string) error {
	_, _, err := parseOriginList(origins)
	return err
}

// parseOriginList canonicalizes configured browser origins ("https://app.example.com").
func parseOriginList(origins []string) (map[string]bool, []string, error) {
	allowed := map[string]bool{}
	var hosts []string
	for _, raw := range origins {
		canonical, host, ok := canonicalOrigin(raw)
		if !ok || canonical != raw {
			return nil, nil, fmt.Errorf("app proxy: allowed origin %q must be a lowercase scheme://host[:port]", raw)
		}
		if !allowed[canonical] {
			allowed[canonical] = true
			hosts = append(hosts, host)
		}
	}
	return allowed, hosts, nil
}

// canonicalOrigin accepts only a serialized http(s) origin with no path, query or userinfo.
func canonicalOrigin(raw string) (string, string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "", false
	}
	host := strings.ToLower(u.Host)
	return u.Scheme + "://" + host, host, true
}

// parseAppHandshake validates route-independent upgrade semantics, the credential carrier,
// origin and query before any credential is redeemed or any slot is reserved.
func parseAppHandshake(r *http.Request, allowed map[string]bool) (appHandshake, *handshakeError) {
	if err := validateUpgrade(r); err != nil {
		return appHandshake{}, err
	}
	reserved, browserGrant, offered, err := splitSubprotocols(r.Header.Values("Sec-WebSocket-Protocol"))
	if err != nil {
		return appHandshake{}, err
	}
	bearer, err := bearerCredential(r.Header.Values("Authorization"))
	if err != nil {
		return appHandshake{}, err
	}
	if browserGrant != "" && bearer != "" {
		return appHandshake{}, refuse(http.StatusBadRequest, "mixed credential carriers")
	}
	if browserGrant == "" && bearer == "" {
		return appHandshake{}, refuse(http.StatusUnauthorized, "credential required")
	}
	if err := validateOrigin(r, allowed, browserGrant != ""); err != nil {
		return appHandshake{}, err
	}
	h := appHandshake{offered: offered}
	credential := browserGrant
	switch {
	case browserGrant != "":
		h.browser, h.reserved = true, reserved
		if strings.HasPrefix(browserGrant, appcontrol.AttachTicketPrefix) {
			h.ticket = browserGrant
		} else {
			h.grant = browserGrant
		}
	case strings.HasPrefix(bearer, appcontrol.SessionGrantPrefix):
		h.grant, credential = bearer, bearer
	case strings.HasPrefix(bearer, appcontrol.AttachTicketPrefix):
		h.ticket, credential = bearer, bearer
	default:
		h.key, credential = bearer, bearer
	}
	if err := validateQuery(r.URL.RawQuery, credential); err != nil {
		return appHandshake{}, err
	}
	if h.maxWait, err = clientMaxWait(r); err != nil {
		return appHandshake{}, err
	}
	for _, protocol := range offered {
		if strings.Contains(protocol, credential) {
			return appHandshake{}, refuse(http.StatusBadRequest, "credential in subprotocol offer")
		}
	}
	return h, nil
}

func validateUpgrade(r *http.Request) *handshakeError {
	keys := r.Header.Values("Sec-WebSocket-Key")
	versions := r.Header.Values("Sec-WebSocket-Version")
	if r.Method != http.MethodGet || !r.ProtoAtLeast(1, 1) ||
		!headerHasToken(r.Header.Values("Connection"), "upgrade") ||
		!headerHasToken(r.Header.Values("Upgrade"), "websocket") ||
		len(versions) != 1 || versions[0] != "13" || len(keys) != 1 {
		return refuse(http.StatusBadRequest, "WebSocket upgrade required")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(keys[0]))
	if err != nil || len(key) != webSocketKeyDecodedSize {
		return refuse(http.StatusBadRequest, "invalid Sec-WebSocket-Key")
	}
	return nil
}

// splitSubprotocols separates the one reserved credential element from the app's offer.
func splitSubprotocols(lines []string) (string, string, []string, *handshakeError) {
	var reserved, credential string
	var offered []string
	for _, line := range lines {
		for _, value := range strings.Split(line, ",") {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if !isToken(value) {
				return "", "", nil, refuse(http.StatusBadRequest, "invalid subprotocol")
			}
			if !strings.HasPrefix(strings.ToLower(value), reservedSubprotocolNS) {
				if len(value) > maxSubprotocolBytes {
					return "", "", nil, refuse(http.StatusBadRequest, "subprotocol too long")
				}
				offered = append(offered, value)
				continue
			}
			token, ok := reservedCredential(value)
			if !ok || credential != "" {
				return "", "", nil, refuse(http.StatusBadRequest, "invalid reserved subprotocol")
			}
			reserved, credential = value, token
		}
	}
	if len(offered) > maxOfferedSubprotocols {
		return "", "", nil, refuse(http.StatusBadRequest, "too many subprotocols")
	}
	return reserved, credential, offered, nil
}

// reservedCredential accepts exactly the two credential elements, each with its own prefix.
func reservedCredential(value string) (string, bool) {
	for element, prefix := range map[string]string{
		grantSubprotocolPrefix:  appcontrol.SessionGrantPrefix,
		attachSubprotocolPrefix: appcontrol.AttachTicketPrefix,
	} {
		if token, ok := strings.CutPrefix(value, element); ok {
			return token, strings.HasPrefix(token, prefix) && len(token) <= maxSubprotocolBytes
		}
	}
	return "", false
}

func bearerCredential(values []string) (string, *handshakeError) {
	switch len(values) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", refuse(http.StatusBadRequest, "mixed credential carriers")
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok || token == "" || strings.ContainsAny(token, " \t") {
		return "", refuse(http.StatusUnauthorized, "bearer credential required")
	}
	return token, nil
}

// validateOrigin requires a browser carrier to come from the gateway's own origin or a
// configured one. A header client may omit Origin; if it sends one, the same rule applies.
func validateOrigin(r *http.Request, allowed map[string]bool, browser bool) *handshakeError {
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || (browser && len(origins) == 0) {
		return refuse(http.StatusForbidden, "origin required")
	}
	if len(origins) == 0 {
		return nil
	}
	canonical, host, ok := canonicalOrigin(origins[0])
	if !ok || (host != strings.ToLower(r.Host) && !allowed[canonical]) {
		return refuse(http.StatusForbidden, "origin not allowed")
	}
	return nil
}

// validateQuery keeps credentials out of the query string, which is forwarded to the app.
func validateQuery(raw, credential string) *handshakeError {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return refuse(http.StatusBadRequest, "invalid query")
	}
	for name, values := range query {
		if reservedQueryNames[strings.ToLower(name)] || strings.Contains(name, credential) {
			return refuse(http.StatusBadRequest, "credential in query")
		}
		for _, value := range values {
			if strings.Contains(value, credential) {
				return refuse(http.StatusBadRequest, "credential in query")
			}
		}
	}
	if strings.Contains(raw, credential) {
		return refuse(http.StatusBadRequest, "credential in query")
	}
	return nil
}

// isToken reports whether s is an RFC 7230 token, the grammar of a subprotocol name.
func isToken(s string) bool {
	return strings.IndexFunc(s, func(c rune) bool {
		return c <= ' ' || c >= 127 || strings.ContainsRune("()<>@,;:\\\"/[]?={}", c)
	}) < 0
}

func headerHasToken(lines []string, want string) bool {
	for _, line := range lines {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
}
