package buildexport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

var ErrTagConflict = errors.New("publication tag refers to a different image")

// Registry authorizes access only to the recorded repository. Its credential
// remains in the trusted publisher and is never included in publication receipts.
type Registry struct {
	tag  name.Tag
	auth authn.Authenticator
}

func OpenRegistry(tag string, credential appregistry.Credential) (Registry, error) {
	ref, err := name.NewTag(tag, name.StrictValidation)
	if err != nil {
		return Registry{}, err
	}
	if ref.Context().RegistryStr() != credential.Registry || ref.Context().RepositoryStr() != credential.Repository {
		return Registry{}, errors.New("publication credential targets a different repository")
	}
	return Registry{tag: ref, auth: &authn.Basic{Username: credential.Username, Password: credential.Password}}, nil
}

// Inspect proves the tag carries the verified manifest and that its config
// bytes are present. Only a definite missing tag permits a write.
func (r Registry) Inspect(ctx context.Context, receipt Receipt) (bool, error) {
	descriptor, err := remote.Get(r.tag, remote.WithContext(ctx), remote.WithAuth(r.auth))
	var status *transport.Error
	if errors.As(err, &status) && status.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(descriptor.Manifest) > appspec.MaxImageDocument ||
		fmt.Sprintf("sha256:%x", sha256.Sum256(descriptor.Manifest)) != receipt.ManifestSHA256 {
		return false, ErrTagConflict
	}
	ref, err := name.NewDigest(r.tag.Context().Name()+"@"+receipt.ConfigSHA256, name.StrictValidation)
	if err != nil {
		return false, err
	}
	blob, err := remote.Layer(ref, remote.WithContext(ctx), remote.WithAuth(r.auth))
	if err != nil {
		return false, err
	}
	reader, err := blob.Compressed()
	if err != nil {
		return false, err
	}
	defer func() { _ = reader.Close() }()
	hash := sha256.New()
	length, err := io.Copy(hash, io.LimitReader(reader, appspec.MaxImageDocument+1))
	if err != nil {
		return false, err
	}
	if length > appspec.MaxImageDocument || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != receipt.ConfigSHA256 {
		return false, ErrTagConflict
	}
	return true, nil
}

func (r Registry) Write(ctx context.Context, verified *Verified) error {
	image, err := verified.Image()
	if err != nil {
		return err
	}
	return remote.Write(r.tag, image, remote.WithContext(ctx), remote.WithAuth(r.auth))
}
