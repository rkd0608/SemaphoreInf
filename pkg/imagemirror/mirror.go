// Package imagemirror copies an exact container image into a placement's own registry
// (P22-B4, ADR-112), so a worker on that placement pulls the revision's image without reaching
// the platform registry or holding its credentials. The copy keeps the manifest digest: the
// worker's image check and the control plane's readiness check therefore still compare against
// the revision's verified identity.
package imagemirror

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Config names the placement repository and its credentials. SourceAuth reads the platform
// registry (when nil, SourceKeychain resolves it per repository, by default the host's Docker
// configuration); TargetAuth writes only the placement repository. Neither is persisted.
type Config struct {
	SourceAuth     authn.Authenticator
	SourceKeychain authn.Keychain
	Target         string // repository, e.g. cr.eu-north1.nebius.cloud/<registry>/voice
	TargetAuth     authn.Authenticator
	Transport      http.RoundTripper
	// Insecure allows plain HTTP registries (tests and local development only).
	Insecure bool
}

// Mirror copies images into one placement repository.
type Mirror struct {
	cfg    Config
	target name.Repository
	opts   []name.Option
}

func New(cfg Config) (*Mirror, error) {
	if cfg.TargetAuth == nil {
		return nil, errors.New("imagemirror: target credentials required")
	}
	if cfg.SourceKeychain == nil {
		cfg.SourceKeychain = authn.DefaultKeychain
	}
	if cfg.Transport == nil {
		cfg.Transport = remote.DefaultTransport
	}
	var opts []name.Option
	if cfg.Insecure {
		opts = append(opts, name.Insecure)
	}
	opts = append(opts, name.StrictValidation)
	// Strict parsing refuses a tag or digest, which are not valid repository characters.
	target, err := name.NewRepository(cfg.Target, opts...)
	if err != nil {
		return nil, fmt.Errorf("imagemirror: target must be a repository without tag or digest: %w", err)
	}
	return &Mirror{cfg: cfg, target: target, opts: opts}, nil
}

// Mirror copies the image named by source (which must be pinned by digest) into the target
// repository under the same digest and returns the target reference. An image the target
// already holds is only verified.
func (m *Mirror) Mirror(ctx context.Context, source string) (string, error) {
	src, err := name.NewDigest(source, m.opts...)
	if err != nil {
		return "", fmt.Errorf("imagemirror: source must be pinned by digest: %w", err)
	}
	dst := m.target.Digest(src.DigestStr())
	// Upload layers 8 at a time: each is a cross-cloud transfer, and large images have many.
	write := []remote.Option{remote.WithContext(ctx), remote.WithAuth(m.cfg.TargetAuth), remote.WithTransport(m.cfg.Transport), remote.WithJobs(8)}
	if head, err := remote.Head(dst, write...); err == nil && head.Digest.String() == src.DigestStr() {
		return dst.String(), nil
	}
	sourceAuth := m.cfg.SourceAuth
	if sourceAuth == nil {
		if sourceAuth, err = m.cfg.SourceKeychain.Resolve(src.Context()); err != nil {
			return "", fmt.Errorf("imagemirror: source credentials: %w", err)
		}
	}
	desc, err := remote.Get(src, remote.WithContext(ctx), remote.WithAuth(sourceAuth), remote.WithTransport(m.cfg.Transport))
	if err != nil {
		return "", fmt.Errorf("imagemirror: read source: %w", err)
	}
	if desc.Digest.String() != src.DigestStr() {
		return "", errors.New("imagemirror: source registry returned another manifest")
	}
	if desc.MediaType.IsIndex() {
		index, err := desc.ImageIndex()
		if err == nil {
			err = remote.WriteIndex(dst, index, write...)
		}
		if err != nil {
			return "", fmt.Errorf("imagemirror: write index: %w", err)
		}
	} else {
		image, err := desc.Image()
		if err == nil {
			err = remote.Write(dst, image, write...)
		}
		if err != nil {
			return "", fmt.Errorf("imagemirror: write image: %w", err)
		}
	}
	head, err := remote.Head(dst, write...)
	if err != nil || head.Digest.String() != src.DigestStr() {
		return "", errors.New("imagemirror: placement registry does not serve the exact digest")
	}
	return dst.String(), nil
}

// Delete removes a mirrored manifest from the target repository. Only a digest reference in
// that repository is accepted; an image already gone is not an error.
func (m *Mirror) Delete(ctx context.Context, mirrored string) error {
	ref, err := name.NewDigest(mirrored, m.opts...)
	if err != nil || ref.Context().String() != m.target.String() {
		return errors.New("imagemirror: not a digest in the placement repository")
	}
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuth(m.cfg.TargetAuth), remote.WithTransport(m.cfg.Transport)}
	if _, err := remote.Head(ref, opts...); err != nil {
		var terr *transport.Error
		if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("imagemirror: read mirrored image: %w", err)
	}
	if err := remote.Delete(ref, opts...); err != nil {
		return fmt.Errorf("imagemirror: delete mirrored image: %w", err)
	}
	return nil
}
