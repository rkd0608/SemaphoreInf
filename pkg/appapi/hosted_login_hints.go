package appapi

import (
	"errors"
	"regexp"
	"slices"

	"golang.org/x/oauth2"
)

// Auth0 Universal Login reads these authorize parameters. Other OIDC providers ignore unknown
// parameters, so a sign-in without hints works anywhere.
const (
	connectionParam = "connection"
	screenHintParam = "screen_hint"
	loginHintParam  = "login_hint"
	emailProvider   = "email"
	maxConnections  = 8
)

var (
	providerKey    = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	connectionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	errLoginHint   = errors.New("appapi: unsupported sign-in option")
)

// validConnections checks the console-facing provider names and the provider's connection names.
func validConnections(connections map[string]string) bool {
	if len(connections) > maxConnections {
		return false
	}
	for key, name := range connections {
		if !providerKey.MatchString(key) || !connectionName.MatchString(name) {
			return false
		}
	}
	return true
}

// loginHints turns the console's sign-in choice into authorize parameters. Only configured
// providers, a sign-up intent and, for email codes, one valid address are accepted.
func (h *hostedIdentity) loginHints(query map[string][]string) ([]oauth2.AuthCodeOption, error) {
	single := func(name string) (string, bool, error) {
		values, ok := query[name]
		if !ok {
			return "", false, nil
		}
		if len(values) != 1 || values[0] == "" {
			return "", false, errLoginHint
		}
		return values[0], true, nil
	}
	var opts []oauth2.AuthCodeOption
	provider, hasProvider, err := single("provider")
	if err != nil {
		return nil, err
	}
	if hasProvider {
		connection, ok := h.connections[provider]
		if !ok {
			return nil, errLoginHint
		}
		opts = append(opts, oauth2.SetAuthURLParam(connectionParam, connection))
	}
	switch intent, has, err := single("intent"); {
	case err != nil:
		return nil, err
	case has && intent == "signup":
		opts = append(opts, oauth2.SetAuthURLParam(screenHintParam, "signup"))
	case has && intent != "login":
		return nil, errLoginHint
	}
	hint, hasHint, err := single(loginHintParam)
	if err != nil {
		return nil, err
	}
	if hasHint {
		email, ok := orgEmail(hint)
		if !ok || provider != emailProvider {
			return nil, errLoginHint
		}
		opts = append(opts, oauth2.SetAuthURLParam(loginHintParam, email))
	}
	return opts, nil
}

// LoginProviders tells the console which sign-in buttons to show. It names no secrets.
type LoginProviders struct {
	Providers []string `json:"providers"`
	Signup    bool     `json:"signup"`
	// EmailCode: the console collects the address and the code on its own pages.
	EmailCode bool `json:"emailCode"`
}

func (h *hostedIdentity) loginProviders() LoginProviders {
	keys := make([]string, 0, len(h.connections))
	for key := range h.connections {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return LoginProviders{Providers: keys, Signup: true, EmailCode: h.emailCodes != nil}
}
