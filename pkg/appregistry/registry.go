// Package appregistry issues short-lived push credentials for the platform-run registry and
// enforces that an organization deploys only images from its own repositories (ADR-118).
//
// Each organization app has one repository, <prefix>/<org>/<app>, in the platform registry.
// Workers can pull every repository under the prefix, so the deploy-time ownership check is what
// keeps one organization from running another's image by digest.
package appregistry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ErrForeignRepository refuses an image in the platform registry outside the deploying
// organization's repositories.
var ErrForeignRepository = errors.New("the image is in another organization's platform repository")

var (
	orgIDPattern  = regexp.MustCompile(`^org_[a-z0-9]{1,64}$`)
	prefixPattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)
)

// Credential is a push credential for one repository. It is returned once and never stored.
type Credential struct {
	Registry   string    `json:"registry"`
	Repository string    `json:"repository"`
	Username   string    `json:"username"`
	Password   string    `json:"password"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Issuer mints a push credential for one organization app's repository.
type Issuer interface {
	Issue(ctx context.Context, org, app string) (Credential, error)
}

// Remover deletes a retired app's repository (Plan 26 J3c). Removing a missing repository
// succeeds.
type Remover interface {
	RemoveRepository(ctx context.Context, org, app string) error
}

// Layout names the platform registry host and the repository prefix under it.
type Layout struct {
	Registry string // host[:port], e.g. 123456789012.dkr.ecr.eu-north-1.amazonaws.com
	Prefix   string // e.g. sema
}

func (l Layout) validate() error {
	if l.Registry == "" || strings.ContainsAny(l.Registry, "/@ ") || !prefixPattern.MatchString(l.Prefix) {
		return errors.New("appregistry: a registry host and a lower-case repository prefix are required")
	}
	return nil
}

// Repository returns <prefix>/<org>/<app> after checking both names.
func (l Layout) Repository(org, app string) (string, error) {
	if !orgIDPattern.MatchString(org) || !appspec.ValidName(app) {
		return "", errors.New("appregistry: invalid organization or app name")
	}
	return l.Prefix + "/" + org + "/" + app, nil
}

// CheckOwner refuses an image in the platform registry unless it is in one of org's app
// repositories. Images in any other registry (public or the customer's own) are allowed. The
// host is compared case-insensitively and with the default HTTPS port removed, so
// "HOST:443/..." cannot name the platform registry past the check.
func (l Layout) CheckOwner(image, org string) error {
	host, rest, found := strings.Cut(image, "/")
	if !found || !sameRegistryHost(host, l.Registry) {
		return nil
	}
	path, _, _ := strings.Cut(rest, "@")
	if i := strings.LastIndex(path, ":"); i >= 0 {
		path = path[:i] // a tag
	}
	parts := strings.Split(path, "/")
	if len(parts) == 3 && parts[0] == l.Prefix && parts[1] == org && appspec.ValidName(parts[2]) {
		return nil
	}
	return fmt.Errorf("%w: this organization can deploy only %s/%s/%s/<app> images from the platform registry", ErrForeignRepository, l.Registry, l.Prefix, org)
}

func sameRegistryHost(a, b string) bool {
	normalize := func(host string) string { return strings.TrimSuffix(strings.ToLower(host), ":443") }
	return normalize(a) == normalize(b)
}

// StaticIssuer returns one fixed credential. It exists for the local stack's registry only:
// it cannot scope a credential to a repository, so NewStaticIssuer refuses non-loopback hosts.
type StaticIssuer struct {
	Layout             Layout
	Username, Password string
	TTL                time.Duration
	Now                func() time.Time
}

func NewStaticIssuer(layout Layout, username, password string) (*StaticIssuer, error) {
	if err := layout.validate(); err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(layout.Registry)
	if err != nil {
		host = layout.Registry
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("appregistry: a fixed registry credential is allowed only for a loopback registry")
	}
	if username == "" || password == "" {
		return nil, errors.New("appregistry: the local registry credential is incomplete")
	}
	return &StaticIssuer{Layout: layout, Username: username, Password: password, TTL: 15 * time.Minute, Now: time.Now}, nil
}

func (s StaticIssuer) Issue(_ context.Context, org, app string) (Credential, error) {
	repo, err := s.Layout.Repository(org, app)
	if err != nil {
		return Credential{}, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return Credential{Registry: s.Layout.Registry, Repository: repo, Username: s.Username, Password: s.Password, ExpiresAt: now().Add(s.TTL)}, nil
}

// RemoveRepository is a no-op for the local stack's registry, which has no per-app
// repositories to delete; it lets the removal queue drain in local runs.
func (s StaticIssuer) RemoveRepository(_ context.Context, org, app string) error {
	_, err := s.Layout.Repository(org, app)
	return err
}
